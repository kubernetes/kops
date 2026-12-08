/*
Copyright 2019 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2instanceconnect"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/client/simple"
	"k8s.io/kops/pkg/commands/commandutils"
	"k8s.io/kops/pkg/dump"
	"k8s.io/kops/pkg/resources"
	resourceops "k8s.io/kops/pkg/resources/ops"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
	"k8s.io/kubectl/pkg/util/i18n"
	"k8s.io/kubectl/pkg/util/templates"
)

var (
	toolboxDumpLong = templates.LongDesc(i18n.T(`
	Displays cluster information.  Includes information about cloud and Kubernetes resources.`))

	toolboxDumpExample = templates.Examples(i18n.T(`
	# Dump cluster information
	kops toolbox dump --name k8s-cluster.example.com
	`))

	toolboxDumpShort = i18n.T(`Dump cluster information`)

	k8sResources = os.Getenv("KOPS_TOOLBOX_DUMP_K8S_RESOURCES")
)

type ToolboxDumpOptions struct {
	Output string

	ClusterName string

	Dir             string
	PrivateKey      string
	SSHUser         string
	ExplicitSSHUser bool
	MaxNodes        int
	NodeDumpTimeout time.Duration
	K8sResources    bool

	// CloudResources controls whether we dump the cloud resources
	CloudResources bool
}

func (o *ToolboxDumpOptions) InitDefaults() {
	o.Output = OutputYaml
	o.PrivateKey = "~/.ssh/id_rsa"
	o.SSHUser = "ubuntu"
	o.MaxNodes = 500
	o.NodeDumpTimeout = time.Minute
	o.K8sResources = k8sResources != ""
	o.CloudResources = true
}

func NewCmdToolboxDump(f commandutils.Factory, out io.Writer) *cobra.Command {
	options := &ToolboxDumpOptions{}
	options.InitDefaults()

	cmd := &cobra.Command{
		Use:               "dump [CLUSTER]",
		Short:             toolboxDumpShort,
		Long:              toolboxDumpLong,
		Example:           toolboxDumpExample,
		Args:              rootCommand.clusterNameArgs(&options.ClusterName),
		ValidArgsFunction: commandutils.CompleteClusterName(f, true, false),
		RunE: func(cmd *cobra.Command, args []string) error {
			options.ExplicitSSHUser = cmd.Flags().Changed("ssh-user")
			return RunToolboxDump(cmd.Context(), f, out, options)
		},
	}

	cmd.Flags().StringVarP(&options.Output, "output", "o", options.Output, "Output format.  One of json or yaml")
	cmd.RegisterFlagCompletionFunc("output", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"json", "yaml"}, cobra.ShellCompDirectiveNoFileComp
	})

	cmd.Flags().StringVar(&options.Dir, "dir", options.Dir, "Target directory; if specified will collect logs and other information.")
	cmd.MarkFlagDirname("dir")
	cmd.Flags().BoolVar(&options.K8sResources, "k8s-resources", options.K8sResources, "Include k8s resources in the dump")
	cmd.Flags().BoolVar(&options.CloudResources, "cloud-resources", options.CloudResources, "Include cloud resources in the dump")
	cmd.Flags().IntVar(&options.MaxNodes, "max-nodes", options.MaxNodes, "The maximum number of nodes from which to dump logs")
	cmd.Flags().DurationVar(&options.NodeDumpTimeout, "node-dump-timeout", options.NodeDumpTimeout, "Timeout for connecting to and dumping logs from a single node")
	cmd.Flags().StringVar(&options.PrivateKey, "private-key", options.PrivateKey, "File containing private key to use for SSH access to instances")
	cmd.Flags().StringVar(&options.SSHUser, "ssh-user", options.SSHUser, "The remote user for SSH access to instances")
	cmd.RegisterFlagCompletionFunc("ssh-user", cobra.NoFileCompletions)

	return cmd
}

func RunToolboxDump(ctx context.Context, f commandutils.Factory, out io.Writer, options *ToolboxDumpOptions) error {
	clientset, err := f.KopsClient()
	if err != nil {
		return err
	}

	cluster, err := clientset.GetCluster(ctx, options.ClusterName)
	if err != nil {
		return err
	}

	if cluster == nil {
		return fmt.Errorf("cluster not found %q", options.ClusterName)
	}

	cloud, err := cloudup.BuildCloud(cluster)
	if err != nil {
		return err
	}

	var cloudResources *resources.Dump
	if options.CloudResources {
		resourceMap, err := resourceops.ListResources(cloud, cluster)
		if err != nil {
			return err
		}
		d, err := resources.BuildDump(ctx, cloud, resourceMap)
		if err != nil {
			return err
		}
		cloudResources = d
	}

	var privateKeyErr error
	if options.Dir != "" {
		dump.ResetDumpSummary(options.Dir)
		contextName := cluster.ObjectMeta.Name
		clientGetter := genericclioptions.NewConfigFlags(true)
		clientGetter.Context = &contextName

		var nodes corev1.NodeList

		// TODO: We should use the factory to get the kubeconfig
		kubeConfig, err := clientGetter.ToRESTConfig()
		if err != nil {
			klog.Warningf("cannot load kubeconfig settings for %q: %v", contextName, err)
		} else {
			k8sClient, err := kubernetes.NewForConfig(kubeConfig)
			if err != nil {
				klog.Warningf("cannot build kube client for %q: %v", contextName, err)
			} else {

				nodeList, err := k8sClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
				if err != nil {
					klog.Warningf("error listing nodes in cluster: %v", err)
				} else {
					nodes = *nodeList
				}
			}
		}

		// Before the SSH key and the node log dump, both of which can fail or
		// stall: this is the one file that explains a cluster where nothing
		// launched, and it needs only cloud API access to write.
		dumpCloudInstanceGroups(ctx, clientset, cloud, cluster, nodes.Items, options.Dir)

		var (
			sshConfig *ssh.ClientConfig
			signer    ssh.Signer
			keyRing   agent.Agent
		)
		privateKeyPath := options.PrivateKey
		if strings.HasPrefix(privateKeyPath, "~/") {
			privateKeyPath = filepath.Join(os.Getenv("HOME"), privateKeyPath[2:])
		}
		if key, err := os.ReadFile(privateKeyPath); err != nil {
			privateKeyErr = fmt.Errorf("reading private key %q: %w", privateKeyPath, err)
			klog.Warningf("%v (continuing with non-SSH dumps)", privateKeyErr)
		} else if parsedKey, err := ssh.ParseRawPrivateKey(key); err != nil {
			privateKeyErr = fmt.Errorf("parsing private key %q: %w", privateKeyPath, err)
			klog.Warningf("%v (continuing with non-SSH dumps)", privateKeyErr)
		} else if s, err := ssh.NewSignerFromKey(parsedKey); err != nil {
			privateKeyErr = fmt.Errorf("creating signer for private key %q: %w", privateKeyPath, err)
			klog.Warningf("%v (continuing with non-SSH dumps)", privateKeyErr)
		} else {
			signer = s
			sshConfig = &ssh.ClientConfig{
				Config: ssh.Config{},
				User:   options.SSHUser,
				Auth: []ssh.AuthMethod{
					ssh.PublicKeys(signer),
				},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // toolbox dump connects to cluster nodes without managed host keys.
			}
			klog.Infof("will SSH using username %q", sshConfig.User)

			kr := agent.NewKeyring()
			if err := kr.Add(agent.AddedKey{PrivateKey: parsedKey}); err != nil {
				klog.Warningf("adding key to SSH agent: %v", err)
			} else {
				keyRing = kr
				defer func(kr agent.Agent) {
					_ = kr.RemoveAll()
				}(kr)
			}
		}

		bastionAddress := selectBastionAddress(cloudResources)

		dumper := dump.NewLogDumper(bastionAddress, sshConfig, keyRing, options.Dir, options.NodeDumpTimeout)
		dumper.SetDumpBGP(cluster.Spec.Networking.Calico != nil)
		dumper.SetExplicitSSHUser(options.ExplicitSSHUser)

		// Karpenter nodes never get the cluster SSH key pair (their EC2NodeClass has no key-name
		// field). When Karpenter is enabled, grant short-lived access via EC2 Instance Connect
		// before connecting, using the public key matching --private-key. A no-op without the agent.
		karpenterEnabled := cluster.Spec.Karpenter.IsEnabled()
		if awsCloud, ok := cloud.(awsup.AWSCloud); ok && karpenterEnabled && signer != nil {
			publicKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
			eicClient := ec2instanceconnect.NewFromConfig(awsCloud.Config())
			sshUser := options.SSHUser
			dumper.SetSSHAccessGranter(func(ctx context.Context, instanceID string) error {
				_, err := eicClient.SendSSHPublicKey(ctx, &ec2instanceconnect.SendSSHPublicKeyInput{
					InstanceId:     aws.String(instanceID),
					InstanceOSUser: aws.String(sshUser),
					SSHPublicKey:   aws.String(publicKey),
				})
				return err
			})
		}

		if awsCloud, ok := cloud.(awsup.AWSCloud); ok {
			ec2Client := awsCloud.EC2()
			dumper.SetConsoleOutputFetcher(func(ctx context.Context, instanceID string) ([]byte, error) {
				return getEC2ConsoleOutput(ctx, ec2Client, instanceID)
			})
		}

		// Run SSH node dumping and Kubernetes API resource/pod log dumping concurrently
		// because they hit independent bottlenecks (SSH vs apiserver).
		var dumpWG sync.WaitGroup
		dumpWG.Add(1)
		go func() {
			defer dumpWG.Done()
			if err := dumper.DumpAllNodes(ctx, nodes, options.MaxNodes, cloudResources); err != nil {
				klog.Warningf("error dumping nodes: %v", err)
			}
		}()

		if kubeConfig != nil && options.K8sResources {
			resDumper, err := dump.NewResourceDumper(kubeConfig, options.Output, options.Dir)
			if err != nil {
				klog.Warningf("error creating resource dumper: %v", err)
			} else {
				dumpWG.Add(1)
				go func() {
					defer dumpWG.Done()
					if err := resDumper.DumpResources(ctx); err != nil {
						klog.Warningf("error dumping resources: %v", err)
					}
				}()
			}

			podLogDumper, err := dump.NewPodLogDumper(kubeConfig, options.Dir)
			if err != nil {
				klog.Warningf("error creating pod log dumper: %v", err)
			} else {
				dumpWG.Add(1)
				go func() {
					defer dumpWG.Done()
					if err := podLogDumper.DumpLogs(ctx); err != nil {
						klog.Warningf("error dumping pod logs: %v", err)
					}
				}()
			}
		}

		dumpWG.Wait()
	}

	if cloudResources != nil {
		switch options.Output {
		case OutputYaml:
			b, err := kops.ToRawYaml(cloudResources)
			if err != nil {
				return fmt.Errorf("error marshaling yaml: %v", err)
			}
			_, err = out.Write(b)
			if err != nil {
				return fmt.Errorf("error writing to stdout: %v", err)
			}

		case OutputJSON:
			b, err := json.MarshalIndent(cloudResources, "", "  ")
			if err != nil {
				return fmt.Errorf("error marshaling json: %v", err)
			}
			_, err = out.Write(b)
			if err != nil {
				return fmt.Errorf("error writing to stdout: %v", err)
			}

		default:
			return fmt.Errorf("unsupported output format: %q", options.Output)
		}
	}
	return privateKeyErr
}

// selectBastionAddress chooses the SSH jump host from cloud resources:
//  1. A bastion load balancer DNS name, when present
//  2. A bastion instance with a public address (matched by role or name)
//  3. A control-plane instance with a public address (matched by role or name)
func selectBastionAddress(cloudResources *resources.Dump) string {
	if cloudResources == nil {
		return ""
	}
	for _, lb := range cloudResources.LoadBalancers {
		if strings.Contains(lb.Name, "bastion") && lb.DNSName != "" {
			return lb.DNSName
		}
	}
	for _, instance := range cloudResources.Instances {
		if len(instance.PublicAddresses) == 0 {
			continue
		}
		if slices.Contains(instance.Roles, "bastion") || strings.Contains(instance.Name, "bastion") {
			return instance.PublicAddresses[0]
		}
	}
	for _, instance := range cloudResources.Instances {
		if len(instance.PublicAddresses) == 0 {
			continue
		}
		if slices.Contains(instance.Roles, "control-plane") || slices.Contains(instance.Roles, "master") || strings.Contains(instance.Name, "control-plane") {
			return instance.PublicAddresses[0]
		}
	}
	return ""
}

// consoleOutputGetter is the subset of the EC2 API used by getEC2ConsoleOutput.
type consoleOutputGetter interface {
	GetConsoleOutput(ctx context.Context, params *ec2.GetConsoleOutputInput, optFns ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

// getEC2ConsoleOutput returns an instance's decoded console output, or nil, nil if none is captured
// yet. Latest is Nitro-only, so UnsupportedOperation falls back to the last snapshot.
func getEC2ConsoleOutput(ctx context.Context, ec2Client consoleOutputGetter, instanceID string) ([]byte, error) {
	response, err := ec2Client.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{
		InstanceId: aws.String(instanceID),
		Latest:     aws.Bool(true),
	})
	if awsup.AWSErrorCode(err) == "UnsupportedOperation" {
		klog.V(2).Infof("latest console output of instance %s unsupported, using last snapshot: %v", instanceID, err)
		response, err = ec2Client.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{
			InstanceId: aws.String(instanceID),
		})
		if err != nil {
			return nil, fmt.Errorf("getting console output snapshot: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("getting latest console output: %w", err)
	}

	encoded := aws.ToString(response.Output)
	if encoded == "" {
		return nil, nil
	}
	output, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decoding console output: %w", err)
	}
	return output, nil
}

// dumpCloudInstanceGroups records the cloud provider's view of the instance
// groups. Failures are logged rather than returned: the dump is diagnostic, and
// a missing section must not abort the rest of it.
func dumpCloudInstanceGroups(ctx context.Context, clientset simple.Clientset, cloud fi.Cloud, cluster *kops.Cluster, nodes []corev1.Node, dir string) {
	igList, err := clientset.InstanceGroupsFor(cluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.Warningf("error listing instance groups: %v", err)
		return
	}
	instanceGroups := make([]*kops.InstanceGroup, 0, len(igList.Items))
	for i := range igList.Items {
		instanceGroups = append(instanceGroups, &igList.Items[i])
	}
	if err := dump.DumpCloudInstanceGroups(ctx, cloud, cluster, instanceGroups, nodes, dir); err != nil {
		klog.Warningf("error dumping cloud instance groups: %v", err)
	}
}
