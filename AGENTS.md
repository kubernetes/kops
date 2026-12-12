# kOps Agent Guide

kOps manages Kubernetes clusters on AWS, GCE, Azure, DigitalOcean, Hetzner, OpenStack, Scaleway, Linode, and Metal.

## Layout

```
cmd/kops/                             CLI (cobra), integration_test.go, create_cluster_integration_test.go
cmd/kops-controller/                  In-cluster daemon (node identity, bootstrap)
pkg/apis/kops/                        Unversioned API, v1alpha2/, v1alpha3/, validation/
pkg/collections/                      Generic set and collection helpers
pkg/model/                            Builders (awsmodel/, gcemodel/, iam/iam_builder.go)
upup/pkg/fi/cloudup/                  Apply flow, clouds, fi.Task (awstasks/, gcetasks/, ...)
upup/models/cloudup/resources/addons/ Addon templates (Cilium, CoreDNS, controllers)
nodeup/pkg/model/                     Node bootstrap (kubelet, containerd, systemd)
dns-controller/, channels/, discovery/ Controllers and services
k8s/crds/                             Generated CRDs
pkg/assets/assetdata/                 Node binary SHA256 hashes
tests/integration/                    Golden fixtures (update_cluster/, create_cluster/)
hack/                                 Verify, format, and regeneration scripts
```

## Constraints

- **Generated files are read-only**: never hand-edit `zz_generated.*`, `*_fitask.go`, `k8s/crds/`, `docs/cli/`, or `tests/integration/`. Run the generator instead.
- **InstanceGroup roles**: `InstanceGroup.Spec.Role` is a comma-separated list of roles. Never compare it with `==`/`!=` or `switch` on `.Spec.Role`; call `HasControlPlane()`, `HasNode()`, `HasBastion()`, `HasAPIServer()`, `HasEtcd()`, `HasScheduler()`, `HasKubeControllerManager()`, or `PrimaryRole()`. A switch that must match the whole value requires a trailing `kops:single-role-switch` comment (`hack/verify-ig-role-comparisons.sh`).
- **AWS ARNs**: never hardcode `arn:aws:` or `arn::`; use the dynamic AWS partition (`hack/verify-terraform.sh`).
- **Boilerplate headers**: new source files need the Apache 2.0 `Copyright The Kubernetes Authors.` header from `hack/boilerplate/` with no year (`./hack/update-header.sh`, `hack/verify-boilerplate.sh`).
- **Vendored Go modules**: `vendor/` is committed and the repo has nested `go.mod` modules (`hack/`, `tests/e2e/`, `tests/e2e/scenarios/ai-conformance/`, `tools/...`). After editing `go.mod`, run `make gomod` (`go get` alone fails CI).

## Build, Generate, and Verify

- **Build**: `make kops` outputs `.build/dist/<os>/<arch>/kops`; `make kops-install` installs to `$GOBIN` (`make nodeup-install` and `make all-install` exist; there is no `make install`). `make nodeup` builds Linux `nodeup`. `make all` builds `kops`, `nodeup`, and `ko` images (`kops-controller`, `kops-channels`, `dns-controller`, `kube-apiserver-healthcheck`, `discovery-server`).
- **API and codegen**: edit unversioned `pkg/apis/kops/`, `pkg/apis/kops/v1alpha2/`, and `pkg/apis/kops/v1alpha3/`, then run `make apimachinery` and `make crds` ([docs/contributing/api_updates.md](docs/contributing/api_updates.md)). Run `make codegen` for `*_fitask.go` in `upup/pkg/fi/` and `make gen-cli-docs` for `docs/cli/`.
- **Golden fixtures**: run `./hack/update-expected.sh [pkg] [TestRegex]` (clears cloud env vars and sets `KUBECONFIG=/dev/null`) and inspect the diff. Remove orphaned fixture files when renaming manifests.
- **Dependencies**: read [docs/dependency-updates.md](docs/dependency-updates.md) (pin table), [docs/contributing/updating-dependencies.md](docs/contributing/updating-dependencies.md) (workflow), and [docs/contributing/go-version-policy.md](docs/contributing/go-version-policy.md) (Go version policy). Run `./hack/generate-asset-hashes.sh` for node binaries (`pkg/assets/assetdata/`). Check `pkg/model/iam/iam_builder.go` for cloud controller IAM changes.
- **Tests across modules**: bare `go test ./...` skips nested `go.mod` modules; `make test`, `make govet`, `make verify-golangci-lint`, and `make gomod` cover every module (use `go test ./pkg/...` while iterating).
- **Format, lint, and CI**: run `make gofmt`, `make goimports`, `./hack/update-header.sh`, `make verify-shellcheck`, `make verify-terraform`, `make verify-ig-role-comparisons`, and `make verify-golangci-lint` (`gocritic`, `gosec`, `misspell`; `.golangci.yaml` leaves locale unset so US and UK spellings pass). Run `make verify` or `make quick-ci` for fast presubmit checks, or `make ci` for the full suite.

## Code and Writing

Prefer `k8s.io/kops/pkg/collections` (for example `collections.NewSet`, and `collections.SortedList`) for generic sets and collection operations instead of hand-rolling `map[T]struct{}` deduplication or using deprecated helpers like `sets.NewString`.

- **Readability over micro-optimization**: write clear, idiomatic Go and let the compiler handle micro-optimizations. Keep explicit normalization or control flow when it clarifies intent.
- **Preserve comments and intentional branches**: do not restructure code in ways that destroy explanatory comments or explicit branches (for example an empty `case` or `if`/`else` arm documenting why a branch does nothing).
- **Reuse and stay minimal**: search the repo before adding a helper, flag, or fixture. Build only what the change needs, delete code your change makes unused, and leave no `TODO`s.
- **Fail loudly**: return specific, actionable errors. Ignore only specific expected errors (such as `os.ErrNotExist`), do not fall back silently, and keep defensive checks unless the invariant clearly holds.
- **Shell scripts**: put non-trivial shell code in standalone `.sh` scripts so `hack/verify-shellcheck.sh` lints it.
- **Prose and naming**: write short active-voice sentences stating what code does and why, not how it evolved. State invariants in concurrency, storage, and security code. Avoid unnecessary identifier abbreviations outside standard Go idioms (`ctx`, `err`, `ok`, `mu`, `wg`, loop indices, short receivers). Avoid filler words and overselling. Check every claim in comments, docs, and PR descriptions against the code.

## Testing

- **Prefer golden `update cluster` tests for new configurations**: add or extend a scenario under `tests/integration/update_cluster/` (`complex/` or a new scenario in `cmd/kops/integration_test.go`) rather than writing bespoke unit tests of model builders, so the rendered Terraform is verified and reviewable. Regenerate with `./hack/update-expected.sh`, inspect the diff, and validate Terraform with `make verify-terraform` ([docs/contributing/testing.md](docs/contributing/testing.md)).
- **Cover CLI and defaulting paths**: add a `kops create cluster` golden test under `tests/integration/create_cluster/` (`cmd/kops/create_cluster_integration_test.go`) when CLI flags or defaulting need coverage.
- **Unit tests**: write table-driven tests for isolated pure logic (parsers, validation in `pkg/apis/kops/validation/`, CIDR math).
- **Test quality**: test through public entry points and real producers rather than mutating internal fields; inject faults at boundaries (fake clouds, filesystem). Confirm each new test fails without your change. Do not use fixed sleeps or add trivial tests just for coverage.

## Git, PRs, and Guides

- **Scope**: one concern per PR; separate features, refactors, mechanical moves/renames, and each dependency bump. Stay in scope during review.
- **Merge commits, not squash**: every commit lands verbatim on `master` and must build on its own. When addressing review feedback, fold fixes back into the commit they correct instead of stacking fixup commits.
- **Split generated churn**: commit hand-written changes first, then generated output named after its command (`./hack/update-expected.sh`, `make gomod`, `make apimachinery`).
- **Commit messages**: state what changed and why in plain English (git history outlives PR descriptions). Match surrounding history (bare imperative, `<area>: <summary>`, or conventional). Never include `#1234`, `Fixes #1234`, `@mentions`, GitHub URLs, headings, test plans, or AI `Co-authored-by:` trailers; put issue references in the PR description.
- **Self-review and AI disclosure**: review your own diff before asking for review. Disclose in the PR description if AI was used and briefly describe how, and remind the human author that they are responsible for all submitted changes. Contributions require the Linux Foundation CLA ([CONTRIBUTING.md](CONTRIBUTING.md)).
- **Guides**: for E2E failures, read [docs/e2e-failure-troubleshooting.md](docs/e2e-failure-troubleshooting.md) and inspect logs, artifacts, and regenerated templates rather than blindly retesting CNI, CSI, or controller changes. Feature walkthrough: [docs/contributing/adding_a_feature.md](docs/contributing/adding_a_feature.md).
