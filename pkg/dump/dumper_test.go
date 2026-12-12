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

package dump

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/resources"
)

func testNode(name, providerID, internalIP string) v1.Node {
	n := v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1.NodeSpec{ProviderID: providerID},
	}
	if internalIP != "" {
		n.Status.Addresses = []v1.NodeAddress{
			{Type: v1.NodeInternalIP, Address: internalIP},
		}
	}
	return n
}

func TestPlanNodes(t *testing.T) {
	tests := []struct {
		provider string
		id       string
		instance string
	}{
		{provider: "aws", id: "aws:///eu-west-1b/i-123", instance: "i-123"},
		{provider: "gce", id: "gce://project/zone/vm-name", instance: "vm-name"},
		{provider: "azure vmss", id: "azure:///subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss/virtualMachines/2", instance: "VMSS_2"},
		{provider: "azure single", id: "azure:///subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/A", instance: "a"},
		{provider: "openstack", id: "openstack:///2ee80e6b-8456-4373-b5b8-8bd1d9a8f58f", instance: "2ee80e6b-8456-4373-b5b8-8bd1d9a8f58f"},
		{provider: "digitalocean", id: "digitalocean://12345678", instance: "12345678"},
		{provider: "hetzner", id: "hcloud://12345678", instance: "12345678"},
		{provider: "linode", id: "linode://12345678", instance: "12345678"},
		{provider: "scaleway", id: "scaleway://fr-par-1/vm-id", instance: "vm-id"},
		{provider: "metal", id: "", instance: "registered"},
		{provider: "name fallback", id: "unknown:///other", instance: "registered"},
	}

	for _, tc := range tests {
		t.Run(tc.provider, func(t *testing.T) {
			cloud := &resources.Dump{
				Instances: []*resources.Instance{
					nil,
					{
						Name:             tc.instance,
						SSHUser:          "image",
						PrivateAddresses: []string{"", "10.0.0.2"},
					},
				},
			}
			plan := planNodes([]v1.Node{testNode("registered", tc.id, "")}, cloud)
			if len(plan.regular) != 1 || len(plan.missing) != 0 {
				t.Fatalf("planNodes() = %+v, want 1 regular and 0 missing", plan)
			}
			got := plan.regular[0]
			if got.id != tc.instance || got.user != "image" || got.host != "10.0.0.2" || !got.private || got.name != "registered" {
				t.Errorf("matched target = %+v, want id=%q user=image host=10.0.0.2 private=true name=registered", got, tc.instance)
			}
		})
	}
}

func TestPlanNodesIncompleteMetadata(t *testing.T) {
	nodes := []v1.Node{
		testNode("stale", "", "10.0.0.1"),
		testNode("new", "gce://project/zone/vm", ""),
		testNode("by-ip", "", "2001:db8::1"),
		testNode("kubernetes-only", "aws:///zone/i-new", "10.0.0.4"),
	}
	nodes[1].Labels = map[string]string{"node-role.kubernetes.io/api-server": ""}

	cloud := &resources.Dump{
		Instances: []*resources.Instance{
			{Name: "vm", PrivateAddresses: []string{"10.0.0.1"}},
			{Name: "id-ip", PrivateAddresses: []string{"2001:db8:0::1"}, PublicAddresses: []string{"203.0.113.1"}},
			{Name: "unregistered"},
			{Name: "jump", Roles: []string{"Bastion"}},
		},
	}

	plan := planNodes(nodes, cloud)
	if len(plan.special) != 1 || plan.special[0].id != "vm" {
		t.Fatalf("special = %+v, want single api-server matched to vm", plan.special)
	}
	if len(plan.missing) != 1 || plan.missing[0].id != "unregistered" {
		t.Fatalf("missing = %+v, want single unregistered instance", plan.missing)
	}
	if len(plan.regular) != 3 {
		t.Fatalf("len(regular) = %d, want 3", len(plan.regular))
	}
	if plan.regular[0].id == "vm" {
		t.Errorf("stale node stole replacement instance vm: %+v", plan.regular[0])
	}
	if plan.regular[1].id != "id-ip" || plan.regular[1].host != "203.0.113.1" || plan.regular[1].private {
		t.Errorf("IP fallback target = %+v, want id-ip with public address", plan.regular[1])
	}
	if plan.regular[2].id != "i-new" {
		t.Errorf("ProviderID fallback target = %+v, want i-new", plan.regular[2])
	}

	k8sOnlyPlan := planNodes(nodes, nil)
	if len(k8sOnlyPlan.special) != 1 || len(k8sOnlyPlan.regular) != 3 {
		t.Fatalf("planNodes(nil cloud) = %+v, want 1 special and 3 regular", k8sOnlyPlan)
	}

	groups := []CloudInstanceGroupDump{
		{
			Instances: []CloudInstanceDump{
				{ID: "unregistered", PrivateIP: "10.1.1.1"},
				{ID: "group-only", ExternalIP: "203.0.113.3"},
			},
		},
	}
	enriched := withGroupInstances(cloud, groups)
	missing := planNodes(nodes, enriched).missing
	if len(missing) != 2 || missing[0].host != "10.1.1.1" || missing[1].host != "203.0.113.3" {
		t.Fatalf("withGroupInstances() missing = %+v, want addresses for both instances", missing)
	}
	if len(cloud.Instances[2].PrivateAddresses) != 0 {
		t.Fatal("withGroupInstances() mutated input cloud dump")
	}
}

func TestBastionSelection(t *testing.T) {
	cloud := &resources.Dump{
		Instances: []*resources.Instance{
			nil,
			{Name: "i-cp-private", Roles: []string{"ControlPlane"}, SSHUser: "wrong"},
			{Name: "i-cp-public", Roles: []string{"ControlPlane"}, PublicAddresses: []string{"203.0.113.1"}, SSHUser: "admin"},
			{Name: "no-address-bastion"},
		},
	}

	check := func(wantAddr, wantUser string) {
		t.Helper()
		addr, user := findBastion(cloud)
		if addr != wantAddr || user != wantUser {
			t.Errorf("findBastion() = (%q, %q), want (%q, %q)", addr, user, wantAddr, wantUser)
		}
	}

	// Falls back to the first publicly reachable control-plane node.
	check("203.0.113.1", "admin")

	// A bastion instance with a public IP wins over control plane; a second
	// bastion instance can still supply the username if the first omits it.
	cloud.Instances = append(cloud.Instances,
		&resources.Instance{Name: "i-bastion-1", Roles: []string{"bastion"}, PublicAddresses: []string{"203.0.113.2"}},
		&resources.Instance{Name: "i-bastion-2", Roles: []string{"bastion"}, SSHUser: "jump"},
	)
	check("203.0.113.2", "jump")

	// A bastion load balancer takes highest precedence while retaining user.
	cloud.LoadBalancers = []*resources.LoadBalancer{
		nil,
		{Name: "Bastion-lb", DNSName: "lb.example"},
	}
	check("lb.example", "jump")

	// Name-based bastion discovery works when role labels are absent.
	cloud.LoadBalancers = nil
	cloud.Instances = cloud.Instances[:4]
	cloud.Instances[3].PublicAddresses = []string{"203.0.113.3"}
	check("203.0.113.3", "")
}

func TestDumpAllNodesPriorityUsersAndPartialResults(t *testing.T) {
	for _, override := range []string{"", "ubuntu", "custom"} {
		t.Run("override="+override, func(t *testing.T) {
			dir := t.TempDir()
			a, err := NewArtifacts(dir)
			if err != nil {
				t.Fatal(err)
			}

			collector := nodeCollector{
				artifacts: a,
				bastion:   true,
				options: NodeOptions{
					MaxNodes: 2,
					Timeout:  time.Second,
					SSHUser:  override,
				},
			}

			var attempts, grants []string
			collector.options.GrantSSHAccess = func(_ context.Context, id, user string) error {
				grants = append(grants, id+":"+user)
				return errors.New("EIC unavailable")
			}
			collector.collect = func(_ context.Context, host, user string, via bool, a *Artifacts, nodeDir string) (bool, error) {
				attempts = append(attempts, host+":"+user)
				if via != strings.HasPrefix(host, "10.") {
					t.Errorf("viaBastion(%s) = %t, want %t", host, via, strings.HasPrefix(host, "10."))
				}
				if host == "10.0.0.2" {
					return false, errors.New("connection refused")
				}
				_, err := a.writeLog(nodeDir+"/journal.log", strings.NewReader("journal"))
				if host == "10.0.0.3" {
					return true, errors.New("interrupted")
				}
				return true, err
			}
			collector.options.ConsoleOutput = func(_ context.Context, _ string) ([]byte, error) {
				return []byte("\x1b[31mboot\x1b[m\x00\nAWS_SECRET_ACCESS_KEY=hidden"), nil
			}

			nodes := []v1.Node{
				testNode("worker", "", "10.0.0.4"),
				testNode("cp", "aws:///zone/i-cp", "10.0.0.1"),
			}
			nodes[1].Labels = map[string]string{"node-role.kubernetes.io/master": ""}

			cloud := &resources.Dump{
				Instances: []*resources.Instance{
					{Name: "i-cp", SSHUser: "admin", PublicAddresses: []string{"203.0.113.1"}},
					{Name: "i-bad", PrivateAddresses: []string{"10.0.0.2"}},
					{Name: "i-partial", SSHUser: "core", PrivateAddresses: []string{"10.0.0.3"}},
					{Name: "i-overflow", PrivateAddresses: []string{"10.0.0.5"}},
				},
			}

			collector.run(t.Context(), planNodes(nodes, cloud))
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}

			users := []string{"admin", "ubuntu", "core"}
			if override != "" {
				users = []string{override, override, override}
			}
			wantAttempts := []string{"203.0.113.1:" + users[0], "10.0.0.2:" + users[1], "10.0.0.3:" + users[2]}
			wantGrants := []string{"i-cp:" + users[0], "i-bad:" + users[1], "i-partial:" + users[2]}
			if !slices.Equal(attempts, wantAttempts) {
				t.Fatalf("SSH attempts = %v, want %v", attempts, wantAttempts)
			}
			if !slices.Equal(grants, wantGrants) {
				t.Fatalf("SSH access grants = %v, want %v", grants, wantGrants)
			}

			s := readSummary(t, dir)
			if s.NodeCounts["dumped"] != 1 || s.NodeCounts["partial"] != 1 || s.NodeCounts["console-only"] != 2 {
				t.Fatalf("NodeCounts = %v, want dumped=1 partial=1 console-only=2", s.NodeCounts)
			}
			for _, folder := range []string{"10.0.0.2", "10.0.0.3", "i-overflow"} {
				checkNodeFile(t, dir, folder+"/console-output.log", "boot\nAWS_SECRET_ACCESS_KEY=[REDACTED]")
			}
			if _, err := os.Stat(filepath.Join(dir, "cp", "console-output.log")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected console output for healthy registered node: stat err = %v", err)
			}
		})
	}
}

func TestDumpAllNodesConsoleLimits(t *testing.T) {
	tests := []struct {
		name       string
		limit      int
		sshOK      bool
		fetchError bool
		wantCount  int
	}{
		{name: "unreachable", limit: 500, sshOK: false, wantCount: 5},
		{name: "healthy", limit: 500, sshOK: true, wantCount: 10},
		{name: "failed fetch counts", limit: 500, sshOK: false, fetchError: true, wantCount: 5},
		{name: "past limit", limit: 1, sshOK: true, wantCount: 6},
		{name: "zero", limit: 0, sshOK: true, wantCount: 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, root := nodeArtifacts(t)
			collector := nodeCollector{
				artifacts: a,
				options:   NodeOptions{MaxNodes: tc.limit, Timeout: time.Second},
			}

			var mu sync.Mutex
			var fetched []string
			collector.options.ConsoleOutput = func(ctx context.Context, id string) ([]byte, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > consoleOutputTimeout {
					t.Errorf("console context missing timeout within %v", consoleOutputTimeout)
				}
				mu.Lock()
				fetched = append(fetched, id)
				mu.Unlock()
				if tc.fetchError {
					return nil, errors.New("denied")
				}
				return []byte(id), nil
			}
			collector.collect = func(context.Context, string, string, bool, *Artifacts, string) (bool, error) {
				if !tc.sshOK {
					return false, errors.New("failed to dial")
				}
				return true, nil
			}

			var cloud resources.Dump
			var ids []string
			for i := range 10 {
				id := fmt.Sprintf("vm-%d", i)
				ids = append(ids, id)
				cloud.Instances = append(cloud.Instances, &resources.Instance{
					Name:            id,
					PublicAddresses: []string{fmt.Sprintf("203.0.113.%d", i+1)},
				})
			}

			collector.run(t.Context(), planNodes(nil, &cloud))
			slices.Sort(fetched)
			if !slices.Equal(fetched, ids[:tc.wantCount]) {
				t.Fatalf("fetched consoles = %v, want %v", fetched, ids[:tc.wantCount])
			}
			if tc.fetchError {
				if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
					t.Fatalf("failed console fetches created artifacts: files=%v err=%v", files, err)
				}
			}
		})
	}
}

func TestDumpAllNodesConsoleWithoutSSH(t *testing.T) {
	a, dir := nodeArtifacts(t)
	opts := NodeOptions{
		MaxNodes: 10,
		ConsoleOutput: func(_ context.Context, id string) ([]byte, error) {
			if id == "empty" {
				return nil, nil
			}
			return []byte("boot"), nil
		},
	}
	cloud := &resources.Dump{
		Instances: []*resources.Instance{
			{Name: "no-address"},
			{Name: "empty"},
			{Name: "../unsafe"},
		},
	}
	a.DumpAllNodes(t.Context(), []v1.Node{testNode("registered", "aws:///zone/id", "10.0.0.1")}, cloud, opts)

	checkNodeFile(t, dir, "no-address/console-output.log", "boot")
	checkNodeFile(t, dir, "registered/console-output.log", "boot")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatalf("artifacts dir entries = %v (err=%v), want 2 node directories", files, err)
	}
}

// TestDumpAllNodesRecordsNodesOnConsoleCancel verifies that canceling ctx during
// console collection still records every already-attempted node in summary.
func TestDumpAllNodesRecordsNodesOnConsoleCancel(t *testing.T) {
	dir := t.TempDir()
	a, err := NewArtifacts(dir)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	collector := nodeCollector{
		artifacts: a,
		options: NodeOptions{
			MaxNodes: 10,
			Timeout:  time.Second,
			ConsoleOutput: func(ctx context.Context, _ string) ([]byte, error) {
				cancel()
				return nil, ctx.Err()
			},
		},
		collect: func(_ context.Context, host, _ string, _ bool, _ *Artifacts, _ string) (bool, error) {
			return host == "203.0.113.1", nil
		},
	}

	cloud := &resources.Dump{
		Instances: []*resources.Instance{
			{Name: "vm-1", PublicAddresses: []string{"203.0.113.1"}},
			{Name: "vm-2", PublicAddresses: []string{"203.0.113.2"}},
			{Name: "vm-3", PublicAddresses: []string{"203.0.113.3"}},
		},
	}
	collector.run(ctx, planNodes(nil, cloud))
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	s := readSummary(t, dir)
	if len(s.Nodes) != 3 {
		t.Fatalf("len(Nodes) = %d, want 3 recorded nodes: %+v", len(s.Nodes), s.Nodes)
	}
	if s.NodeCounts["dumped"] != 1 || s.NodeCounts["unreachable"] != 2 {
		t.Fatalf("NodeCounts = %v, want dumped=1 unreachable=2", s.NodeCounts)
	}
}

func TestNodeWorkersCancelAndBound(t *testing.T) {
	a, _ := nodeArtifacts(t)
	collector := nodeCollector{
		artifacts: a,
		options:   NodeOptions{MaxNodes: 0, Timeout: time.Second},
	}

	var started atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	collector.collect = func(ctx context.Context, _, _ string, _ bool, _ *Artifacts, _ string) (bool, error) {
		if started.Add(1) == nodeConcurrency {
			cancel()
		}
		<-ctx.Done()
		return false, ctx.Err()
	}

	var plan nodePlan
	for i := range 20 {
		plan.special = append(plan.special, nodeTarget{
			name:       fmt.Sprint(i),
			host:       "10.0.0.1",
			registered: true,
		})
	}
	collector.run(ctx, plan)
	if got := started.Load(); got != nodeConcurrency {
		t.Fatalf("started workers = %d, want %d", got, nodeConcurrency)
	}
}

func BenchmarkNodeMatching(b *testing.B) {
	var nodes []v1.Node
	cloud := &resources.Dump{}
	for i := range 100 {
		name := fmt.Sprintf("worker-%04d", i)
		nodes = append(nodes, testNode(name, "", fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)))
		cloud.Instances = append(cloud.Instances, &resources.Instance{Name: name})
	}

	b.Run("legacy-name-scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var matched []*v1.Node
			for _, vm := range cloud.Instances {
				for _, n := range nodes {
					if n.Name == vm.Name {
						matched = append(matched, &n)
					}
				}
			}
			if len(matched) != len(nodes) {
				b.Fatal("missing matches")
			}
		}
	})

	b.Run("indexed-plan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if got := planNodes(nodes, cloud); len(got.regular) != len(nodes) {
				b.Fatal("missing matches")
			}
		}
	})
}
