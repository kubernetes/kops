#!/usr/bin/env bash

# Copyright 2026 The Kubernetes Authors.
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

set -o errexit
set -o nounset
set -o pipefail

# Get the cluster name from the KUBECONFIG context
CLUSTER_NAME=$(kubectl config view --minify -o jsonpath='{.clusters[0].name}')

# Get the zone from a node
ZONE=$(kubectl get nodes -o jsonpath='{.items[0].metadata.labels.topology\.kubernetes\.io/zone}')
REGION=${ZONE%?}

# Get VPC ID by looking at the cluster's subnet
VPC=$(kubectl get nodes -o jsonpath='{.items[0].spec.providerID}' | cut -d'/' -f5 | xargs -I{} aws --region "${REGION}" ec2 describe-instances --instance-ids {} --query 'Reservations[0].Instances[0].VpcId' --output text)

REPORT_DIR="${ARTIFACTS:-$(pwd)/_artifacts}/aws-lb-controller"
mkdir -p "${REPORT_DIR}"

# Clone the aws-load-balancer-controller repo at the version deployed in the cluster
LBC_VERSION=$(kubectl get deployment -n kube-system aws-load-balancer-controller -o jsonpath='{.spec.template.spec.containers[?(@.name=="aws-load-balancer-controller")].image}' | cut -d':' -f2-)
if [ -z "${LBC_VERSION}" ]; then
    echo "could not read the aws-load-balancer-controller version from the cluster" >&2
    exit 1
fi
TEMPDIR=$(mktemp -dt kops.XXXXXXXXX)
cd "${TEMPDIR}"

KUBECONFIG=$(mktemp -t kops.XXXXXXXXX)
export KUBECONFIG
"${KOPS}" export kubecfg --name "${CLUSTER_NAME}" --admin --kubeconfig "${KUBECONFIG}"

echo "Cloning aws-load-balancer-controller at ${LBC_VERSION}"
git clone -b "${LBC_VERSION}" https://github.com/kubernetes-sigs/aws-load-balancer-controller .

# Install the ginkgo CLI at the version the cloned repo builds its tests against,
# rather than whatever is newest, so the CLI and the library cannot skew.
go install github.com/onsi/ginkgo/v2/ginkgo

ginkgo -v -p -r test/e2e/ingress -- \
    -cluster-name="${CLUSTER_NAME}" \
    -aws-region="${REGION}" \
    -aws-vpc-id="$VPC" \
    -ginkgo.junit-report="${REPORT_DIR}/junit-ingress.xml"

ginkgo -v -p -r test/e2e/service -- \
    -cluster-name="${CLUSTER_NAME}" \
    -aws-region="${REGION}" \
    -aws-vpc-id="$VPC" \
    -ginkgo.junit-report="${REPORT_DIR}/junit-service.xml"
