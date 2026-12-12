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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/commands"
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

// ToolboxDumpOptions configures the "kops toolbox dump" command.
type ToolboxDumpOptions struct {
	Output string

	ClusterName string

	Dir        string
	PrivateKey string
	// SSHUser overrides per-instance SSH usernames when explicitly set.
	// NewCmdToolboxDump clears the CLI default ("ubuntu") unless --ssh-user was
	// explicitly provided, allowing image metadata to take precedence while
	// preserving "ubuntu" as the final fallback.
	SSHUser         string
	MaxNodes        int
	NodeDumpTimeout time.Duration
	K8sResources    bool

	// CloudResources controls whether cloud resources are collected and printed.
	CloudResources bool
}

// InitDefaults initializes default values for ToolboxDumpOptions.
func (o *ToolboxDumpOptions) InitDefaults() {
	o.Output = OutputYaml
	o.PrivateKey = "~/.ssh/id_rsa"
	o.SSHUser = "ubuntu"
	o.MaxNodes = 500
	o.NodeDumpTimeout = time.Minute
	o.K8sResources = k8sResources != ""
	o.CloudResources = true
}

// NewCmdToolboxDump constructs the "kops toolbox dump" cobra command.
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
			opts := *options
			if !cmd.Flags().Changed("ssh-user") {
				opts.SSHUser = ""
			}
			return RunToolboxDump(cmd.Context(), f, out, &opts)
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

// RunToolboxDump collects cloud, Kubernetes, and node diagnostics according to
// options. Independent collectors continue running even when another subsystem
// (such as SSH credentials, cloud APIs, or the Kubernetes API) fails.
func RunToolboxDump(ctx context.Context, f commandutils.Factory, out io.Writer, options *ToolboxDumpOptions) (retErr error) {
	var artifacts *dump.Artifacts
	if options.Dir != "" {
		a, err := dump.NewArtifacts(options.Dir)
		if err != nil {
			return err
		}
		artifacts = a
		defer func() {
			a.RecordError(retErr)
			retErr = dump.SanitizedError(errors.Join(retErr, a.Close()))
		}()
	}

	if options.Output != OutputYaml && options.Output != OutputJSON {
		return fmt.Errorf("unsupported output format: %q", options.Output)
	}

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

	// Start Kubernetes discovery, resource, and pod-log collectors concurrently
	// with cloud API discovery so kubeconfig collection never stalls on cloud
	// credentials.
	var apiWG, snapshotWG sync.WaitGroup
	var nodes []corev1.Node
	if artifacts != nil {
		contextName := cluster.Name
		getter := genericclioptions.NewConfigFlags(true)
		getter.Context = &contextName
		config, err := getter.ToRESTConfig()
		if err != nil {
			artifacts.RecordError(fmt.Errorf("loading kubeconfig for %q: %w", contextName, err))
		} else if k8sDumper, err := dump.NewKubernetesDumper(ctx, config, options.Output, artifacts); err != nil {
			artifacts.RecordError(err)
		} else {
			snapshotWG.Go(func() {
				nodes = k8sDumper.Nodes()
			})
			if options.K8sResources {
				apiWG.Go(func() {
					k8sDumper.Dump(ctx)
				})
			}
		}
	}

	cloud, cloudErr := cloudup.BuildCloud(cluster)
	var inventory *resources.Dump
	if cloudErr == nil && options.CloudResources {
		inventory, cloudErr = cloudInventory(ctx, cloud, cluster)
	}

	// Preserve machine-readable cloud-only stdout (used by kubetest2).
	var outputErr error
	if inventory != nil {
		outputErr = writeCloudDump(out, options.Output, inventory)
	}
	if artifacts == nil {
		return dump.SanitizedError(errors.Join(cloudErr, outputErr))
	}

	snapshotWG.Wait()
	nodeOpts, keyErr := options.nodeOptions(cloud, cluster)
	if nodeOpts.KeyRing != nil {
		defer func() {
			_ = nodeOpts.KeyRing.RemoveAll()
		}()
	}

	if cloud != nil && ctx.Err() == nil {
		groups, err := commands.ReadAllInstanceGroups(ctx, clientset, cluster)
		if err != nil {
			artifacts.RecordError(fmt.Errorf("listing instance groups: %w", err))
		} else {
			report, err := artifacts.DumpCloudInstanceGroups(ctx, cloud, cluster, groups, nodes)
			if err != nil {
				artifacts.RecordError(fmt.Errorf("dumping cloud instance groups: %w", err))
			}
			if options.CloudResources {
				nodeOpts.Groups = report
			}
		}
	}

	artifacts.DumpAllNodes(ctx, nodes, inventory, nodeOpts)
	apiWG.Wait()
	return errors.Join(keyErr, cloudErr, outputErr, ctx.Err())
}

func cloudInventory(ctx context.Context, cloud fi.Cloud, cluster *kops.Cluster) (*resources.Dump, error) {
	// Bare-metal clusters have no cloud inventory API; node discovery uses the
	// Kubernetes API snapshot instead.
	if cloud.ProviderID() == kops.CloudProviderMetal {
		return &resources.Dump{}, nil
	}
	trackers, listErr := resourceops.ListResources(cloud, cluster)
	if listErr != nil && len(trackers) == 0 {
		return nil, listErr
	}
	inventory, err := resources.BuildDump(ctx, cloud, trackers)
	return inventory, errors.Join(listErr, err)
}

func writeCloudDump(out io.Writer, output string, inventory *resources.Dump) error {
	var b []byte
	var err error
	if output == OutputYaml {
		b, err = kops.ToRawYaml(inventory)
	} else {
		b, err = json.MarshalIndent(inventory, "", "  ")
	}
	if err != nil {
		return fmt.Errorf("marshaling cloud resources: %w", err)
	}
	if _, err := out.Write(b); err != nil {
		return fmt.Errorf("writing cloud resources: %w", err)
	}
	return nil
}

// nodeOptions configures node collection capabilities. Non-SSH hooks such as
// serial console capture are attached before reading the private key so they
// remain available even when SSH credentials are missing or invalid.
func (o *ToolboxDumpOptions) nodeOptions(cloud fi.Cloud, cluster *kops.Cluster) (dump.NodeOptions, error) {
	opts := dump.NodeOptions{
		SSHUser:  o.SSHUser,
		MaxNodes: o.MaxNodes,
		Timeout:  o.NodeDumpTimeout,
		DumpBGP:  cluster.Spec.Networking.Calico != nil,
	}

	awsCloud, isAWS := cloud.(awsup.AWSCloud)
	if isAWS {
		ec2Client := awsCloud.EC2()
		opts.ConsoleOutput = func(ctx context.Context, id string) ([]byte, error) {
			return getEC2ConsoleOutput(ctx, ec2Client, id)
		}
	}

	keyPath := o.PrivateKey
	if strings.HasPrefix(keyPath, "~/") {
		keyPath = filepath.Join(os.Getenv("HOME"), keyPath[2:])
	}
	key, err := os.ReadFile(keyPath) //nolint:gosec // --private-key is explicitly supplied by the user.
	if err != nil {
		return opts, fmt.Errorf("reading private key: %w", err)
	}
	raw, err := ssh.ParseRawPrivateKey(key)
	if err != nil {
		return opts, fmt.Errorf("parsing private key %q: %w", keyPath, err)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return opts, fmt.Errorf("creating SSH signer: %w", err)
	}

	keyRing := agent.NewKeyring()
	if err := keyRing.Add(agent.AddedKey{PrivateKey: raw}); err != nil {
		return opts, fmt.Errorf("adding key to SSH agent: %w", err)
	}

	opts.KeyRing = keyRing
	opts.SSHConfig = &ssh.ClientConfig{
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // Cluster nodes do not have managed host keys.
	}

	// Karpenter EC2NodeClasses omit key-name. Grant short-lived access via EC2
	// Instance Connect for the exact username that will connect.
	if isAWS && cluster.Spec.Karpenter.IsEnabled() {
		publicKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		eic := ec2instanceconnect.NewFromConfig(awsCloud.Config())
		opts.GrantSSHAccess = func(ctx context.Context, id, user string) error {
			_, err := eic.SendSSHPublicKey(ctx, &ec2instanceconnect.SendSSHPublicKeyInput{
				InstanceId:     aws.String(id),
				InstanceOSUser: aws.String(user),
				SSHPublicKey:   aws.String(publicKey),
			})
			return err
		}
	}
	return opts, nil
}

// consoleOutputGetter is the subset of the EC2 API used by getEC2ConsoleOutput.
type consoleOutputGetter interface {
	GetConsoleOutput(ctx context.Context, params *ec2.GetConsoleOutputInput, optFns ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

// getEC2ConsoleOutput returns an instance's decoded console output, or nil, nil
// if none is captured yet. Latest is Nitro-only, so UnsupportedOperation falls
// back to the last snapshot.
func getEC2ConsoleOutput(ctx context.Context, ec2Client consoleOutputGetter, instanceID string) ([]byte, error) {
	response, err := ec2Client.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{
		InstanceId: aws.String(instanceID),
		Latest:     aws.Bool(true),
	})
	if awsup.AWSErrorCode(err) == "UnsupportedOperation" {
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
