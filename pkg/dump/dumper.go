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
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	v1 "k8s.io/api/core/v1"
	"k8s.io/kops/pkg/resources"
)

const (
	defaultNodeDumpTimeout = time.Minute
	nodeConcurrency        = 8
	consoleOutputTimeout   = 30 * time.Second
	maxConsoleOutputs      = 5
	defaultSSHUser         = "ubuntu"
)

// NodeOptions configures SSH and serial-console collection for a single dump
// run. A nil SSHConfig disables SSH while still permitting serial console
// capture for unreachable or unregistered instances.
type NodeOptions struct {
	// SSHConfig supplies authentication and host-key settings for SSH dials.
	SSHConfig *ssh.ClientConfig
	// KeyRing provides keys for SSH agent forwarding when a bastion disallows
	// direct-tcpip tunneling.
	KeyRing agent.Agent
	// SSHUser overrides per-instance usernames (and the bastion username) when
	// non-empty.
	SSHUser string
	// MaxNodes caps the number of successfully reached nodes dumped over SSH.
	// Control-plane nodes are always attempted regardless of MaxNodes.
	MaxNodes int
	// Timeout bounds the time spent connecting to and dumping a single node.
	Timeout time.Duration
	// DumpBGP enables Calico BIRD diagnostics on each node.
	DumpBGP bool
	// Groups supplies cloud instance-group metadata used to supplement missing
	// or partial cloud inventory entries.
	Groups []CloudInstanceGroupDump
	// GrantSSHAccess optionally authorizes short-lived SSH access (such as AWS
	// EC2 Instance Connect for Karpenter nodes) before dialing an instance.
	GrantSSHAccess func(ctx context.Context, instanceID, user string) error
	// ConsoleOutput optionally fetches an instance's serial console output.
	ConsoleOutput func(ctx context.Context, instanceID string) ([]byte, error)
}

type nodeCollector struct {
	artifacts *Artifacts
	options   NodeOptions
	bastion   bool
	collect   func(ctx context.Context, host, user string, viaBastion bool, artifacts *Artifacts, dir string) (bool, error)
}

// DumpAllNodes collects per-node SSH diagnostics and serial console output in
// priority order (control plane, unregistered cloud instances, regular workers)
// using bounded worker pools.
func (a *Artifacts) DumpAllNodes(ctx context.Context, nodes []v1.Node, cloud *resources.Dump, options NodeOptions) {
	if options.Timeout <= 0 {
		options.Timeout = defaultNodeDumpTimeout
	}
	collector := nodeCollector{
		artifacts: a,
		options:   options,
	}
	cloud = withGroupInstances(cloud, options.Groups)
	if options.SSHConfig != nil {
		bastionAddr, bastionUser := findBastion(cloud)
		sshClient := newSSHCollector(
			ctx,
			bastionAddr,
			cmp.Or(options.SSHUser, bastionUser, defaultSSHUser),
			options.SSHConfig,
			options.KeyRing,
			options.DumpBGP,
		)
		defer func() {
			a.RecordError(sshClient.Close())
		}()
		collector.collect = sshClient.Collect
		collector.bastion = bastionAddr != ""
	}
	collector.run(ctx, planNodes(nodes, cloud))
}

type nodeResult struct {
	target  nodeTarget
	dir     string
	reached bool
	err     error
}

func (c *nodeCollector) dumpNode(ctx context.Context, r *nodeResult) {
	t := r.target
	if t.host == "" {
		r.err = errors.New("no known IP address")
		return
	}
	if c.collect == nil {
		return
	}

	nodeCtx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()

	user := cmp.Or(c.options.SSHUser, t.user, defaultSSHUser)
	if c.options.GrantSSHAccess != nil && t.id != "" {
		// Short-lived access grants are best effort because launch-template
		// nodes may already trust the cluster key pair.
		if err := c.options.GrantSSHAccess(nodeCtx, t.id, user); err != nil {
			c.artifacts.RecordError(fmt.Errorf("granting SSH access to %s: %w", t.id, err))
		}
	}
	r.reached, r.err = c.collect(nodeCtx, t.host, user, t.private && c.bastion, c.artifacts, r.dir)
}

// run executes the prioritized node plan. Only successfully reached nodes
// consume MaxNodes slots; control-plane nodes are always attempted even when
// MaxNodes is 0.
func (c *nodeCollector) run(ctx context.Context, plan nodePlan) {
	remaining := max(0, c.options.MaxNodes)
	consolesLeft := maxConsoleOutputs
	seenDirs := make(map[string]bool)
	var consoleJobs []*nodeResult

	priorities := [][]nodeTarget{plan.special, plan.missing, plan.regular}
	for priority, targets := range priorities {
		for len(targets) > 0 && ctx.Err() == nil {
			limit := len(targets)
			if priority != 0 {
				limit = min(limit, max(0, remaining))
			}

			consoleOnly := limit == 0
			if consoleOnly {
				// Past MaxNodes, still capture serial consoles for remaining
				// unregistered instances up to maxConsoleOutputs.
				if priority != 1 || consolesLeft == 0 || c.options.ConsoleOutput == nil {
					break
				}
				limit = len(targets)
			}

			batch := make([]nodeResult, 0, limit)
			for _, t := range targets[:limit] {
				dir := t.name
				if !consoleOnly && !t.registered && t.host != "" {
					dir = t.host
				}
				if !isValidNodeDir(dir) || seenDirs[dir] {
					c.artifacts.RecordError(fmt.Errorf("unsafe or duplicate node directory %q", dir))
					continue
				}
				seenDirs[dir] = true
				batch = append(batch, nodeResult{target: t, dir: dir})
			}
			targets = targets[limit:]

			if !consoleOnly && c.collect != nil && len(batch) > 0 {
				_ = parallel(ctx, min(nodeConcurrency, len(batch)), pointers(batch), func(r *nodeResult) error {
					c.dumpNode(ctx, r)
					return nil
				})
			}

			// Allocate capped console attempts in deterministic discovery order
			// rather than worker completion order. Unregistered nodes reached
			// over SSH are uncapped because they are bounded by MaxNodes.
			for i := range batch {
				r := &batch[i]
				if r.err != nil {
					c.artifacts.RecordError(fmt.Errorf("dumping node %s: %w", r.target.name, r.err))
				}
				if r.reached {
					remaining--
				}
				wantsConsole := c.options.ConsoleOutput != nil && r.target.id != "" &&
					((!r.reached && consolesLeft > 0) || (r.reached && !r.target.registered))
				if wantsConsole {
					if !r.reached {
						consolesLeft--
					}
					consoleJobs = append(consoleJobs, r)
				} else if !consoleOnly {
					c.record(r, false)
				}
			}
		}
	}

	if len(consoleJobs) == 0 {
		return
	}

	// Fetch serial consoles with a fresh timeout: a failed SSH dial may have
	// consumed nodeDumpTimeout. Always record every attempted node even if ctx
	// is canceled mid-way through console collection.
	consoleWritten := make([]bool, len(consoleJobs))
	jobIndices := func(yield func(int) bool) {
		for i := range consoleJobs {
			if !yield(i) {
				return
			}
		}
	}
	err := parallel(ctx, min(nodeConcurrency, len(consoleJobs)), jobIndices, func(i int) error {
		r := consoleJobs[i]
		fetchCtx, cancel := context.WithTimeout(ctx, consoleOutputTimeout)
		defer cancel()

		output, err := c.options.ConsoleOutput(fetchCtx, r.target.id)
		if len(output) != 0 {
			wrote, writeErr := c.artifacts.writeLog(r.dir+"/console-output.log", bytes.NewReader(output))
			consoleWritten[i] = wrote
			err = errors.Join(err, writeErr)
		}
		if err != nil {
			return fmt.Errorf("console output of %s: %w", r.target.id, err)
		}
		return nil
	})
	c.artifacts.RecordError(err)

	for i, r := range consoleJobs {
		c.record(r, consoleWritten[i])
	}
}

func isValidNodeDir(dir string) bool {
	if !safeComponent(dir) {
		return false
	}
	switch dir {
	case "cluster-info", SummaryFileName, CloudInstanceGroupsFileName:
		return false
	}
	return true
}

func (c *nodeCollector) record(r *nodeResult, wroteConsole bool) {
	entry := nodeSummary{
		Name:      r.target.name,
		Instance:  r.target.id,
		Directory: r.dir,
	}
	switch {
	case r.reached && r.err != nil:
		entry.Status = "partial"
	case r.reached:
		entry.Status = "dumped"
	case wroteConsole:
		entry.Status = "console-only"
	default:
		entry.Status = "unreachable"
		entry.Directory = ""
	}
	c.artifacts.addNode(entry)
}
