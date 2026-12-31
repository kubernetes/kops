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
	"flag"
	"fmt"
	"os"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/klogr"
	bootstrapapi "k8s.io/kops/clusterapi/bootstrap/kops/api/v1beta1"
	controlplaneapi "k8s.io/kops/clusterapi/controlplane/kops/api/v1beta1"
	"k8s.io/kops/cmd/kops-controller/controllers"
	"k8s.io/kops/cmd/kops-controller/pkg/config"
	pkgcontrollers "k8s.io/kops/cmd/kops-controller/pkg/controllers"
	"k8s.io/kops/cmd/kops-controller/pkg/server"
	"k8s.io/kops/pkg/apis/kops/v1alpha2"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/bootstrap/awsbootstrap"
	"k8s.io/kops/pkg/bootstrap/pkibootstrap/pkiverifier"
	"k8s.io/kops/pkg/client/simple"
	"k8s.io/kops/pkg/controllers/clusterapi"
	"k8s.io/kops/pkg/nodeidentity"
	nodeidentityaws "k8s.io/kops/pkg/nodeidentity/aws"
	nodeidentityazure "k8s.io/kops/pkg/nodeidentity/azure"
	"k8s.io/kops/pkg/nodeidentity/clusterapi/capimanager"
	nodeidentitydo "k8s.io/kops/pkg/nodeidentity/do"
	nodeidentitygce "k8s.io/kops/pkg/nodeidentity/gce"
	nodeidentityhetzner "k8s.io/kops/pkg/nodeidentity/hetzner"
	nodeidentitylinode "k8s.io/kops/pkg/nodeidentity/linode"
	nodeidentitymetal "k8s.io/kops/pkg/nodeidentity/metal"
	nodeidentityos "k8s.io/kops/pkg/nodeidentity/openstack"
	nodeidentityscw "k8s.io/kops/pkg/nodeidentity/scaleway"
	"k8s.io/kops/upup/pkg/fi/cloudup/azure"
	"k8s.io/kops/upup/pkg/fi/cloudup/do"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce/tpm/gcetpmverifier"
	"k8s.io/kops/upup/pkg/fi/cloudup/hetzner"
	linodecloudup "k8s.io/kops/upup/pkg/fi/cloudup/linode"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway"
	"k8s.io/kops/util/pkg/vfs"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"
	// +kubebuilder:scaffold:imports
)

var (
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	// +kubebuilder:scaffold:scheme
}

func main() {
	ctx := context.Background()

	klog.InitFlags(nil)
	// Opt into the new klog behavior so that -stderrthreshold is honored even
	// when -logtostderr=true (the default).
	// Ref: kubernetes/klog#212, kubernetes/klog#432
	flag.Set("legacy_stderr_threshold_behavior", "false") //nolint:errcheck
	flag.Set("stderrthreshold", "INFO")                   //nolint:errcheck

	// Disable metrics by default (avoid port conflicts, also risky because we are host network)
	metricsAddress := ":0"
	// flag.StringVar(&metricsAddr, "metrics-addr", metricsAddress, "The address the metric endpoint binds to.")

	configPath := "/etc/kubernetes/kops-controller/config.yaml"
	flag.StringVar(&configPath, "conf", configPath, "Location of yaml configuration file")

	flag.Parse()

	if configPath == "" {
		klog.Fatalf("must specify --conf")
	}

	var opt config.Options
	opt.PopulateDefaults()

	{
		b, err := os.ReadFile(configPath)
		if err != nil {
			klog.Fatalf("failed to read configuration file %q: %v", configPath, err)
		}

		if err := yaml.Unmarshal(b, &opt); err != nil {
			klog.Fatalf("failed to parse configuration file %q: %v", configPath, err)
		}
	}

	ctrl.SetLogger(klogr.New())

	scheme, err := buildScheme(&opt)
	if err != nil {
		setupLog.Error(err, "error building scheme")
		os.Exit(1)
	}

	kubeConfig := ctrl.GetConfigOrDie()
	kubeConfig.Burst = 300
	kubeConfig.QPS = 150

	mgr, err := ctrl.NewManager(kubeConfig, ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: metricsAddress,
		},
		LeaderElection:   true,
		LeaderElectionID: "kops-controller-leader",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	vfsContext := vfs.NewVFSContext()

	var capiManager *capimanager.Manager
	if opt.CAPI.IsEnabled() {
		capiManager = capimanager.NewManager(mgr.GetClient())
	}

	var clientset simple.Clientset

	if opt.Server != nil {
		// Every /bootstrap request does one uncached single-key Node GET (and for direct GCE
		// Karpenter instances, a NodeClaim lookup), and nodes retry until they join, so offered
		// load scales with node count. Rely on API priority and fairness.
		bootstrapConfig := rest.CopyConfig(mgr.GetConfig())
		bootstrapConfig.QPS = -1

		uncachedClient, err := client.New(bootstrapConfig, client.Options{
			Scheme: mgr.GetScheme(),
			Mapper: mgr.GetRESTMapper(),
		})
		if err != nil {
			setupLog.Error(err, "error creating uncached client")
			os.Exit(1)
		}

		var verifiers []bootstrap.Verifier
		if opt.Server.Provider.AWS != nil {
			verifier, err := awsbootstrap.NewAWSVerifier(ctx, opt.Server.Provider.AWS)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.GCE != nil {
			verifier, err := gcetpmverifier.NewTPMVerifier(opt.Server.Provider.GCE, capiManager, uncachedClient)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.Hetzner != nil {
			verifier, err := hetzner.NewHetznerVerifier(opt.Server.Provider.Hetzner)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.OpenStack != nil {
			verifier, err := openstack.NewOpenstackVerifier(opt.Server.Provider.OpenStack)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.DigitalOcean != nil {
			verifier, err := do.NewVerifier(ctx, opt.Server.Provider.DigitalOcean)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.Scaleway != nil {
			verifier, err := scaleway.NewScalewayVerifier(ctx, opt.Server.Provider.Scaleway)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.Azure != nil {
			verifier, err := azure.NewAzureVerifier(ctx, opt.Server.Provider.Azure)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}
		if opt.Server.Provider.Linode != nil {
			verifier, err := linodecloudup.NewLinodeVerifier(opt.Server.Provider.Linode)
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}

		if opt.Server.PKI != nil {
			verifier, err := pkiverifier.NewVerifier(opt.Server.PKI, mgr.GetClient())
			if err != nil {
				setupLog.Error(err, "unable to create verifier")
				os.Exit(1)
			}
			verifiers = append(verifiers, verifier)
		}

		if len(verifiers) == 0 {
			klog.Fatalf("server verifiers not provided")
		}

		verifier := bootstrap.NewChainVerifier(verifiers...)

		srv, err := server.NewServer(vfsContext, &opt, verifier, uncachedClient)
		if err != nil {
			setupLog.Error(err, "unable to create server")
			os.Exit(1)
		}
		clientset = srv.GetClientset()
		mgr.Add(srv)
		autoRepairEnabled := opt.AutoRepair != nil && opt.AutoRepair.Enabled
		gracePeriod := 5 * time.Minute
		maxRepairs := 2
		if opt.AutoRepair != nil {
			if opt.AutoRepair.NotReadyGraceSec > 0 {
				gracePeriod = time.Duration(opt.AutoRepair.NotReadyGraceSec) * time.Second
			}
			if opt.AutoRepair.MaxRepairsPerCycle > 0 {
				maxRepairs = opt.AutoRepair.MaxRepairsPerCycle
			}
		}
		mgr.Add(&pkgcontrollers.ClusterReconciler{
			Interval: 60 * time.Second,
			DryRun:   !autoRepairEnabled,
			Detect: func(ctx context.Context) ([]pkgcontrollers.DriftItem, error) {
				cluster, err := clientset.GetCluster(ctx, opt.ClusterName)
				if err != nil {
					return nil, err
				}
				igs, err := clientset.InstanceGroupsFor(cluster).List(ctx, metav1.ListOptions{})
				if err != nil {
					return nil, err
				}
				var nodes corev1.NodeList
				if err := mgr.GetClient().List(ctx, &nodes); err != nil {
					return nil, err
				}
				drift := pkgcontrollers.DetectInstanceGroupMinSizeDrift(igs.Items, nodes.Items)
				drift = append(drift, pkgcontrollers.DetectUnhealthyNodes(nodes.Items, gracePeriod, time.Now())...)
				for _, item := range drift {
					klog.Warningf("ClusterReconciler drift: %s %s desired=%s observed=%s", item.Resource, item.Field, item.Desired, item.Observed)
				}
				return drift, nil
			},
			Remediate: func(ctx context.Context, items []pkgcontrollers.DriftItem) error {
				for _, item := range pkgcontrollers.CapDriftItems(items, maxRepairs) {
					if len(item.Resource) <= len("Node/") || item.Resource[:5] != "Node/" {
						continue
					}
					nodeName := item.Resource[5:]
					var node corev1.Node
					if err := mgr.GetClient().Get(ctx, client.ObjectKey{Name: nodeName}, &node); err != nil {
						continue
					}
					patch := client.MergeFrom(node.DeepCopy())
					node.Spec.Unschedulable = true
					if node.Annotations == nil {
						node.Annotations = map[string]string{}
					}
					node.Annotations["kops.k8s.io/auto-repair-requested"] = time.Now().UTC().Format(time.RFC3339)
					if err := mgr.GetClient().Patch(ctx, &node, patch); err != nil {
						return err
					}
					klog.Infof("ClusterReconciler cordoned unhealthy node %q for auto-repair", nodeName)
				}
				return nil
			},
		})
		if opt.ControlPlaneAutoscaler != nil {
			cp := opt.ControlPlaneAutoscaler
			mgr.Add(&pkgcontrollers.ControlPlaneAutoscaler{
				Interval:          60 * time.Second,
				MinReplicas:       cp.MinReplicas,
				MaxReplicas:       cp.MaxReplicas,
				NodesPerReplica:   cp.NodesPerReplica,
				ScaleDownCooldown: time.Duration(cp.ScaleDownCooldownS) * time.Second,
				DryRun:            !cp.Enabled,
				ObserveNodes: func(ctx context.Context) (int, error) {
					var nodes corev1.NodeList
					if err := mgr.GetClient().List(ctx, &nodes); err != nil {
						return 0, err
					}
					return len(nodes.Items), nil
				},
				ObserveCurrent: func(ctx context.Context) (int, error) {
					var nodes corev1.NodeList
					if err := mgr.GetClient().List(ctx, &nodes); err != nil {
						return 0, err
					}
					cpCount := 0
					for i := range nodes.Items {
						if _, ok := nodes.Items[i].Labels["node-role.kubernetes.io/api-server"]; ok {
							cpCount++
						} else if _, ok := nodes.Items[i].Labels["node-role.kubernetes.io/control-plane"]; ok {
							cpCount++
						}
					}
					return cpCount, nil
				},
				ApplyScale: func(ctx context.Context, desired int) error {
					cm := &corev1.ConfigMap{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "kops-control-plane-autoscaler",
							Namespace: "kube-system",
						},
					}
					err := mgr.GetClient().Get(ctx, client.ObjectKeyFromObject(cm), cm)
					if err != nil && !apierrors.IsNotFound(err) {
						return err
					}
					if cm.Data == nil {
						cm.Data = map[string]string{}
					}
					cm.Data["targetReplicas"] = fmt.Sprintf("%d", desired)
					cm.Data["updatedAt"] = time.Now().UTC().Format(time.RFC3339)
					if apierrors.IsNotFound(err) {
						return mgr.GetClient().Create(ctx, cm)
					}
					return mgr.GetClient().Update(ctx, cm)
				},
			})
		}
	}

	if opt.EnableCloudIPAM {
		if err := setupCloudIPAM(ctx, mgr, &opt); err != nil {
			setupLog.Error(err, "unable to setup cloud IPAM")
			os.Exit(1)

		}
	}

	if err := addNodeController(ctx, mgr, &opt); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "NodeController")
		os.Exit(1)
	}

	// +kubebuilder:scaffold:builder

	if opt.CAPI.IsEnabled() {
		if clientset == nil {
			setupLog.Error(fmt.Errorf("clientset is not initialized"), "registering Cluster API controllers")
			os.Exit(1)
		}
		if err := clusterapi.RegisterControllers(mgr, clientset); err != nil {
			setupLog.Error(err, "registering Cluster API controllers")
			os.Exit(1)
		}
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

func buildScheme(opt *config.Options) (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("error registering corev1: %v", err)
	}
	if err := v1alpha2.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("error registering kops/v1alpha2 API: %v", err)
	}
	// Needed so that the leader-election system can post events
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("error registering coordinationv1: %v", err)
	}
	if opt.CAPI.IsEnabled() {
		if err := bootstrapapi.AddToScheme(scheme); err != nil {
			return nil, fmt.Errorf("error registering kops bootstrap cluster API: %v", err)
		}
		if err := controlplaneapi.AddToScheme(scheme); err != nil {
			return nil, fmt.Errorf("error registering kops control-plane cluster API: %v", err)
		}
	}

	return scheme, nil
}

func addNodeController(ctx context.Context, mgr manager.Manager, opt *config.Options) error {
	var capiManager *capimanager.Manager
	if opt.CAPI.IsEnabled() {
		capiManager = capimanager.NewManager(mgr.GetClient())
	}

	var identifier nodeidentity.Identifier
	var err error
	switch opt.Cloud {
	case "aws":
		identifier, err = nodeidentityaws.New(ctx, opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "gce":
		identifier, err = nodeidentitygce.New(opt.ClusterName, capiManager, mgr.GetAPIReader())
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "openstack":
		identifier, err = nodeidentityos.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "digitalocean":
		identifier, err = nodeidentitydo.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "hetzner":
		identifier, err = nodeidentityhetzner.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "azure":
		identifier, err = nodeidentityazure.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "scaleway":
		identifier, err = nodeidentityscw.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building node identifier: %w", err)
		}

	case "metal":
		identifier, err = nodeidentitymetal.New()
		if err != nil {
			return fmt.Errorf("error building metal node identifier: %w", err)
		}

	case "linode":
		identifier, err = nodeidentitylinode.New(opt.CacheNodeidentityInfo)
		if err != nil {
			return fmt.Errorf("error building linode node identifier: %w", err)
		}

	case "":
		return fmt.Errorf("must specify cloud")

	default:
		return fmt.Errorf("identifier for cloud %q not implemented", opt.Cloud)
	}

	nodeController, err := controllers.NewNodeReconciler(mgr, identifier)
	if err != nil {
		return err
	}
	if err := nodeController.SetupWithManager(mgr); err != nil {
		return err
	}

	return nil
}

// Reconciler is the interface for a standard Reconciler.
type Reconciler interface {
	SetupWithManager(mgr manager.Manager) error
}

func setupCloudIPAM(ctx context.Context, mgr manager.Manager, opt *config.Options) error {
	setupLog.Info("enabling IPAM controller")
	var controller Reconciler
	switch opt.Cloud {
	case "aws":
		ipamController, err := controllers.NewAWSIPAMReconciler(ctx, mgr)
		if err != nil {
			return fmt.Errorf("creating aws IPAM controller: %w", err)
		}
		controller = ipamController
	case "gce":
		ipamController, err := controllers.NewGCEIPAMReconciler(mgr)
		if err != nil {
			return fmt.Errorf("creating gce IPAM controller: %w", err)
		}
		controller = ipamController
	case "metal":
		ipamController, err := controllers.NewMetalIPAMReconciler(ctx, mgr)
		if err != nil {
			return fmt.Errorf("creating metal IPAM controller: %w", err)
		}
		controller = ipamController
	default:
		return fmt.Errorf("kOps IPAM controller is not supported on cloud %q", opt.Cloud)
	}

	if err := controller.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("registering IPAM controller: %w", err)
	}

	return nil
}
