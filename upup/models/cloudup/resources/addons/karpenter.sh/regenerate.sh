#!/usr/bin/env bash

# Copyright The Kubernetes Authors.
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

# Regenerate the manifest templates from the upstream karpenter Helm chart, one
# per variant: irsa/ for clusters that use IAM Roles for Service Accounts and
# no-irsa/ for clusters that do not. Chart version and kops patches live in
# the kustomization.yaml of each variant; kops value overrides are in its
# helm-values.yaml. The kops-managed EC2NodeClass/NodePool template
# (instancegroups.yaml.template) is appended so both ship as one addon.
set -euo pipefail
cd "$(dirname "$0")"

kustomize build --enable-helm irsa    > k8s-1.19.yaml.template
kustomize build --enable-helm no-irsa > k8s-1.19-no-irsa.yaml.template
for template in k8s-1.19.yaml.template k8s-1.19-no-irsa.yaml.template; do
  cat instancegroups.yaml.template >> "${template}"
  echo "Wrote ${template}"
done
