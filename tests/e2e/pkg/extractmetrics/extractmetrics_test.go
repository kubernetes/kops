/*
Copyright 2026 The Kubernetes Authors.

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

package extractmetrics

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// writeTestFile creates a file under root at rel, creating parent directories as needed.
func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

// assertApprox fails the test if got differs from want by more than tol.
func assertApprox(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s: got %.3f, want %.3f (tol %.3f)", name, got, want, tol)
	}
}

func TestAnalyzeGCEAndAWSSamples(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, dir, "cloud-instance-groups.yaml", `
- instanceGroup: control-plane-us-west2-b
  instances:
  - creationTimestamp: "2026-12-11T14:38:19.400-08:00"
    id: https://www.googleapis.com/compute/v1/projects/p/zones/us-west2-b/instances/cp-1
    machineType: e2-standard-2
    node: cp-1
    roles:
    - control-plane
- instanceGroup: nodes-us-west2-b
  instances:
  - creationTimestamp: "2026-12-11T22:38:20Z"
    id: i-0066ad626eb66efd3
    machineType: t3.medium
    node: i-0066ad626eb66efd3
    roles:
    - node
`)

	writeTestFile(t, dir, "toolbox-dump.yaml", `
instances:
- name: cp-1
  roles: [control-plane]
- name: i-0066ad626eb66efd3
  roles: [node]
resources:
- kind: compute#instance
  name: cp-1
  creationTimestamp: "2026-12-11T14:38:19.400-08:00"
  lastStartTimestamp: "2026-12-11T14:38:30.000-08:00"
- id: some-aws-policy
  type: iam-policy
  raw: "arn:aws:iam::123456789012:policy/example"
`)

	writeTestFile(t, dir, "cluster-info/nodes.yaml", `
apiVersion: v1
kind: NodeList
items:
- metadata:
    name: cp-1
    creationTimestamp: "2026-12-11T22:40:41Z"
    labels:
      kops.k8s.io/instancegroup: control-plane-us-west2-b
      node-role.kubernetes.io/control-plane: ""
      node.kubernetes.io/instance-type: e2-standard-2
  status:
    conditions:
    - type: NetworkUnavailable
      status: "False"
      lastTransitionTime: "2026-12-11T22:41:08Z"
    - type: Ready
      status: "True"
      lastTransitionTime: "2026-12-11T22:41:08Z"
- metadata:
    name: i-0066ad626eb66efd3
    creationTimestamp: "2026-12-11T22:41:30Z"
    labels:
      kops.k8s.io/instancegroup: nodes-us-west2-b
      node-role.kubernetes.io/node: ""
      node.kubernetes.io/instance-type: t3.medium
  status:
    conditions:
    - type: NetworkUnavailable
      status: "False"
      lastTransitionTime: "2026-12-11T22:41:45Z"
    - type: Ready
      status: "True"
      lastTransitionTime: "2026-12-11T22:55:00Z"
`)

	// Simulate the worker node having flapped Ready at 22:55:00Z while its initial NodeReady was 22:41:31Z.
	writeTestFile(t, dir, "cluster-info/default/events.yaml", `
apiVersion: v1
kind: EventList
items:
- involvedObject:
    kind: Node
    name: i-0066ad626eb66efd3
  reason: NodeReady
  firstTimestamp: "2026-12-11T22:41:31Z"
`)

	// Control plane logs (GCE style: journal.log has startup-script and systemd transitions).
	writeTestFile(t, dir, "cp-1/journal.log", strings.Join([]string{
		"Dec 11 22:38:41.900000 localhost kernel: Linux version 7.0.0-gcp",
		"Dec 11 22:38:55.200000 cp-1 systemd[1]: Reached target network-online.target - Network is Online.",
		"Dec 11 22:39:05.400000 cp-1 google_metadata_script_runner[1251]: startup-script: == nodeup node config starting ==",
		"Dec 11 22:39:07.800000 cp-1 systemd[1]: Starting kops-configuration.service - Run kOps bootstrap (nodeup)...",
		"Dec 11 22:39:25.000000 cp-1 systemd[1]: Started containerd.service - containerd container runtime.",
		"Dec 11 22:39:53.700000 cp-1 systemd[1]: Started kubelet.service - Kubernetes Kubelet Server.",
		"Dec 11 22:39:54.200000 cp-1 systemd[1]: Finished kops-configuration.service - Run kOps bootstrap (nodeup).",
	}, "\n")+"\n")

	writeTestFile(t, dir, "cp-1/kops-configuration.log", strings.Join([]string{
		"nodeup version 1.37.0",
		`I1211 22:39:07.900000    1355 gsfs.go:286] Reading file "gs://bucket/nodeupconfig.yaml"`,
		`I1211 22:39:08.000000    1355 http.go:94] Downloading "https://dl.k8s.io/release/v1.37.4/bin/linux/amd64/kubelet"`,
		`I1211 22:39:53.600000    1355 service.go:401] Restarting service "kubelet.service" (running "systemctl restart kubelet.service --no-block")`,
		"success",
	}, "\n")+"\n")

	// Worker node logs (AWS style: cloud-init-output.log has modules:final, kops-configuration waits for kops-controller).
	writeTestFile(t, dir, "i-0066ad626eb66efd3/journal.log", strings.Join([]string{
		"Dec 11 22:38:27.000000 ubuntu kernel: Linux version 7.0.0-aws",
		"Dec 11 22:38:35.000000 i-0066ad626eb66efd3 systemd[1]: Reached target network-online.target - Network is Online.",
		"Dec 11 22:38:42.000000 i-0066ad626eb66efd3 systemd[1]: Starting kops-configuration.service - Run kOps bootstrap (nodeup)...",
		"Dec 11 22:41:29.900000 i-0066ad626eb66efd3 systemd[1]: Started kubelet.service - Kubernetes Kubelet Server.",
		"Dec 11 22:41:30.600000 i-0066ad626eb66efd3 systemd[1]: Finished kops-configuration.service - Run kOps bootstrap (nodeup).",
	}, "\n")+"\n")

	writeTestFile(t, dir, "i-0066ad626eb66efd3/cloud-init-output.log", strings.Join([]string{
		"Cloud-init v. 26.2 running 'modules:final' at Fri, 11 Dec 2026 22:38:40 +0000. Up 13.00 seconds.",
		"== nodeup node config starting ==",
	}, "\n")+"\n")

	writeTestFile(t, dir, "i-0066ad626eb66efd3/kops-configuration.log", strings.Join([]string{
		`I1211 22:38:42.100000    1353 context.go:334] retrying after error request to kops-controller failed: connection refused`,
		`I1211 22:41:02.000000    1353 http.go:94] Downloading "https://dl.k8s.io/release/v1.37.4/bin/linux/amd64/kubelet"`,
		`I1211 22:41:29.900000    1353 service.go:401] Restarting service "kubelet.service" (running "systemctl restart kubelet.service --no-block")`,
		"success",
	}, "\n")+"\n")

	report, err := AnalyzeAndWrite(dir)
	if err != nil {
		t.Fatalf("AnalyzeAndWrite failed: %v", err)
	}
	if len(report.Nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(report.Nodes))
	}

	cp := report.Nodes[0]
	if cp.Name != "cp-1" || cp.Role != "control-plane" || !cp.Ready {
		t.Fatalf("unexpected control plane node: %+v", cp)
	}
	assertApprox(t, "cp total", cp.Durations[MetricInstanceToReady], 168.6, 0.05)
	assertApprox(t, "cp vm->kern", cp.Durations[MetricInstanceToKernelBoot], 22.5, 0.05)
	assertApprox(t, "cp kern->script", cp.Durations[MetricKernelToStartupScript], 23.5, 0.05)
	assertApprox(t, "cp script->nodeup", cp.Durations[MetricStartupScriptToNodeup], 2.4, 0.05)
	assertApprox(t, "cp cfg_wait", cp.Durations[MetricNodeupConfigWait], 0.2, 0.05)
	assertApprox(t, "cp nodeup_apply", cp.Durations[MetricNodeupApply], 45.6, 0.05)
	assertApprox(t, "cp kubelet->reg", cp.Durations[MetricKubeletToRegistered], 47.4, 0.05)
	assertApprox(t, "cp reg->ready", cp.Durations[MetricRegisteredToReady], 27.0, 0.05)

	worker := report.Nodes[1]
	if worker.Name != "i-0066ad626eb66efd3" || worker.Role != "node" || !worker.Ready {
		t.Fatalf("unexpected worker node: %+v", worker)
	}
	// Earliest NodeReady event (22:41:31Z) must win over later flapped Ready condition (22:55:00Z).
	assertApprox(t, "worker total", worker.Durations[MetricInstanceToReady], 191.0, 0.05)
	assertApprox(t, "worker vm->kern", worker.Durations[MetricInstanceToKernelBoot], 7.0, 0.05)
	assertApprox(t, "worker cfg_wait", worker.Durations[MetricNodeupConfigWait], 140.0, 0.05)
	assertApprox(t, "worker nodeup_apply", worker.Durations[MetricNodeupApply], 27.9, 0.05)
	assertApprox(t, "worker net_ready", worker.Durations[MetricInstanceToNetworkReady], 205.0, 0.05)

	// Verify Summary aggregates.
	allTotal, ok := report.Summary["all"][MetricInstanceToReady]
	if !ok {
		t.Fatalf("missing all summary for %s", MetricInstanceToReady)
	}
	if allTotal.Count != 2 {
		t.Errorf("all count = %d, want 2", allTotal.Count)
	}
	assertApprox(t, "all min", allTotal.MinSeconds, 168.6, 0.05)
	assertApprox(t, "all p50", allTotal.P50Seconds, 179.8, 0.05)
	assertApprox(t, "all max", allTotal.MaxSeconds, 191.0, 0.05)

	// Verify both output files exist and round-trip cleanly.
	rawJSON, err := os.ReadFile(filepath.Join(dir, JSONFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", JSONFileName, err)
	}
	var decoded Report
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshaling %s: %v", JSONFileName, err)
	}
	if len(decoded.Nodes) != 2 {
		t.Errorf("decoded %d nodes, want 2", len(decoded.Nodes))
	}

	rawTxt, err := os.ReadFile(filepath.Join(dir, TextFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", TextFileName, err)
	}
	if !strings.Contains(string(rawTxt), "cp-1") || !strings.Contains(string(rawTxt), "i-0066ad626eb66efd3") {
		t.Errorf("text report missing expected node names:\n%s", string(rawTxt))
	}
}

func TestYearRolloverAndISOJournal(t *testing.T) {
	ref := time.Date(2026, time.December, 31, 23, 59, 50, 0, time.UTC)

	ts, rest, ok := parseJournalLine("Jan  1 00:00:15.123456 host kernel: boot", ref)
	if !ok {
		t.Fatalf("failed to parse space-padded short-precise journal line")
	}
	want := time.Date(2027, time.January, 1, 0, 0, 15, 123456000, time.UTC)
	if !ts.Equal(want) {
		t.Errorf("got %v, want %v", ts, want)
	}
	if rest != "host kernel: boot" {
		t.Errorf("unexpected rest %q", rest)
	}

	klogTS, ok := parseKlogTimestamp("I0101 00:01:02.500000 1234 main.go:1] hello", ref)
	if !ok {
		t.Fatalf("failed to parse klog timestamp")
	}
	wantKlog := time.Date(2027, time.January, 1, 0, 1, 2, 500000000, time.UTC)
	if !klogTS.Equal(wantKlog) {
		t.Errorf("got %v, want %v", klogTS, wantKlog)
	}

	isoTS, isoRest, ok := parseJournalLine("2027-01-01T00:00:15.123456+0000 host kernel: boot", ref)
	if !ok {
		t.Fatalf("failed to parse ISO-8601 journal line")
	}
	if !isoTS.Equal(want) || isoRest != "host kernel: boot" {
		t.Errorf("got (%v, %q), want (%v, %q)", isoTS, isoRest, want, "host kernel: boot")
	}
}

func TestOnlyRegisteredReadyNodesReported(t *testing.T) {
	dir := t.TempDir()

	// node-1 registered and became Ready. The bastion never registers, node-old was replaced
	// and only its events remain, and node-stuck registered without becoming Ready.
	writeTestFile(t, dir, "cloud-instance-groups.yaml", `
- instanceGroup: nodes-us-west2-b
  instances:
  - creationTimestamp: "2026-12-11T22:00:00Z"
    id: node-1
    node: node-1
    roles:
    - node
  - creationTimestamp: "2026-12-11T22:00:00Z"
    id: node-stuck
    node: node-stuck
    roles:
    - node
- instanceGroup: bastions
  instances:
  - creationTimestamp: "2026-12-11T22:00:00Z"
    id: bastion-1
    roles:
    - bastion
`)
	writeTestFile(t, dir, "cluster-info/nodes.yaml", `
apiVersion: v1
kind: NodeList
items:
- metadata:
    name: node-1
    creationTimestamp: "2026-12-11T22:01:00Z"
  status:
    conditions:
    - type: Ready
      status: "True"
      lastTransitionTime: "2026-12-11T22:01:30Z"
- metadata:
    name: node-stuck
    creationTimestamp: "2026-12-11T22:01:00Z"
  status:
    conditions:
    - type: Ready
      status: "False"
      lastTransitionTime: "2026-12-11T22:01:00Z"
`)
	writeTestFile(t, dir, "cluster-info/default/events.yaml", `
apiVersion: v1
kind: EventList
items:
- involvedObject:
    kind: Node
    name: node-old
  reason: NodeReady
  firstTimestamp: "2026-12-11T21:00:00Z"
`)
	writeTestFile(t, dir, "bastion-1/journal.log", "Dec 11 22:00:10.000000 bastion-1 kernel: Linux version 7.0.0\n")

	report, err := Analyze(dir)
	if err != nil {
		t.Fatalf("Analyze failed: %v", err)
	}
	if len(report.Nodes) != 1 || report.Nodes[0].Name != "node-1" {
		t.Fatalf("got nodes %+v, want only node-1", report.Nodes)
	}
	// Only the bastion has a kernel boot time, so its role and that metric must be absent.
	if _, ok := report.Summary["bastion"]; ok {
		t.Errorf("summary has a bastion role: %+v", report.Summary["bastion"])
	}
	if s, ok := report.Summary["all"][MetricInstanceToKernelBoot]; ok {
		t.Errorf("summary has %s from an unreported node: %+v", MetricInstanceToKernelBoot, s)
	}
}

func TestAnalyzeMissingArtifactsDir(t *testing.T) {
	if _, err := Analyze(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatalf("Analyze succeeded on a missing artifacts directory")
	}
}

func TestDuplicateEventsRetainedAndFirstUsedForMetrics(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, dir, "cloud-instance-groups.yaml", `
- instanceGroup: nodes-us-west2-b
  instances:
  - creationTimestamp: "2026-12-11T22:00:00Z"
    id: node-1
    node: node-1
    roles:
    - node
`)
	writeTestFile(t, dir, "cluster-info/nodes.yaml", `
apiVersion: v1
kind: NodeList
items:
- metadata:
    name: node-1
    creationTimestamp: "2026-12-11T22:01:00Z"
  status:
    conditions:
    - type: Ready
      status: "True"
      lastTransitionTime: "2026-12-11T22:01:30Z"
`)

	writeTestFile(t, dir, "node-1/journal.log", strings.Join([]string{
		"Dec 11 22:00:10.000000 node-1 kernel: Linux version 7.0.0",
		"Dec 11 22:00:20.000000 node-1 google_metadata_script_runner[100]: startup-script: == nodeup node config starting ==",
		"Dec 11 22:00:25.000000 node-1 systemd[1]: Starting kops-configuration.service - Run kOps bootstrap (nodeup)...",
		"Dec 11 22:00:40.000000 node-1 google_metadata_script_runner[200]: startup-script: == nodeup node config starting ==",
		"Dec 11 22:00:50.000000 node-1 systemd[1]: Starting kops-configuration.service - Run kOps bootstrap (nodeup)...",
	}, "\n")+"\n")

	report, err := Analyze(dir)
	if err != nil {
		t.Fatalf("Analyze failed: %v", err)
	}
	if len(report.Nodes) != 1 {
		t.Fatalf("got %d nodes, want 1", len(report.Nodes))
	}

	n := report.Nodes[0]
	var startupEvents []Event
	var nodeupStarts []Event
	for _, ev := range n.Events {
		switch ev.Name {
		case EventStartupScriptStart:
			startupEvents = append(startupEvents, ev)
		case EventNodeupStart:
			nodeupStarts = append(nodeupStarts, ev)
		}
	}
	if len(startupEvents) != 2 {
		t.Fatalf("got %d %s events, want 2: %+v", len(startupEvents), EventStartupScriptStart, startupEvents)
	}
	wantFirst := time.Date(2026, time.December, 11, 22, 0, 20, 0, time.UTC)
	wantSecond := time.Date(2026, time.December, 11, 22, 0, 40, 0, time.UTC)
	if !startupEvents[0].Timestamp.Equal(wantFirst) || !startupEvents[1].Timestamp.Equal(wantSecond) {
		t.Errorf("unexpected %s timestamps: got [%v, %v], want [%v, %v]",
			EventStartupScriptStart, startupEvents[0].Timestamp, startupEvents[1].Timestamp, wantFirst, wantSecond)
	}
	if len(nodeupStarts) != 2 {
		t.Fatalf("got %d %s events, want 2: %+v", len(nodeupStarts), EventNodeupStart, nodeupStarts)
	}

	// Metrics must use the first occurrence of each milestone.
	assertApprox(t, "kern->script", n.Durations[MetricKernelToStartupScript], 10.0, 0.05)
	assertApprox(t, "script->nodeup", n.Durations[MetricStartupScriptToNodeup], 5.0, 0.05)
}

func TestLogsFoundByNodeAddress(t *testing.T) {
	dir := t.TempDir()

	// The cloud resource dump lists the instance under its ID and the node is named after its
	// private DNS name, so the logs are dumped under the instance's IP.
	writeTestFile(t, dir, "cloud-instance-groups.yaml", `
- instanceGroup: nodes-us-west-2a
  instances:
  - creationTimestamp: "2026-12-11T22:00:00Z"
    id: i-0066ad626eb66efd3
    node: ip-10-0-1-5.us-west-2.compute.internal
    roles:
    - node
`)
	writeTestFile(t, dir, "cluster-info/nodes.yaml", `
apiVersion: v1
kind: NodeList
items:
- metadata:
    name: ip-10-0-1-5.us-west-2.compute.internal
    creationTimestamp: "2026-12-11T22:01:00Z"
  status:
    addresses:
    - type: Hostname
      address: ip-10-0-1-5.us-west-2.compute.internal
    - type: InternalIP
      address: 10.0.1.5
    - type: ExternalIP
      address: 203.0.113.7
    conditions:
    - type: Ready
      status: "True"
      lastTransitionTime: "2026-12-11T22:01:30Z"
`)
	writeTestFile(t, dir, "203.0.113.7/journal.log", strings.Join([]string{
		"Dec 11 22:00:10.000000 ip-10-0-1-5.us-west-2.compute.internal kernel: Linux version 7.0.0",
		"Dec 11 22:00:50.000000 ip-10-0-1-5.us-west-2.compute.internal systemd[1]: Started kubelet.service - Kubernetes Kubelet Server.",
	}, "\n")+"\n")

	report, err := Analyze(dir)
	if err != nil {
		t.Fatalf("Analyze failed: %v", err)
	}
	index := slices.IndexFunc(report.Nodes, func(n NodeMetrics) bool {
		return n.Name == "ip-10-0-1-5.us-west-2.compute.internal"
	})
	if index < 0 {
		t.Fatalf("node not reported: %+v", report.Nodes)
	}
	n := report.Nodes[index]
	assertApprox(t, "vm->kern", n.Durations[MetricInstanceToKernelBoot], 10.0, 0.05)
	assertApprox(t, "kubelet->reg", n.Durations[MetricKubeletToRegistered], 10.0, 0.05)
}
