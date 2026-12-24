#!/usr/bin/env bash

# Copyright 2023 The Kubernetes Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -e
set -x

if [[ "${JOB_TYPE}" == "presubmit" && "${REPO_OWNER}/${REPO_NAME}" == "kubernetes/kops" ]]; then
  make test-e2e-install
fi

REPO_ROOT=$(git rev-parse --show-toplevel)
if [[ -z "${K8S_VERSION:-}" ]]; then
  K8S_VERSION=https://dl.k8s.io/ci/latest.txt
fi

# Default Scale Scenario to performance
if [[ -z "${SCALE_SCENARIO:-}" ]]; then
  SCALE_SCENARIO="performance"
  export SCALE_SCENARIO
fi

# Default cloud provider to aws
if [[ -z "${CLOUD_PROVIDER:-}" ]]; then
  CLOUD_PROVIDER="aws"
fi
echo "CLOUD_PROVIDER=${CLOUD_PROVIDER}"
if [[ -z "${ADMIN_ACCESS:-}" ]]; then
  ADMIN_ACCESS="0.0.0.0/0" # Or use your IPv4 with /32
fi
echo "ADMIN_ACCESS=${ADMIN_ACCESS}"

KOPS_SCHEDULER_QPS="${KOPS_SCHEDULER_QPS:-100}"
KOPS_SCHEDULER_BURST="${KOPS_SCHEDULER_BURST:-100}"
KOPS_CONTROLLER_MANAGER_QPS="${KOPS_CONTROLLER_MANAGER_QPS:-500}"
KOPS_CONTROLLER_MANAGER_BURST="${KOPS_CONTROLLER_MANAGER_BURST:-500}"
KOPS_APISERVER_MAX_REQUESTS_INFLIGHT="${KOPS_APISERVER_MAX_REQUESTS_INFLIGHT:-640}"
ETCD_QUOTA_BACKEND_BYTES="${ETCD_QUOTA_BACKEND_BYTES:-8589934592}"
ETCD_WATCH_PROGRESS_NOTIFY_INTERVAL="${ETCD_WATCH_PROGRESS_NOTIFY_INTERVAL:-5s}"
# Off by default: recording every blocking event takes about a quarter of kube-apiserver's CPU in the 5000 node tests.
KOPS_CONTENTION_PROFILING="${KOPS_CONTENTION_PROFILING:-false}"
echo "KOPS_SCHEDULER_QPS=${KOPS_SCHEDULER_QPS} KOPS_SCHEDULER_BURST=${KOPS_SCHEDULER_BURST}"
echo "KOPS_CONTROLLER_MANAGER_QPS=${KOPS_CONTROLLER_MANAGER_QPS} KOPS_CONTROLLER_MANAGER_BURST=${KOPS_CONTROLLER_MANAGER_BURST}"
echo "KOPS_APISERVER_MAX_REQUESTS_INFLIGHT=${KOPS_APISERVER_MAX_REQUESTS_INFLIGHT}"

# cilium does not yet pass conformance tests (shared hostport test)
#create_args="--networking cilium"
create_args=()
if [[ "${SCALE_SCENARIO}" == "correctness" ]]; then
  # Correctness Scale tests require nfs packages
  if [[ "${INSTANCE_NAME:-}" == *ami-amazon-linux* ]]; then
    create_args+=("--set spec.packages=nfs-utils")
  else
    create_args+=("--set spec.packages=nfs-common")
  fi
fi
if [[ "${CLOUD_PROVIDER}" == "aws" ]]; then
  create_args+=("--network-cidr=10.0.0.0/16,10.1.0.0/16,10.2.0.0/16,10.3.0.0/16,10.4.0.0/16,10.5.0.0/16,10.6.0.0/16,10.7.0.0/16,10.8.0.0/16,10.9.0.0/16,10.10.0.0/16,10.11.0.0/16,10.12.0.0/16")
  create_args+=("--node-size=${NODE_SIZE:-t3a.medium,t3.medium,t3a.large,c5a.large,t3.large,c5.large,m5a.large,m6a.large,m5.large,c7a.large,r5a.large,r6a.large,m7a.large}")
  create_args+=("--node-volume-size=20")
  create_args+=("--control-plane-volume-size=500")
  create_args+=("--zones=us-east-2a,us-east-2b,us-east-2c")
  create_args+=("--image=${INSTANCE_IMAGE:-ssm:/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id}")
  # TODO: track failures of tests (HostPort & OIDC) when using `--dns=none`
  create_args+=("--dns=none")
  # Each kubelet reads its CSINode from the API server on every refresh: about 500 GETs per second at 5000 nodes.
  create_args+=("--set spec.cloudProvider.aws.ebsCSIDriver.nodeAllocatableUpdatePeriodSeconds=0")
fi
if [[ "${CLOUD_PROVIDER}" == "gce" ]]; then
  if [[ -z "${GCE_VOLUME_TYPE:-}" ]]; then
    case "${CONTROL_PLANE_SIZE:-}" in
      n1-*|n2-*|n2d-*|e2-*)
        GCE_VOLUME_TYPE="pd-ssd"
        ;;
      *)
        GCE_VOLUME_TYPE="hyperdisk-balanced"
        ;;
    esac
  fi
  create_args+=("--zones=us-east1-b,us-east1-c,us-east1-d")
  create_args+=("--control-plane-zones=${CONTROL_PLANE_ZONES:-us-east1-b}")
  create_args+=("--node-size=${NODE_SIZE:-e2-medium}")
  create_args+=("--node-volume-size=30")
  create_args+=("--control-plane-volume-size=1000")
  create_args+=("--gce-service-account=default")
  create_args+=("--topology=private")
  create_args+=("--image=${INSTANCE_IMAGE:-ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20261016}")
  create_args+=("--set spec.networking.podCIDR=10.64.0.0/10")
  create_args+=("--set spec.networking.subnets[0].cidr=10.128.0.0/15")
  create_args+=("--set spec.networking.serviceClusterIPRange=10.130.0.0/15")
  create_args+=("--set spec.networking.nonMasqueradeCIDR=10.64.0.0/10")
  create_args+=("--set spec.kubeProxy.nodePortAddresses=0.0.0.0/0")
  if [[ "${GCE_VOLUME_TYPE}" == hyperdisk-* ]]; then
    create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeIOPS=10000")
    create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeThroughput=1000")
  fi
  create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeSize=120")
  create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeType=${GCE_VOLUME_TYPE}")
fi
create_args+=("--networking=${CNI_PLUGIN:-calico}")
if [[ "${CNI_PLUGIN}" == "amazonvpc" ]]; then
  create_args+=("--set spec.networking.amazonVPC.env=ENABLE_PREFIX_DELEGATION=true")
fi
# bind metrics to all interfaces so Prometheus can scrape etcd metrics
create_args+=("--set spec.etcdClusters[0].manager.listenMetricsURLs=http://0.0.0.0:2382")
create_args+=("--set spec.etcdClusters[1].manager.listenMetricsURLs=http://0.0.0.0:2384")
create_args+=("--set spec.etcdClusters[*].manager.env=ETCD_QUOTA_BACKEND_BYTES=${ETCD_QUOTA_BACKEND_BYTES}")
create_args+=("--set spec.etcdClusters[*].manager.env=ETCD_ENABLE_PPROF=true")
if [[ -n "${ETCD_WATCH_PROGRESS_NOTIFY_INTERVAL}" ]]; then
  create_args+=("--set spec.etcdClusters[*].manager.env=ETCD_WATCH_PROGRESS_NOTIFY_INTERVAL=${ETCD_WATCH_PROGRESS_NOTIFY_INTERVAL}")
fi
create_args+=("--set spec.etcdClusters[0].manager.listenClientHTTPURLs=http://localhost:2385")
create_args+=("--set spec.etcdClusters[1].manager.listenClientHTTPURLs=http://localhost:2386")
create_args+=("--set spec.updatePolicy=external")
if [[ -n "${ETCD_VERSION:-}" ]]; then
  create_args+=("--set spec.etcdClusters[*].version=${ETCD_VERSION}")
fi
create_args+=("--set spec.cloudControllerManager.concurrentNodeSyncs=5")
create_args+=("--set spec.kubelet.maxPods=96")
create_args+=("--set spec.kubelet.kubeAPIQPS=100")
create_args+=("--set spec.kubeScheduler.authorizationAlwaysAllowPaths=/healthz")
create_args+=("--set spec.kubeScheduler.authorizationAlwaysAllowPaths=/livez")
create_args+=("--set spec.kubeScheduler.authorizationAlwaysAllowPaths=/readyz")
create_args+=("--set spec.kubeScheduler.authorizationAlwaysAllowPaths=/metrics")
create_args+=("--set spec.kubeScheduler.qps=${KOPS_SCHEDULER_QPS}")
create_args+=("--set spec.kubeScheduler.burst=${KOPS_SCHEDULER_BURST}")
create_args+=("--set spec.kubeScheduler.enableProfiling=true")
create_args+=("--set spec.kubeScheduler.enableContentionProfiling=${KOPS_CONTENTION_PROFILING}")
create_args+=("--set spec.kubeControllerManager.endpointUpdatesBatchPeriod=500ms")
create_args+=("--set spec.kubeControllerManager.endpointSliceUpdatesBatchPeriod=500ms")
create_args+=("--set spec.kubeControllerManager.kubeAPIQPS=${KOPS_CONTROLLER_MANAGER_QPS}")
create_args+=("--set spec.kubeControllerManager.kubeAPIBurst=${KOPS_CONTROLLER_MANAGER_BURST}")
create_args+=("--set spec.kubeControllerManager.enableProfiling=true")
create_args+=("--set spec.kubeControllerManager.enableContentionProfiling=${KOPS_CONTENTION_PROFILING}")
# inflight requests are bit higher than what currently upstream uses for GCE scale tests
create_args+=("--set spec.kubeAPIServer.maxRequestsInflight=${KOPS_APISERVER_MAX_REQUESTS_INFLIGHT}")
create_args+=("--set spec.kubeAPIServer.maxMutatingRequestsInflight=0")
create_args+=("--set spec.kubeAPIServer.enableProfiling=true")
create_args+=("--set spec.kubeAPIServer.enableContentionProfiling=${KOPS_CONTENTION_PROFILING}")
create_args+=("--set spec.kubeAPIServer.logLevel=3")
create_args+=("--set spec.kubeAPIServer.deleteCollectionWorkers=16")
create_args+=("--set spec.kubeAPIServer.compactionInterval=150s")
create_args+=("--set spec.kubeAPIServer.image=ghcr.io/jefftree/kube-apiserver:v9-79bcca8-20kbopt@sha256:1967829139483bf4f409e2d3b270f9a9ed876df3a694f799d991b38904bb288b")

# this is required for Prometheus server to scrape metrics endpoint on APIServer
create_args+=("--set spec.kubeAPIServer.anonymousAuth=true")
create_args+=("--set spec.kubeProxy.proxyMode=${KUBE_PROXY_MODE:-nftables}")
# this is required for prometheus to scrape kube-proxy metrics endpoint
create_args+=("--set spec.kubeProxy.metricsBindAddress=0.0.0.0:10249")
# bump coredns memory on large clusters
if [[ "${KUBE_NODE_COUNT:-100}" -ge 5000 ]]; then
  create_args+=("--set spec.kubeDNS.memoryRequest=340Mi")
  create_args+=("--set spec.kubeDNS.memoryLimit=340Mi")
  # Match periodic ci-kubernetes-e2e-gce-scale-performance-5000 (20 KB pods) for apples-to-apples comparison.
  export CL2_REALISTIC_POD_SIZE_KB="${CL2_REALISTIC_POD_SIZE_KB:-20}"
fi
create_args+=("--node-count=${KUBE_NODE_COUNT:-100}")
create_args+=("--control-plane-count=${CONTROL_PLANE_COUNT:-1}")
if [[ "${CLOUD_PROVIDER}" == "gce" ]]; then
  create_args+=("--control-plane-size=${CONTROL_PLANE_SIZE:-c3-standard-8}")
else
  create_args+=("--control-plane-size=${CONTROL_PLANE_SIZE:-c5.2xlarge}")
fi

# Enable HTTP for events etcd to reduce TLS overhead in scale tests
KOPS_FEATURE_FLAGS="EtcdEventsHTTP,${KOPS_FEATURE_FLAGS:-}"

# AWS ONLY feature flags
if [[ "${CLOUD_PROVIDER}" == "aws" ]]; then
  # Enable creating a single nodes instance group
  KOPS_FEATURE_FLAGS="AWSSingleNodesInstanceGroup,${KOPS_FEATURE_FLAGS:-}"
  create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeIOPS=10000")
  create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeSize=120")
  create_args+=("--set spec.etcdClusters[*].etcdMembers[*].volumeType=io2")
  if [[ "${ENABLE_AWS_LOAD_BALANCER_CONTROLLER:-false}" == "true" ]]; then
    create_args+=("--set=cluster.spec.cloudProvider.aws.loadBalancerController.enabled=true")
    create_args+=("--set=cluster.spec.cloudProvider.aws.loadBalancerController.defaultLoadBalancerScheme=internet-facing")
    create_args+=("--set=cluster.spec.cloudProvider.aws.loadBalancerController.cpuLimit=${AWS_LOAD_BALANCER_CONTROLLER_CPU_LIMIT:-400m}")
    create_args+=("--set=cluster.spec.cloudProvider.aws.loadBalancerController.memoryLimit=${AWS_LOAD_BALANCER_CONTROLLER_MEMORY_LIMIT:-1Gi}")
    create_args+=("--set=cluster.spec.certManager.enabled=true")
  fi
fi
echo "KOPS_FEATURE_FLAGS=${KOPS_FEATURE_FLAGS}"

# Note that these arguments for kubetest2
KUBETEST2_ARGS=()
KUBETEST2_ARGS+=("-v=2")
KUBETEST2_ARGS+=("--max-nodes-to-dump=${MAX_NODES_TO_DUMP:-5}")
KUBETEST2_ARGS+=("--node-dump-timeout=${NODE_DUMP_TIMEOUT:-5m}")
# Tolerate up to 2 nodes failing to join on 5k clusters.
if [[ "${KUBE_NODE_COUNT:-100}" -ge 5000 ]]; then
  KUBETEST2_ARGS+=("--max-unready-nodes=${MAX_UNREADY_NODES:-2}")
fi
KUBETEST2_ARGS+=("--cloud-provider=${CLOUD_PROVIDER}")
KUBETEST2_ARGS+=("--cluster-name=${CLUSTER_NAME:-}")
KUBETEST2_ARGS+=("--admin-access=${ADMIN_ACCESS:-}")
KUBETEST2_ARGS+=("--env=KOPS_FEATURE_FLAGS=${KOPS_FEATURE_FLAGS}")
KUBETEST2_ARGS+=("--pre-test-cmd=${REPO_ROOT}/tests/e2e/scenarios/scalability/pre-test.sh")
KUBETEST2_ARGS+=("--post-test-cmd=${REPO_ROOT}/tests/e2e/scenarios/scalability/post-test.sh")
if [[ -n "${KUBE_FEATURE_GATES:-}" ]]; then
  KUBETEST2_ARGS+=("--kubernetes-feature-gates=${KUBE_FEATURE_GATES}")
fi
if [[ "${JOB_TYPE}" == "presubmit" && "${REPO_OWNER}/${REPO_NAME}" == "kubernetes/kops" ]]; then
  KUBETEST2_ARGS+=("--build")
  KUBETEST2_ARGS+=("--kops-binary-path=${GOPATH}/src/k8s.io/kops/.build/dist/linux/$(go env GOARCH)/kops")
elif [[ "${JOB_TYPE}" == "presubmit" && "${REPO_OWNER}/${REPO_NAME}" == "kubernetes/kubernetes" ]]; then
  KUBETEST2_ARGS+=("--build")
  KUBETEST2_ARGS+=("--build-kubernetes=true")
  # Scale clusters run linux/amd64 nodes only, so build a single arch instead of
  # the full multi-arch release matrix.
  KUBETEST2_ARGS+=("--target-build-arch=linux/amd64")
  KUBETEST2_ARGS+=("--kops-version-marker=${KOPS_VERSION_MARKER:-https://storage.googleapis.com/k8s-staging-kops/kops/releases/markers/master/latest-ci.txt}")
  cd "${GOPATH}/src/k8s.io/kubernetes"
else
  KUBETEST2_ARGS+=("--kops-version-marker=${KOPS_VERSION_MARKER:-https://storage.googleapis.com/k8s-staging-kops/kops/releases/markers/master/latest-ci.txt}")
fi

if [[ "${CLOUD_PROVIDER}" == "gce" ]]; then
  if [[ -n "${GCP_PROJECT:-}" ]]; then
    KUBETEST2_ARGS+=("--gcp-project=${GCP_PROJECT}")
  else
    KUBETEST2_ARGS+=("--boskos-resource-type=${BOSKOS_RESOURCE_TYPE:-scalability-project}")
  fi
  KUBETEST2_ARGS+=("--control-plane-instance-group-overrides=spec.rootVolume.type=${GCE_VOLUME_TYPE}")
  if [[ "${GCE_VOLUME_TYPE}" == hyperdisk-* ]]; then
    KUBETEST2_ARGS+=("--control-plane-instance-group-overrides=spec.rootVolume.iops=10000")
    KUBETEST2_ARGS+=("--control-plane-instance-group-overrides=spec.rootVolume.throughput=1000")
  fi
  KUBETEST2_ARGS+=("--control-plane-instance-group-overrides=spec.associatePublicIP=true")
elif [[ "${CLOUD_PROVIDER}" == "aws" ]]; then
  KUBETEST2_ARGS+=("--control-plane-instance-group-overrides=spec.rootVolume.type=io2")
fi

# More time for bigger clusters
KUBETEST2_ARGS+=("--validation-wait=75m")
KUBETEST2_ARGS+=("--validation-count=3")
KUBETEST2_ARGS+=("--validation-interval=60s")

# The caller can set DELETE_CLUSTER=false to stop us deleting the cluster
if [[ -z "${DELETE_CLUSTER:-}" ]]; then
  DELETE_CLUSTER="true"
fi

if [[ "${DELETE_CLUSTER:-}" == "true" ]]; then
  KUBETEST2_ARGS+=("--down")
fi

# this is used as a label to select kube-proxy pods on kops for kube-proxy service
# used by CL2 Prometheus here https://github.com/kubernetes/perf-tests/blob/master/clusterloader2/pkg/prometheus/manifests/default/kube-proxy-service.yaml#L2
export PROMETHEUS_KUBE_PROXY_SELECTOR_KEY="k8s-app"
export ETCD_PORT="4001" # we want cl2 to use this port for etcd instead of 2379
if [[ "${CLOUD_PROVIDER}" == "aws" && "${SCALE_SCENARIO}" == "performance" ]]; then
  # CL2 uses KUBE_SSH_KEY_PATH path to ssh to instances for scraping metrics
  cat > "${GOPATH}"/src/k8s.io/perf-tests/clusterloader2/testing/load/overrides.yaml <<EOL
  # we are not testing PVS at this point
  CL2_ENABLE_PVS: false
  ENABLE_RESTART_COUNT_CHECK: false
EOL
  cat "${GOPATH}"/src/k8s.io/perf-tests/clusterloader2/testing/load/overrides.yaml
elif [[ "${SCALE_SCENARIO}" == "performance" ]]; then
  cat > "${GOPATH}"/src/k8s.io/perf-tests/clusterloader2/testing/load/overrides.yaml <<EOL
  # setting a default value here to avoid an incorrect yaml file
  CL2_ENABLE_PVS: true
EOL
fi

CLUSTERLOADER2_ARGS=()
if [[ -n "${KOPS_CL2_TEST_CONFIG}" ]]; then
  CLUSTERLOADER2_ARGS+=("--test-configs=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/${KOPS_CL2_TEST_CONFIG}")
else
  CLUSTERLOADER2_ARGS+=("--test-configs=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/load/config.yaml")
  CLUSTERLOADER2_ARGS+=("--test-configs=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/access-tokens/config.yaml")
  CLUSTERLOADER2_ARGS+=("--test-configs=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/huge-service/config.yaml")
  CLUSTERLOADER2_ARGS+=("--test-overrides=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/load/overrides.yaml")
  CLUSTERLOADER2_ARGS+=("--test-overrides=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/experiments/enable_restart_count_check.yaml")
  CLUSTERLOADER2_ARGS+=("--test-overrides=${GOPATH}/src/k8s.io/perf-tests/clusterloader2/testing/experiments/ignore_known_gce_container_restarts.yaml")
  CLUSTERLOADER2_ARGS+=("--extra-args=--experimental-prometheus-snapshot-to-report-dir=true")
  CLUSTERLOADER2_ARGS+=("--v=2")
fi

if [[ "${SCALE_SCENARIO:performance}" == "correctness" ]]; then
  if [[ "${CLOUD_PROVIDER}" == "aws" ]]; then
    # One API load balancer address: with three, a new e2e connection can reuse the source port of a live one and reset it.
    create_args+=("--set spec.api.loadBalancer.subnets[0].name=us-east-2a")
  fi
  TEST_PACKAGE_ARGS=()
  if [[ "${JOB_TYPE}" == "presubmit" && "${REPO_OWNER}/${REPO_NAME}" == "kubernetes/kubernetes" ]]; then
    TEST_PACKAGE_ARGS+=("--use-built-binaries=true")
  else
    TEST_PACKAGE_ARGS+=("--test-package-url=https://dl.k8s.io")
    TEST_PACKAGE_ARGS+=("--test-package-dir=ci")
    TEST_PACKAGE_ARGS+=("--test-package-marker=${K8S_VERSION##*/}")
  fi
  kubetest2 kops "${KUBETEST2_ARGS[@]}" \
    --up \
    --metadata=variant="${EXPERIMENT_VARIANT:-base}" \
    --kubernetes-version="${K8S_VERSION}" \
    --create-args="${create_args[*]}" \
    --test=kops \
    -- \
    "${TEST_PACKAGE_ARGS[@]}" \
    --skip-regex="${SKIP_REGEX-\[Serial\]|\[Disruptive\]|\[Flaky\]|\[Feature:.+\]}" \
    --parallel=40
else
  kubetest2 kops "${KUBETEST2_ARGS[@]}" \
    --up \
    --metadata=variant="${EXPERIMENT_VARIANT:-base}" \
    --kubernetes-version="${K8S_VERSION}" \
    --create-args="${create_args[*]}" \
    --test=clusterloader2 \
    -- \
    --provider="${CLOUD_PROVIDER}" \
    --repo-root="${GOPATH}"/src/k8s.io/perf-tests \
    --kube-config="${HOME}/.kube/config" \
    "${CLUSTERLOADER2_ARGS[@]}"
fi
