/*
Copyright 2017 The Kubernetes Authors.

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
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/resources"
)

// SSHAccessGranter grants short-lived SSH access to a cloud instance before the dumper connects.
// instanceID matches resources.Instance.Name. AWS implements this with EC2 Instance Connect.
type SSHAccessGranter func(ctx context.Context, instanceID string) error

// ConsoleOutputFetcher returns an instance's serial console output. instanceID matches
// resources.Instance.Name.
type ConsoleOutputFetcher func(ctx context.Context, instanceID string) ([]byte, error)

const (
	// nodeDumpConcurrency bounds parallel SSH node dumps.
	nodeDumpConcurrency = 12

	// consoleOutputTimeout is separate from nodeDumpTimeout, which a failed SSH dial can use up.
	consoleOutputTimeout = 30 * time.Second

	// maxConsoleOutputs bounds console fetches when SSH fails cluster-wide.
	maxConsoleOutputs = 5

	// defaultNodeDumpTimeout bounds the time spent connecting to and dumping a single node.
	defaultNodeDumpTimeout = time.Minute
)

// logDumper connects to cluster nodes and dumps a well-known set of diagnostic logs.
type logDumper struct {
	sshClientFactory sshClientFactory

	artifactsDir string

	// nodeDumpTimeout bounds the time spent connecting to and dumping a single node.
	nodeDumpTimeout time.Duration

	services     []string
	files        []string
	podSelectors []string

	// dumpBGP enables the Calico BIRD captures, which are meaningless on other CNIs.
	dumpBGP bool

	// explicitSSHUser indicates the caller explicitly set --ssh-user, which takes
	// precedence over cloud-guessed per-instance Instance.SSHUser values.
	explicitSSHUser bool

	// sshAccessGranter grants short-lived SSH access to a node before connecting.
	sshAccessGranter SSHAccessGranter
	grantMu          sync.Mutex

	// consoleOutputFetcher captures the console of unregistered or SSH-unreachable nodes.
	consoleOutputFetcher ConsoleOutputFetcher

	consoleMu sync.Mutex
	// consoleOutputsDumped counts capped fetch attempts, including failed ones, against maxConsoleOutputs.
	consoleOutputsDumped int
	// consoleOutputLimitLogged makes the cap log once.
	consoleOutputLimitLogged bool

	scriptOnce sync.Once
	scriptBody string
}

// NewLogDumper is the constructor for a logDumper.
func NewLogDumper(bastionAddress string, sshConfig *ssh.ClientConfig, keyRing agent.Agent, artifactsDir string, nodeDumpTimeout time.Duration) *logDumper {
	sshClientFactory := &sshClientFactoryImplementation{
		keyRing:   keyRing,
		sshConfig: sshConfig,
	}
	if bastionAddress != "" {
		klog.Infof("detected a bastion instance, with the address: %s", bastionAddress)
		sshClientFactory.bastion = bastionAddress
	}

	if nodeDumpTimeout <= 0 {
		nodeDumpTimeout = defaultNodeDumpTimeout
	}

	d := &logDumper{
		sshClientFactory: sshClientFactory,
		artifactsDir:     artifactsDir,
		nodeDumpTimeout:  nodeDumpTimeout,
	}

	d.services = []string{
		"node-problem-detector",
		"kubelet",
		"containerd",
		"docker",
		"kops-configuration",
	}
	d.files = []string{
		"kops-controller",
		"kube-apiserver",
		"kube-scheduler",
		"rescheduler",
		"kube-controller-manager",
		"etcd",
		"etcd-events",
		"etcd-cilium",
		"etcd-leases",
		"glbc",
		"cluster-autoscaler",
		"kube-addon-manager",
		"fluentd",
		"kube-proxy",
		"node-problem-detector",
		"cloud-init-output",
		"startupscript",
		"kern",
		"docker",
		"aws-routed-eni/ipamd",
		"aws-routed-eni/plugin",
	}
	d.podSelectors = []string{
		"k8s-app=external-dns",
		"k8s-app=dns-controller",
		"k8s-app=kops-channels",
	}

	return d
}

// SetSSHAccessGranter registers a hook to grant SSH access to a node before connecting.
func (d *logDumper) SetSSHAccessGranter(granter SSHAccessGranter) {
	d.sshAccessGranter = granter
}

// SetConsoleOutputFetcher registers a hook to capture a node's serial console output.
func (d *logDumper) SetConsoleOutputFetcher(fetcher ConsoleOutputFetcher) {
	d.consoleOutputFetcher = fetcher
}

// SetDumpBGP enables capturing Calico BIRD session state from each node.
func (d *logDumper) SetDumpBGP(enabled bool) {
	d.dumpBGP = enabled
}

// SetExplicitSSHUser records whether the caller explicitly configured an SSH user.
// When true, sshConfig.User takes precedence over cloud-guessed per-instance users.
func (d *logDumper) SetExplicitSSHUser(explicit bool) {
	d.explicitSSHUser = explicit
}

// grantSSHAccess best-effort grants SSH access before connecting. Failures are non-fatal: some
// nodes already trust our key (e.g. control plane via its launch template key pair).
func (d *logDumper) grantSSHAccess(ctx context.Context, instanceID string) {
	if d.sshAccessGranter == nil || instanceID == "" {
		return
	}
	d.grantMu.Lock()
	err := d.sshAccessGranter(ctx, instanceID)
	d.grantMu.Unlock()
	if err != nil {
		klog.Infof("could not grant SSH access to instance %s: %v", instanceID, err)
	}
}

// dumpConsoleOutput best-effort writes sanitized <artifactsDir>/<dirName>/console-output.log.
// Returns true if a non-empty console output file was written.
func (d *logDumper) dumpConsoleOutput(ctx context.Context, instanceID string, dirName string, capped bool) bool {
	if d.consoleOutputFetcher == nil || instanceID == "" || ctx.Err() != nil {
		return false
	}
	if capped {
		d.consoleMu.Lock()
		if d.consoleOutputsDumped >= maxConsoleOutputs {
			if !d.consoleOutputLimitLogged {
				klog.Infof("reached the limit of %d console output captures; skipping the rest", maxConsoleOutputs)
				d.consoleOutputLimitLogged = true
			}
			d.consoleMu.Unlock()
			klog.V(2).Infof("skipping console output of instance %s: limit of %d reached", instanceID, maxConsoleOutputs)
			return false
		}
		d.consoleOutputsDumped++
		d.consoleMu.Unlock()
	}

	fetchCtx, cancel := context.WithTimeout(ctx, consoleOutputTimeout)
	defer cancel()

	output, err := d.consoleOutputFetcher(fetchCtx, instanceID)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		klog.Infof("could not get console output of instance %s: %v", instanceID, err)
		return false
	}
	sanitized := SanitizeBytes(output)
	if len(sanitized) == 0 {
		klog.Infof("no console output available for instance %s", instanceID)
		return false
	}

	dir := filepath.Join(d.artifactsDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		klog.Warningf("error creating directory %q: %v", dir, err)
		return false
	}
	p := filepath.Join(dir, "console-output.log")
	if err := os.WriteFile(p, sanitized, 0o600); err != nil {
		klog.Warningf("error writing console output of instance %s: %v", instanceID, err)
		return false
	}
	klog.Infof("wrote console output of instance %s to %s", instanceID, p)
	return true
}

type registeredNodeTarget struct {
	node       *corev1.Node
	instanceID string
	sshUser    string
	cloudInst  *resources.Instance
}

// matchNodesToInstances matches Kubernetes Nodes to cloud resources.Instances across all
// kOps-supported clouds (AWS resource/IP names, GCE, Azure VMSS, DigitalOcean, Hetzner,
// OpenStack, Linode, Scaleway, and bare-metal where cloudDump may be nil/empty).
func matchNodesToInstances(nodes []corev1.Node, cloudInstances []*resources.Instance) (special, regular []registeredNodeTarget, missing []*resources.Instance) {
	byName := make(map[string]*resources.Instance, len(cloudInstances))
	byLowerName := make(map[string]*resources.Instance, len(cloudInstances))
	byIP := make(map[string]*resources.Instance, len(cloudInstances)*2)

	for _, inst := range cloudInstances {
		if inst == nil {
			continue
		}
		if inst.Name != "" {
			byName[inst.Name] = inst
			byLowerName[strings.ToLower(inst.Name)] = inst
		}
		for _, ip := range inst.PublicAddresses {
			if ip != "" {
				byIP[ip] = inst
			}
		}
		for _, ip := range inst.PrivateAddresses {
			if ip != "" {
				byIP[ip] = inst
			}
		}
	}

	matched := make(map[*resources.Instance]struct{}, len(cloudInstances))

	for i := range nodes {
		k8sNode := &nodes[i]
		inst := findMatchingInstance(k8sNode, byName, byLowerName, byIP)
		instanceID := k8sNode.Name
		sshUser := ""
		if inst != nil {
			matched[inst] = struct{}{}
			if inst.Name != "" {
				instanceID = inst.Name
			}
			sshUser = inst.SSHUser
		} else if pid := instanceIDFromProviderID(k8sNode.Spec.ProviderID); pid != "" {
			instanceID = pid
		}

		target := registeredNodeTarget{
			node:       k8sNode,
			instanceID: instanceID,
			sshUser:    sshUser,
			cloudInst:  inst,
		}
		if isControlPlaneNode(k8sNode) {
			special = append(special, target)
		} else {
			regular = append(regular, target)
		}
	}

	for _, inst := range cloudInstances {
		if inst == nil {
			continue
		}
		if _, ok := matched[inst]; !ok {
			missing = append(missing, inst)
		}
	}

	return special, regular, missing
}

func isControlPlaneNode(node *corev1.Node) bool {
	if _, ok := node.Labels["node-role.kubernetes.io/master"]; ok {
		return true
	}
	if _, ok := node.Labels["node-role.kubernetes.io/control-plane"]; ok {
		return true
	}
	if _, ok := node.Labels["node-role.kubernetes.io/api-server"]; ok {
		return true
	}
	return false
}

func findMatchingInstance(node *corev1.Node, byName, byLowerName, byIP map[string]*resources.Instance) *resources.Instance {
	if inst, ok := byName[node.Name]; ok {
		return inst
	}
	if inst, ok := byLowerName[strings.ToLower(node.Name)]; ok {
		return inst
	}
	if pid := instanceIDFromProviderID(node.Spec.ProviderID); pid != "" {
		if inst, ok := byName[pid]; ok {
			return inst
		}
		if inst, ok := byLowerName[strings.ToLower(pid)]; ok {
			return inst
		}
	}
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeExternalIP || addr.Type == corev1.NodeInternalIP {
			if inst, ok := byIP[addr.Address]; ok {
				return inst
			}
		}
	}
	return nil
}

// instanceIDFromProviderID extracts the cloud instance identifier from a Kubernetes Node ProviderID.
// Handles AWS, GCE, Azure VMSS, DigitalOcean, Hetzner, OpenStack, Linode, and Scaleway formats.
func instanceIDFromProviderID(providerID string) string {
	if providerID == "" {
		return ""
	}
	// Azure VMSS: azure:///subscriptions/.../virtualMachineScaleSets/<vmss>/virtualMachines/<idx>
	if strings.HasPrefix(providerID, "azure://") {
		parts := strings.Split(providerID, "/")
		for i := 0; i+3 < len(parts); i++ {
			if strings.EqualFold(parts[i], "virtualMachineScaleSets") && strings.EqualFold(parts[i+2], "virtualMachines") {
				return parts[i+1] + "_" + parts[i+3]
			}
		}
	}
	if idx := strings.LastIndex(providerID, "/"); idx >= 0 && idx+1 < len(providerID) {
		return providerID[idx+1:]
	}
	return ""
}

type nodeTask struct {
	role       string
	registered *registeredNodeTarget
	unreg      *resources.Instance
}

type nodeDumpOutcome struct {
	ok             bool
	needConsole    bool
	consoleCapped  bool
	consoleInstID  string
	consoleDirName string
	summary        NodeDumpSummary
}

// DumpAllNodes connects to cluster nodes and unregistered cloud instances and dumps diagnostic logs.
// Priority order:
//  1. control-plane / api-server nodes (always dumped)
//  2. cloud instances not registered in Kubernetes (up to maxNodesToDump; remaining get console capture)
//  3. remaining registered worker nodes (up to maxNodesToDump)
func (d *logDumper) DumpAllNodes(ctx context.Context, nodes corev1.NodeList, maxNodesToDump int, cloudDump *resources.Dump) error {
	if closer, ok := d.sshClientFactory.(io.Closer); ok {
		defer closer.Close()
	}

	var cloudInstances []*resources.Instance
	if cloudDump != nil {
		cloudInstances = cloudDump.Instances
	}

	special, regular, missingK8sNodes := matchNodesToInstances(nodes.Items, cloudInstances)

	if len(missingK8sNodes) > 0 {
		klog.V(2).Infof("number of nodes from kubernetes (%d) differs from number of instances from cloud resources (%d)", len(nodes.Items), len(cloudInstances))
	}

	var nodeSummaries []NodeDumpSummary
	klog.Infof("starting to dump %d control plane nodes fetched through the Kubernetes APIs", len(special))

	totalNodes := len(special) + len(missingK8sNodes) + len(regular)
	if maxNodesToDump >= totalNodes && totalNodes > 0 {
		tasks := make([]nodeTask, 0, totalNodes)
		for i := range special {
			tasks = append(tasks, nodeTask{role: "control-plane", registered: &special[i]})
		}
		for _, inst := range missingK8sNodes {
			tasks = append(tasks, nodeTask{role: "unregistered", unreg: inst})
		}
		for i := range regular {
			tasks = append(tasks, nodeTask{role: "node", registered: &regular[i]})
		}
		_, _, summaries := d.runTaskWave(ctx, tasks)
		d.writeNodeSummary(summaries)
		return nil
	}

	// Bounded-budget path: control-plane always runs first, then unregistered and regular in waves.
	maxFailedSSH := max(maxNodesToDump, maxConsoleOutputs*2)
	dumpedCount, failedSSH := 0, 0

	if len(special) > 0 {
		tasks := make([]nodeTask, len(special))
		for i := range special {
			tasks[i] = nodeTask{role: "control-plane", registered: &special[i]}
		}
		n, f, s1 := d.runTaskWave(ctx, tasks)
		dumpedCount += n
		failedSSH += f
		nodeSummaries = append(nodeSummaries, s1...)
	}

	for i := 0; i < len(missingK8sNodes); {
		if dumpedCount >= maxNodesToDump || failedSSH >= maxFailedSSH {
			klog.Infof("stopping dumping nodes: %d nodes dumped (%d failed); capturing only the console output of the %d remaining unregistered instances", dumpedCount, failedSSH, len(missingK8sNodes)-i)
			for _, node := range missingK8sNodes[i:] {
				captured := d.dumpConsoleOutput(ctx, node.Name, node.Name, true)
				nodeSummaries = append(nodeSummaries, NodeDumpSummary{
					Name:            node.Name,
					InstanceID:      node.Name,
					Role:            "unregistered",
					Status:          "console-only",
					ArtifactDir:     node.Name,
					ConsoleCaptured: captured,
				})
			}
			d.writeNodeSummary(nodeSummaries)
			return nil
		}
		if ctx.Err() != nil {
			klog.Infof("stopping dumping nodes: %v", ctx.Err())
			d.writeNodeSummary(nodeSummaries)
			return nil
		}
		remaining := maxNodesToDump - dumpedCount
		waveSize := min(nodeDumpConcurrency, remaining, len(missingK8sNodes)-i)
		tasks := make([]nodeTask, waveSize)
		for j := range waveSize {
			tasks[j] = nodeTask{role: "unregistered", unreg: missingK8sNodes[i+j]}
		}
		n, f, s2 := d.runTaskWave(ctx, tasks)
		dumpedCount += n
		failedSSH += f
		nodeSummaries = append(nodeSummaries, s2...)
		i += waveSize
	}

	for i := 0; i < len(regular); {
		if dumpedCount >= maxNodesToDump || failedSSH >= maxFailedSSH {
			klog.Infof("stopping dumping nodes: %d nodes dumped (%d failed)", dumpedCount, failedSSH)
			d.writeNodeSummary(nodeSummaries)
			return nil
		}
		if ctx.Err() != nil {
			klog.Infof("stopping dumping nodes: %v", ctx.Err())
			d.writeNodeSummary(nodeSummaries)
			return nil
		}
		remaining := maxNodesToDump - dumpedCount
		waveSize := min(nodeDumpConcurrency, remaining, len(regular)-i)
		tasks := make([]nodeTask, waveSize)
		for j := range waveSize {
			tasks[j] = nodeTask{role: "node", registered: &regular[i+j]}
		}
		n, f, s3 := d.runTaskWave(ctx, tasks)
		dumpedCount += n
		failedSSH += f
		nodeSummaries = append(nodeSummaries, s3...)
		i += waveSize
	}

	d.writeNodeSummary(nodeSummaries)
	return nil
}

func (d *logDumper) runTaskWave(ctx context.Context, tasks []nodeTask) (int, int, []NodeDumpSummary) {
	if len(tasks) == 0 {
		return 0, 0, nil
	}
	outcomes := make([]nodeDumpOutcome, len(tasks))
	jobs := make(chan int, len(tasks))
	for idx := range tasks {
		jobs <- idx
	}
	close(jobs)

	workers := min(nodeDumpConcurrency, len(tasks))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				outcomes[idx] = d.executeNodeTask(ctx, tasks[idx])
			}
		}()
	}
	wg.Wait()

	dumped, failed := 0, 0
	summaries := make([]NodeDumpSummary, 0, len(outcomes))
	for i := range outcomes {
		o := &outcomes[i]
		if o.ok {
			dumped++
		} else {
			failed++
		}
		if o.needConsole {
			o.summary.ConsoleCaptured = d.dumpConsoleOutput(ctx, o.consoleInstID, o.consoleDirName, o.consoleCapped)
		}
		summaries = append(summaries, o.summary)
	}
	return dumped, failed, summaries
}

func (d *logDumper) executeNodeTask(ctx context.Context, task nodeTask) nodeDumpOutcome {
	if task.registered != nil {
		t := *task.registered
		_, partialErr, connErr := d.dumpRegisteredSSH(ctx, t)
		if connErr != nil {
			klog.Infof("could not dump node %s: %v", t.node.Name, connErr)
			return nodeDumpOutcome{
				ok:             false,
				needConsole:    true,
				consoleCapped:  true,
				consoleInstID:  t.instanceID,
				consoleDirName: t.node.Name,
				summary: NodeDumpSummary{
					Name:       t.node.Name,
					InstanceID: t.instanceID,
					Role:       task.role,
					Status:     "unreachable",
					Error:      connErr.Error(),
				},
			}
		}
		status := "dumped"
		errStr := ""
		if partialErr != nil {
			status = "partial"
			errStr = partialErr.Error()
		}
		return nodeDumpOutcome{
			ok: true,
			summary: NodeDumpSummary{
				Name:        t.node.Name,
				InstanceID:  t.instanceID,
				Role:        task.role,
				Status:      status,
				ArtifactDir: t.node.Name,
				Error:       errStr,
			},
		}
	}

	inst := task.unreg
	ip, partialErr, connErr := d.dumpUnregisteredSSH(ctx, inst)
	dirName := ip
	if dirName == "" {
		dirName = inst.Name
	}
	status := "dumped"
	errStr := ""
	if connErr != nil {
		klog.Infof("could not dump node %s: %v", inst.Name, connErr)
		status = "unreachable"
		errStr = connErr.Error()
	} else if partialErr != nil {
		status = "partial"
		errStr = partialErr.Error()
	}
	return nodeDumpOutcome{
		ok:             connErr == nil,
		needConsole:    true,
		consoleCapped:  connErr != nil,
		consoleInstID:  inst.Name,
		consoleDirName: dirName,
		summary: NodeDumpSummary{
			Name:        inst.Name,
			InstanceID:  inst.Name,
			Role:        "unregistered",
			Status:      status,
			ArtifactDir: dirName,
			Error:       errStr,
		},
	}
}

func (d *logDumper) writeNodeSummary(nodes []NodeDumpSummary) {
	if len(nodes) == 0 || d.artifactsDir == "" {
		return
	}
	updateDumpSummary(d.artifactsDir, func(s *DumpSummary) {
		if len(nodes) > maxSummaryNodes {
			s.Nodes = nodes[:maxSummaryNodes]
		} else {
			s.Nodes = nodes
		}
	})
}

func (d *logDumper) effectiveSSHUser(instanceSSHUser string) string {
	if d.explicitSSHUser {
		return ""
	}
	return instanceSSHUser
}

func (d *logDumper) dumpRegisteredSSH(ctx context.Context, target registeredNodeTarget) (string, error, error) {
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}

	d.grantSSHAccess(ctx, target.instanceID)

	var publicIP, privateIP string
	for _, address := range target.node.Status.Addresses {
		if address.Type == corev1.NodeExternalIP {
			publicIP = address.Address
			break
		} else if address.Type == corev1.NodeInternalIP && privateIP == "" {
			privateIP = address.Address
		}
	}
	if publicIP == "" && target.cloudInst != nil && len(target.cloudInst.PublicAddresses) > 0 {
		publicIP = target.cloudInst.PublicAddresses[0]
	}
	if privateIP == "" && target.cloudInst != nil && len(target.cloudInst.PrivateAddresses) > 0 {
		privateIP = target.cloudInst.PrivateAddresses[0]
	}

	sshUser := d.effectiveSSHUser(target.sshUser)
	if publicIP != "" {
		partialErr, connErr := d.dumpNodeWithUser(ctx, target.node.Name, publicIP, sshUser, false)
		return publicIP, partialErr, connErr
	}
	useBastion := d.sshClientFactory != nil && d.sshClientFactory.HasBastion()
	if !useBastion {
		klog.Warningf("no bastion address set, will attempt to connect to node %s directly via private IP %v", target.node.Name, privateIP)
	}
	partialErr, connErr := d.dumpNodeWithUser(ctx, target.node.Name, privateIP, sshUser, useBastion)
	return privateIP, partialErr, connErr
}

func (d *logDumper) dumpUnregisteredSSH(ctx context.Context, node *resources.Instance) (string, error, error) {
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}

	klog.Infof("dumping node not registered in kubernetes: %s", node.Name)
	d.grantSSHAccess(ctx, node.Name)

	var ip string
	useBastion := false
	if len(node.PublicAddresses) > 0 {
		ip = node.PublicAddresses[0]
	} else if len(node.PrivateAddresses) > 0 {
		ip = node.PrivateAddresses[0]
		if d.sshClientFactory != nil && d.sshClientFactory.HasBastion() {
			useBastion = true
		} else {
			klog.Warningf("no bastion address set, will attempt to connect to unregistered node %s directly via private IP %v", node.Name, ip)
		}
	}

	if ip == "" {
		return "", nil, fmt.Errorf("no known addresses for node %s", node.Name)
	}
	partialErr, connErr := d.dumpNodeWithUser(ctx, ip, ip, d.effectiveSSHUser(node.SSHUser), useBastion)
	return ip, partialErr, connErr
}

// dumpNodeWithUser returns (partialErr, connectErr). connectErr is non-nil only when the node
// could not be reached over SSH; partialErr records errors from the batched dump script.
func (d *logDumper) dumpNodeWithUser(ctx context.Context, name string, ip string, sshUser string, useBastion bool) (error, error) {
	if ip == "" {
		return nil, fmt.Errorf("could not find address for %v", name)
	}

	klog.Infof("Dumping node %s", name)

	ctx, cancel := context.WithTimeout(ctx, d.nodeDumpTimeout)
	defer cancel()

	n, err := d.connectToNodeWithUser(ctx, name, ip, sshUser, useBastion)
	if err != nil {
		return nil, fmt.Errorf("connecting: %w", err)
	}

	errs := n.dump(ctx)
	var partialErr error
	for _, e := range errs {
		klog.Warningf("error dumping node %s: %v", name, e)
		partialErr = errors.Join(partialErr, e)
	}

	if err := n.Close(); err != nil {
		klog.Warningf("error closing connection: %v", err)
	}

	return partialErr, nil
}

// sshClient is an interface abstracting *ssh.Client, which allows us to test it.
type sshClient interface {
	io.Closer

	// ExecPiped runs the command, piping stdout & stderr.
	ExecPiped(ctx context.Context, command string, stdout io.Writer, stderr io.Writer) error
}

// verifiedHopClient is optionally implemented by sshClient implementations whose Dial
// has already established an authenticated SSH connection directly to the target host
// (e.g. via direct-tcpip bastion tunneling), avoiding an extra round-trip probe.
type verifiedHopClient interface {
	verifiedHop() bool
}

// sshClientFactory is an interface abstracting SSH connections to a node.
type sshClientFactory interface {
	// Dial creates a new sshClient. With useBastion it connects via the bastion.
	Dial(ctx context.Context, host string, useBastion bool) (sshClient, error)

	// HasBastion returns true if the sshClientFactory has a bastion configured.
	HasBastion() bool
}

// sshUserClientFactory is optionally implemented by factories supporting per-instance SSH users.
type sshUserClientFactory interface {
	DialWithUser(ctx context.Context, host string, user string, useBastion bool) (sshClient, error)
}

type logDumperNode struct {
	client sshClient
	dumper *logDumper

	dir string
}

func (d *logDumper) connectToNodeWithUser(ctx context.Context, nodeName string, host string, sshUser string, useBastion bool) (*logDumperNode, error) {
	if d.sshClientFactory == nil {
		return nil, fmt.Errorf("SSH client not configured")
	}
	var (
		client sshClient
		err    error
	)
	if uf, ok := d.sshClientFactory.(sshUserClientFactory); ok && sshUser != "" {
		client, err = uf.DialWithUser(ctx, host, sshUser, useBastion)
	} else {
		client, err = d.sshClientFactory.Dial(ctx, host, useBastion)
	}
	if err != nil {
		return nil, fmt.Errorf("unable to SSH to %q: %v", host, err)
	}

	// If Dial only reached the bastion (proxy-exec fallback or test fake), probe the hop so a node
	// refusing SSH fails here rather than silently producing empty logs.
	if useBastion {
		alreadyVerified := false
		if vc, ok := client.(verifiedHopClient); ok && vc.verifiedHop() {
			alreadyVerified = true
		}
		if !alreadyVerified {
			var stderr bytes.Buffer
			if err := client.ExecPiped(ctx, "true", io.Discard, &stderr); err != nil {
				_ = client.Close()
				if msg := strings.TrimSpace(stderr.String()); msg != "" {
					return nil, fmt.Errorf("unable to SSH to %q through the bastion: %w: %s", host, err, msg)
				}
				return nil, fmt.Errorf("unable to SSH to %q through the bastion: %w", host, err)
			}
		}
	}

	return &logDumperNode{
		client: client,
		dir:    filepath.Join(d.artifactsDir, nodeName),
		dumper: d,
	}, nil
}

func (n *logDumperNode) Close() error {
	return n.client.Close()
}

// dump collects all diagnostic logs from the node in a single batched SSH session,
// streaming framed sections through SanitizeWriter (or raw passthrough for compressed files).
func (n *logDumperNode) dump(ctx context.Context) []error {
	if ctx.Err() != nil {
		return []error{ctx.Err()}
	}

	nonce := randomHexNonce()
	script := n.buildBatchedScript(nonce)

	demux := getFrameDemuxWriter(n.dir, nonce)
	err := n.client.ExecPiped(ctx, script, demux, io.Discard)
	closeErr := demux.Close()
	putFrameDemuxWriter(demux)

	var errs []error
	if err != nil {
		errs = append(errs, fmt.Errorf("executing batched node dump: %w", err))
	}
	if closeErr != nil {
		errs = append(errs, closeErr)
	}
	return errs
}

func randomHexNonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (n *logDumperNode) buildBatchedScript(nonce string) string {
	n.dumper.scriptOnce.Do(func() {
		n.dumper.scriptBody = n.dumper.compileBatchedScriptBody()
	})
	return "NONCE=" + nonce + "\n" + n.dumper.scriptBody
}

func (d *logDumper) compileBatchedScriptBody() string {
	var sb strings.Builder
	sb.Grow(4096)

	sb.WriteString(`emit() {
  name="$1"
  shift
  printf '__KOPS_DUMP_BEGIN_%s:%s__\n' "$NONCE" "$name"
  "$@" 2>&1 || true
  printf '\n__KOPS_DUMP_END_%s__\n' "$NONCE"
}
emit_sh() {
  name="$1"
  shift
  printf '__KOPS_DUMP_BEGIN_%s:%s__\n' "$NONCE" "$name"
  sh -c "$1" 2>&1 || true
  printf '\n__KOPS_DUMP_END_%s__\n' "$NONCE"
}
`)

	// Kernel log and full systemd journal.
	sb.WriteString("emit kern.log sudo journalctl --output=short-precise -k\n")
	sb.WriteString("emit journal.log sudo journalctl --output=short-precise\n")

	// Registered systemd services.
	if len(d.services) > 0 {
		sb.WriteString("UNITS=$(sudo systemctl list-units -t service --no-pager --no-legend --all 2>/dev/null | awk '{print $1}')\n")
		for _, s := range d.services {
			svc := s + ".service"
			fmt.Fprintf(&sb, "case \"\n$UNITS\n\" in *\"\n%s\n\"*) emit %s sudo journalctl --output=cat -u %s ;; esac\n",
				svc, quoteShell(s+".log"), quoteShell(svc))
		}
	}

	// Network and firewall state.
	sb.WriteString("emit iptables-nat.log sudo iptables -t nat --list-rules\n")
	sb.WriteString("emit iptables-filter.log sudo iptables -t filter --list-rules\n")
	sb.WriteString("emit nftables-ruleset.log sudo nft list ruleset\n")
	sb.WriteString("emit ip-routes.log ip route show table all\n")
	sb.WriteString("emit ip-rules.log ip rule list\n")
	sb.WriteString("emit ip-link.log ip -s link\n")
	sb.WriteString("emit netstat.log ss -s\n")

	// Calico BGP state when enabled.
	if d.dumpBGP {
		sb.WriteString(`pid=$(pgrep -x bird 2>/dev/null | head -1)
if [ -n "$pid" ]; then
  emit bgp-protocols.log sudo nsenter -t "$pid" -m -- birdcl -s /var/run/calico/bird.ctl show protocols all
  emit bird.cfg sudo nsenter -t "$pid" -m -- cat /etc/calico/confd/config/bird.cfg
fi
`)
		sb.WriteString("emit bgp-sockets.log sudo ss -tanp state all '( sport = :179 or dport = :179 )'\n")
		sb.WriteString(`emit_sh bgp-conntrack.log 'if command -v conntrack >/dev/null 2>&1; then sudo conntrack -L -p tcp --dport 179; else sudo grep -E "sport=179|dport=179" /proc/net/nf_conntrack 2>/dev/null || true; fi'
`)
	}

	// /var/log files matching configured prefixes.
	if len(d.files) > 0 {
		sb.WriteString("sudo find /var/log -type f 2>/dev/null | while IFS= read -r f; do\n  case \"$f\" in\n")
		var patterns []string
		for _, name := range d.files {
			patterns = append(patterns, "/var/log/"+name+".log*")
		}
		sb.WriteString("    " + strings.Join(patterns, "|") + ")\n")
		sb.WriteString("      rel=\"${f#/var/log/}\"\n")
		sb.WriteString("      case \"$rel\" in */*) flat=$(printf '%s' \"$rel\" | tr '/' '_') ;; *) flat=\"$rel\" ;; esac\n")
		sb.WriteString("      emit \"$flat\" sudo cat \"$f\"\n")
		sb.WriteString("      ;;\n  esac\ndone\n")
	}

	// Pod selector logs via local kubectl when present.
	if len(d.podSelectors) > 0 {
		sb.WriteString("if command -v kubectl >/dev/null 2>&1; then\n")
		for _, selector := range d.podSelectors {
			kv := strings.Split(selector, "=")
			logFile := fmt.Sprintf("%v.log", kv[len(kv)-1])
			fmt.Fprintf(&sb, "  emit %s kubectl logs -n kube-system --all-containers -l %s\n",
				quoteShell(logFile), quoteShell(selector))
		}
		sb.WriteString("fi\n")
	}

	// Host configs and kernel modules.
	sb.WriteString("emit etchosts cat /etc/hosts\n")
	sb.WriteString("emit sysctls sysctl -a\n")
	sb.WriteString("emit kubelet.conf cat /var/lib/kubelet/kubelet.conf\n")
	sb.WriteString("emit modules cat /proc/modules\n")

	// containerd config files (.toml and .template).
	sb.WriteString(`sudo find /etc/containerd -type f 2>/dev/null | while IFS= read -r f; do
  case "$f" in
    *.toml|*.template)
      rel="${f#/etc/containerd/}"
      emit "containerd/$rel" sudo cat "$f"
      ;;
  esac
done
`)

	return sb.String()
}

// frameDemuxWriter splits a single framed SSH stdout stream into artifact files.
// Text sections stream through SanitizeWriter; compressed/binary sections (.gz, .xz,
// .zst, .bz2, .zip, .tar) are copied byte-exact so rotated archives stay intact.
type frameDemuxWriter struct {
	baseDir     string
	beginPrefix []byte
	endMarker   []byte

	lineBuf           []byte
	bw                *bufio.Writer
	lf                lazySanitizedFile
	active            bool
	pendingBlankLines int

	// Raw byte-exact passthrough state for compressed/binary files.
	rawMode       bool
	rawPath       string
	rawFile       *os.File
	rawPendingNL  bool
	rawLeadingNLs int

	seenFiles   map[string]struct{}
	createdDirs map[string]struct{}
	errs        []error
}

var frameDemuxPool = sync.Pool{
	New: func() any {
		return &frameDemuxWriter{
			lineBuf:     make([]byte, 0, 1024),
			bw:          bufio.NewWriterSize(io.Discard, defaultFileBufSize),
			seenFiles:   make(map[string]struct{}, 32),
			createdDirs: make(map[string]struct{}, 4),
		}
	},
}

func getFrameDemuxWriter(baseDir, nonce string) *frameDemuxWriter {
	d := frameDemuxPool.Get().(*frameDemuxWriter)
	d.reset(baseDir, nonce)
	return d
}

func putFrameDemuxWriter(d *frameDemuxWriter) {
	if cap(d.lineBuf) > 64*1024 {
		d.lineBuf = make([]byte, 0, 1024)
	} else {
		d.lineBuf = d.lineBuf[:0]
	}
	clear(d.seenFiles)
	clear(d.createdDirs)
	d.errs = d.errs[:0]
	d.active = false
	d.rawMode = false
	d.rawFile = nil
	d.rawPendingNL = false
	d.rawLeadingNLs = 0
	d.pendingBlankLines = 0
	frameDemuxPool.Put(d)
}

func (d *frameDemuxWriter) reset(baseDir, nonce string) {
	d.baseDir = baseDir
	d.beginPrefix = append(d.beginPrefix[:0], "__KOPS_DUMP_BEGIN_"...)
	d.beginPrefix = append(d.beginPrefix, nonce...)
	d.beginPrefix = append(d.beginPrefix, ':')
	d.endMarker = append(d.endMarker[:0], "__KOPS_DUMP_END_"...)
	d.endMarker = append(d.endMarker, nonce...)
	d.endMarker = append(d.endMarker, "__"...)
	d.lineBuf = d.lineBuf[:0]
	d.active = false
	d.rawMode = false
	d.rawPath = ""
	d.rawFile = nil
	d.rawPendingNL = false
	d.rawLeadingNLs = 0
	d.pendingBlankLines = 0
	clear(d.seenFiles)
	clear(d.createdDirs)
	d.errs = d.errs[:0]
}

func isBinaryArtifactPath(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".gz", ".xz", ".zst", ".bz2", ".zip", ".tar":
		return true
	default:
		return false
	}
}

func (d *frameDemuxWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	for len(p) > 0 {
		nl := bytes.IndexByte(p, '\n')
		if nl < 0 {
			d.lineBuf = append(d.lineBuf, p...)
			// Prevent unbounded growth on giant chunks without newlines.
			if len(d.lineBuf) >= flushLineThreshold && d.active {
				if d.rawMode {
					if !bytes.HasPrefix(d.lineBuf, d.endMarker[:min(len(d.lineBuf), len(d.endMarker))]) {
						d.writeRawSectionBytes(d.lineBuf, false)
						d.lineBuf = d.lineBuf[:0]
					}
				} else {
					d.flushContentChunk(d.lineBuf, false)
					d.lineBuf = d.lineBuf[:0]
				}
			}
			break
		}
		var line []byte
		if len(d.lineBuf) > 0 {
			d.lineBuf = append(d.lineBuf, p[:nl]...)
			line = d.lineBuf
		} else {
			line = p[:nl]
		}
		d.processLine(line)
		d.lineBuf = d.lineBuf[:0]
		p = p[nl+1:]
	}
	return origLen, nil
}

func (d *frameDemuxWriter) processLine(line []byte) {
	trimmed := bytes.TrimSuffix(line, []byte{'\r'})

	if bytes.HasPrefix(trimmed, d.beginPrefix) && bytes.HasSuffix(trimmed, []byte("__")) {
		rel := string(trimmed[len(d.beginPrefix) : len(trimmed)-2])
		d.openSection(rel)
		return
	}
	if bytes.Equal(trimmed, d.endMarker) {
		d.closeSection()
		return
	}
	if !d.active {
		return
	}
	if d.rawMode {
		d.writeRawSectionBytes(line, true)
		return
	}
	if len(trimmed) == 0 {
		if d.lf.Written() > 0 {
			d.pendingBlankLines++
		}
		return
	}
	d.flushContentChunk(line, true)
}

func (d *frameDemuxWriter) writeRawSectionBytes(chunk []byte, hadNewline bool) {
	if d.rawFile == nil && len(chunk) == 0 {
		// Defer creating the file on leading empty lines so truly empty sections create
		// no 0-byte file, while binary payloads beginning with 0x0a preserve exact bytes.
		if hadNewline {
			d.rawLeadingNLs++
		}
		return
	}
	if d.rawFile == nil {
		dir := filepath.Dir(d.rawPath)
		if _, ok := d.createdDirs[dir]; !ok {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				d.errs = append(d.errs, err)
				return
			}
			d.createdDirs[dir] = struct{}{}
		}
		f, err := os.OpenFile(d.rawPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			d.errs = append(d.errs, err)
			return
		}
		d.bw.Reset(f)
		d.rawFile = f
		for d.rawLeadingNLs > 0 {
			if _, err := d.bw.Write(newlineBytes); err != nil {
				d.errs = append(d.errs, err)
			}
			d.rawLeadingNLs--
		}
	}
	if d.rawPendingNL {
		if _, err := d.bw.Write(newlineBytes); err != nil {
			d.errs = append(d.errs, err)
		}
		d.rawPendingNL = false
	}
	if len(chunk) > 0 {
		if _, err := d.bw.Write(chunk); err != nil {
			d.errs = append(d.errs, err)
		}
	}
	if hadNewline {
		d.rawPendingNL = true
	}
}

func (d *frameDemuxWriter) flushContentChunk(chunk []byte, withNewline bool) {
	for d.pendingBlankLines > 0 {
		_, _ = d.lf.WriteRaw(newlineBytes)
		d.pendingBlankLines--
	}
	_, _ = d.lf.WriteRaw(chunk)
	if withNewline {
		_, _ = d.lf.WriteRaw(newlineBytes)
	}
}

func (d *frameDemuxWriter) openSection(rel string) {
	d.closeSection()

	clean := filepath.Clean(rel)
	if clean == "." || clean == "" || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return
	}
	// Preserve both journalctl outputs and /var/log files of the same basename (e.g. kern.log).
	if _, exists := d.seenFiles[clean]; exists {
		dir := filepath.Dir(clean)
		base := filepath.Base(clean)
		if dir == "." {
			clean = "var-log-" + base
		} else {
			clean = filepath.Join(dir, "var-log-"+base)
		}
	}
	d.seenFiles[clean] = struct{}{}
	d.pendingBlankLines = 0
	fullPath := filepath.Join(d.baseDir, clean)

	if isBinaryArtifactPath(clean) {
		d.rawMode = true
		d.rawPath = fullPath
		d.rawFile = nil
		d.rawPendingNL = false
		d.rawLeadingNLs = 0
		d.active = true
		return
	}

	d.rawMode = false
	d.lf.Reset(fullPath, 0o600, d.bw)
	if _, ok := d.createdDirs[filepath.Dir(fullPath)]; ok {
		d.lf.SetDirReady(true)
	}
	d.active = true
}

func (d *frameDemuxWriter) closeSection() {
	if !d.active {
		return
	}
	if d.rawMode {
		if d.rawFile != nil {
			if err := d.bw.Flush(); err != nil {
				d.errs = append(d.errs, err)
			}
			d.bw.Reset(io.Discard)
			if err := d.rawFile.Close(); err != nil {
				d.errs = append(d.errs, err)
			}
			d.rawFile = nil
		}
		d.rawMode = false
		d.rawPendingNL = false
		d.rawLeadingNLs = 0
		d.active = false
		return
	}
	dirReady := d.lf.dirReady
	path := d.lf.path
	if err := d.lf.Close(); err != nil {
		d.errs = append(d.errs, err)
	} else if dirReady {
		d.createdDirs[filepath.Dir(path)] = struct{}{}
	}
	d.active = false
	d.pendingBlankLines = 0
}

func (d *frameDemuxWriter) Close() error {
	if len(d.lineBuf) > 0 {
		d.processLine(d.lineBuf)
		d.lineBuf = d.lineBuf[:0]
	}
	d.closeSection()
	if len(d.errs) > 0 {
		return d.errs[0]
	}
	return nil
}

// sshClientImplementation binds sshClient to a *ssh.Client.
type sshClientImplementation struct {
	client      *ssh.Client
	forwardTo   string
	forwardUser string
	tunneled    bool
}

var _ sshClient = &sshClientImplementation{}
var _ verifiedHopClient = &sshClientImplementation{}

func (s *sshClientImplementation) verifiedHop() bool {
	return s.tunneled
}

// ExecPiped implements sshClient::ExecPiped.
func (s *sshClientImplementation) ExecPiped(ctx context.Context, cmd string, stdout io.Writer, stderr io.Writer) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	finished := make(chan error, 1)
	go func() {
		session, err := s.client.NewSession()
		if err != nil {
			finished <- fmt.Errorf("error creating ssh session: %v", err)
			return
		}
		defer session.Close()

		session.Stdout = stdout
		session.Stderr = stderr

		if s.forwardTo != "" {
			if s.forwardUser != "" {
				cmd = fmt.Sprintf("ssh -o 'StrictHostKeyChecking no' -o ConnectTimeout=5 -l %s %s %s", quoteShell(s.forwardUser), quoteShell(s.forwardTo), quoteShell(cmd))
			} else {
				cmd = fmt.Sprintf("ssh -o 'StrictHostKeyChecking no' -o ConnectTimeout=5 %s %s", quoteShell(s.forwardTo), quoteShell(cmd))
			}
		}

		klog.V(2).Infof("running SSH command: %v", cmd)

		finished <- session.Run(cmd)
	}()

	select {
	case <-ctx.Done():
		klog.Infof("closing SSH tcp connection due to context completion")
		_ = s.Close()
		<-finished
		return ctx.Err()

	case err := <-finished:
		return err
	}
}

func quoteShell(s string) string {
	var q strings.Builder
	q.WriteString("'")
	for _, c := range s {
		if c == '\'' || c == '\\' {
			q.WriteString("'\\")
		}
		q.WriteRune(c)
		if c == '\'' || c == '\\' {
			q.WriteRune('\'')
		}
	}
	q.WriteString("'")
	return q.String()
}

func (s *sshClientImplementation) Close() error {
	if s.client == nil {
		return nil
	}
	return s.client.Close()
}

// sshClientFactoryImplementation manages direct and bastion-tunneled SSH connections,
// pooling the bastion SSH client across concurrent private-node dumps and falling back
// to legacy remote-ssh + agent forwarding if the bastion refuses direct-tcpip tunneling.
type sshClientFactoryImplementation struct {
	bastion   string
	sshConfig *ssh.ClientConfig
	keyRing   agent.Agent

	bastionMu     sync.Mutex
	bastionClient *ssh.Client
}

var _ sshClientFactory = &sshClientFactoryImplementation{}
var _ sshUserClientFactory = &sshClientFactoryImplementation{}

func (f *sshClientFactoryImplementation) HasBastion() bool {
	return f.bastion != ""
}

func (f *sshClientFactoryImplementation) Close() error {
	f.bastionMu.Lock()
	defer f.bastionMu.Unlock()
	if f.bastionClient != nil {
		err := f.bastionClient.Close()
		f.bastionClient = nil
		return err
	}
	return nil
}

func joinHostPortDefault22(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(host, "22")
}

func (f *sshClientFactoryImplementation) configForUser(user string) *ssh.ClientConfig {
	if f.sshConfig == nil {
		return nil
	}
	if user == "" || user == f.sshConfig.User {
		return f.sshConfig
	}
	cfg := *f.sshConfig
	cfg.User = user
	return &cfg
}

func (f *sshClientFactoryImplementation) getBastionClient(ctx context.Context) (*ssh.Client, error) {
	f.bastionMu.Lock()
	defer f.bastionMu.Unlock()

	if f.bastionClient != nil {
		return f.bastionClient, nil
	}
	client, err := dialSSHDirect(ctx, joinHostPortDefault22(f.bastion), f.sshConfig)
	if err != nil {
		return nil, err
	}
	f.bastionClient = client
	return client, nil
}

func (f *sshClientFactoryImplementation) resetBastionClient(failed *ssh.Client) {
	f.bastionMu.Lock()
	defer f.bastionMu.Unlock()
	if f.bastionClient == failed && failed != nil {
		_ = failed.Close()
		f.bastionClient = nil
	}
}

func (f *sshClientFactoryImplementation) Dial(ctx context.Context, host string, useBastion bool) (sshClient, error) {
	return f.DialWithUser(ctx, host, "", useBastion)
}

func (f *sshClientFactoryImplementation) DialWithUser(ctx context.Context, host string, user string, useBastion bool) (sshClient, error) {
	if host == "" {
		return nil, fmt.Errorf("host is empty")
	}

	targetAddr := joinHostPortDefault22(host)
	targetCfg := f.configForUser(user)

	if targetCfg == nil {
		return nil, fmt.Errorf("SSH credentials not configured")
	}
	if !useBastion {
		client, err := dialSSHDirect(ctx, targetAddr, targetCfg)
		if err != nil {
			return nil, err
		}
		return &sshClientImplementation{client: client}, nil
	}

	if f.bastion == "" {
		return nil, fmt.Errorf("bastion is not set, but useBastion is true")
	}

	bastionClient, err := f.getBastionClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("dialing bastion %s: %w", f.bastion, err)
	}

	// Prefer direct-tcpip tunneling through the pooled bastion connection.
	tunneledClient, err := dialSSHViaBastion(ctx, bastionClient, targetAddr, targetCfg)
	if err != nil {
		// If the bastion forbids TCP forwarding, fall back to legacy remote ssh + agent forwarding.
		if ctx.Err() == nil && isTunnelForbiddenErr(err) && f.keyRing != nil {
			klog.V(2).Infof("bastion %s rejected direct-tcpip forwarding (%v); falling back to SSH agent forwarding", f.bastion, err)
			return f.dialViaBastionProxyExec(ctx, host, user)
		}
		// If the pooled bastion connection dropped, reconnect once and retry.
		if ctx.Err() == nil && isConnectionClosedErr(err) {
			f.resetBastionClient(bastionClient)
			if freshBastion, bErr := f.getBastionClient(ctx); bErr == nil {
				tunneledClient, err = dialSSHViaBastion(ctx, freshBastion, targetAddr, targetCfg)
			}
		}
		if err != nil {
			return nil, err
		}
	}

	return &sshClientImplementation{
		client:   tunneledClient,
		tunneled: true,
	}, nil
}

// dialViaBastionProxyExec opens a dedicated bastion SSH connection with agent forwarding
// enabled, for bastions configured with AllowTcpForwarding no.
func (f *sshClientFactoryImplementation) dialViaBastionProxyExec(ctx context.Context, targetHost string, targetUser string) (sshClient, error) {
	client, err := dialSSHDirect(ctx, joinHostPortDefault22(f.bastion), f.sshConfig)
	if err != nil {
		return nil, err
	}
	if err := agent.ForwardToAgent(client, f.keyRing); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("forwarding ssh auth to keyring: %w", err)
	}
	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("creating ssh session for agent forwarding: %w", err)
	}
	err = agent.RequestAgentForwarding(session)
	_ = session.Close()
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("requesting agent forwarding: %w", err)
	}
	return &sshClientImplementation{
		client:      client,
		forwardTo:   targetHost,
		forwardUser: targetUser,
	}, nil
}

func isTunnelForbiddenErr(err error) bool {
	var openErr *ssh.OpenChannelError
	if errors.As(err, &openErr) {
		return openErr.Reason == ssh.Prohibited || openErr.Reason == ssh.UnknownChannelType
	}
	return false
}

func isConnectionClosedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "EOF") || strings.Contains(msg, "use of closed network connection") || strings.Contains(msg, "broken pipe")
}

func dialSSHDirect(ctx context.Context, addr string, sshCfg *ssh.ClientConfig) (*ssh.Client, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("error dialing tcp %s: %w", addr, err)
	}
	return finishSSHHandshake(ctx, conn, addr, sshCfg)
}

func dialSSHViaBastion(ctx context.Context, bastion *ssh.Client, targetAddr string, sshCfg *ssh.ClientConfig) (*ssh.Client, error) {
	type dialRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialRes, 1)
	go func() {
		conn, err := bastion.Dial("tcp", targetAddr)
		ch <- dialRes{conn: conn, err: err}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return nil, fmt.Errorf("tunneling to %s via bastion: %w", targetAddr, res.err)
		}
		return finishSSHHandshake(ctx, res.conn, targetAddr, sshCfg)
	}
}

func finishSSHHandshake(ctx context.Context, conn net.Conn, addr string, sshCfg *ssh.ClientConfig) (*ssh.Client, error) {
	type hsRes struct {
		client *ssh.Client
		err    error
	}
	finished := make(chan hsRes, 1)
	go func() {
		c, chans, reqs, err := ssh.NewClientConn(conn, addr, sshCfg)
		if err != nil {
			_ = conn.Close()
			finished <- hsRes{err: err}
			return
		}
		finished <- hsRes{client: ssh.NewClient(c, chans, reqs)}
	}()

	select {
	case <-ctx.Done():
		klog.Infof("cancelling SSH tcp connection due to context completion")
		_ = conn.Close()
		res := <-finished
		if res.client != nil {
			_ = res.client.Close()
		}
		return nil, ctx.Err()
	case res := <-finished:
		return res.client, res.err
	}
}
