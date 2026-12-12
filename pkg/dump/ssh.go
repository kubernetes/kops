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
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const (
	sshDialTimeout         = 10 * time.Second
	bastionDialTimeout     = 15 * time.Second
	bastionCloseGraceDelay = 500 * time.Millisecond
	maxSSHStderrBytes      = 8 << 10
)

type sshCollector struct {
	baseCtx context.Context
	cancel  context.CancelFunc

	bastion     string
	bastionUser string
	config      *ssh.ClientConfig
	ring        agent.Agent
	script      string

	mu     sync.Mutex
	closed bool
	shared *bastionConn
	wg     sync.WaitGroup
}

// bastionConn publishes the result of a single shared bastion dial so
// concurrent workers can wait or cancel independently without one worker's
// timeout poisoning the bastion dial for its siblings.
type bastionConn struct {
	ready        chan struct{}
	client       *ssh.Client
	err          error
	forwardAgent func() error
}

func newSSHCollector(parentCtx context.Context, bastion, bastionUser string, config *ssh.ClientConfig, ring agent.Agent, includeBGP bool) *sshCollector {
	baseCtx, cancel := context.WithCancel(parentCtx)
	return &sshCollector{
		baseCtx:     baseCtx,
		cancel:      cancel,
		bastion:     bastion,
		bastionUser: bastionUser,
		config:      config,
		ring:        ring,
		script:      nodeBatch(includeBGP),
	}
}

func (c *sshCollector) Close() error {
	c.cancel()

	c.mu.Lock()
	c.closed = true
	b := c.shared
	c.shared = nil
	c.mu.Unlock()

	var closeErr error
	if b != nil {
		<-b.ready
		if b.client != nil {
			if err := b.client.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				closeErr = err
			}
		}
	}
	c.wg.Wait()
	return closeErr
}

func (c *sshCollector) getBastion(ctx context.Context) (*bastionConn, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, context.Canceled
	}
	b := c.shared
	if b == nil {
		b = &bastionConn{ready: make(chan struct{})}
		c.shared = b
		c.wg.Add(1)
		go c.dialBastion(b)
	}
	c.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.ready:
		return b, b.err
	}
}

func (c *sshCollector) dialBastion(b *bastionConn) {
	defer c.wg.Done()

	forget := func() {
		c.mu.Lock()
		if c.shared == b {
			c.shared = nil
		}
		c.mu.Unlock()
	}

	dialCtx, cancel := context.WithTimeout(c.baseCtx, bastionDialTimeout)
	client, err := c.connect(dialCtx, c.bastion, c.bastionUser, nil)
	cancel()

	if err != nil {
		b.err = err
		forget()
		close(b.ready)
		return
	}

	b.client = client
	b.forwardAgent = sync.OnceValue(func() error {
		return agent.ForwardToAgent(b.client, c.ring)
	})
	close(b.ready)

	_ = client.Wait()
	forget()
}

// watch interrupts a wedged bastion transport if ctx cancels and the channel
// fails to unwind within bastionCloseGraceDelay. A healthy bastion closes the
// individual channel promptly, leaving sibling tunnels undisturbed.
func (b *bastionConn) watch(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(bastionCloseGraceDelay)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			_ = b.client.Close()
		}
	})
	return func() {
		if !stop() {
			close(done)
		}
	}
}

func sshAddress(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(host, "22")
}

func quoteShellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (c *sshCollector) connect(ctx context.Context, host, user string, bastion *bastionConn) (*ssh.Client, error) {
	if host == "" {
		return nil, errors.New("empty SSH host")
	}
	addr := sshAddress(host)

	var conn net.Conn
	var err error
	if bastion != nil {
		// Use DialContext with a bounded dial timeout so a blackhole node
		// behind a healthy bastion times out without closing the shared
		// bastion transport for sibling workers.
		dialCtx, cancel := context.WithTimeout(ctx, sshDialTimeout)
		conn, err = bastion.client.DialContext(dialCtx, "tcp", addr)
		cancel()
	} else {
		dialer := net.Dialer{Timeout: sshDialTimeout}
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}

	// DialContext does not bound the SSH handshake, and tunneled channels do
	// not support deadlines, so close conn directly if ctx cancels. If the
	// bastion ignores channel close during handshake, watch resets it.
	if bastion != nil {
		unwatch := bastion.watch(ctx)
		defer unwatch()
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	cfg := *c.config
	cfg.User = user
	cc, channels, requests, err := ssh.NewClientConn(conn, addr, &cfg)
	if err != nil {
		return nil, err // NewClientConn closes conn on failure.
	}
	return ssh.NewClient(cc, channels, requests), nil
}

func (c *sshCollector) Collect(ctx context.Context, host, user string, viaBastion bool, artifacts *Artifacts, dir string) (reached bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	defer func() {
		if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = errors.Join(err, ctx.Err())
		}
		if err != nil {
			err = fmt.Errorf("SSH %s@%s: %w", user, host, err)
		}
	}()

	var bastion *bastionConn
	if viaBastion {
		bastion, err = c.getBastion(ctx)
		if err != nil {
			return false, fmt.Errorf("connecting to bastion %s@%s: %w", c.bastionUser, c.bastion, err)
		}
	}

	node, err := c.connect(ctx, host, user, bastion)
	if err != nil {
		// Only expose the agent to bastions that disallow direct-tcpip
		// forwarding, never on node authentication errors or refused TCP.
		var refused *ssh.OpenChannelError
		if bastion == nil || c.ring == nil || ctx.Err() != nil ||
			!errors.As(err, &refused) ||
			(refused.Reason != ssh.Prohibited && refused.Reason != ssh.UnknownChannelType) {
			return false, err
		}
		if err := bastion.forwardAgent(); err != nil {
			return false, fmt.Errorf("forwarding agent to bastion: %w", err)
		}
		unwatch := bastion.watch(ctx)
		defer unwatch()

		// Stream the script over stdin rather than nesting shell quoting.
		hostname, port, _ := net.SplitHostPort(sshAddress(host))
		cmd := fmt.Sprintf(
			"ssh -T -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no -p %s -l %s -- %s bash -s",
			quoteShellArg(port), quoteShellArg(user), quoteShellArg(hostname),
		)
		return c.run(ctx, bastion.client, cmd, true, artifacts, dir)
	}
	if bastion != nil {
		unwatch := bastion.watch(ctx)
		defer unwatch()
	}
	defer func() { _ = node.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = node.Close() })
	defer stop()

	_, err = c.run(ctx, node, "bash -s", false, artifacts, dir)
	return true, err
}

// sshStderr retains a bounded prefix of remote stderr while continuously
// draining excess bytes so the shared SSH channel window never stalls stdout.
type sshStderr []byte

func (w *sshStderr) Write(p []byte) (int, error) {
	if remaining := maxSSHStderrBytes - len(*w); remaining > 0 {
		*w = append(*w, p[:min(len(p), remaining)]...)
	}
	return len(p), nil
}

func (c *sshCollector) run(ctx context.Context, client *ssh.Client, cmd string, forwardAgent bool, artifacts *Artifacts, dir string) (bool, error) {
	session, err := client.NewSession()
	if err != nil {
		return false, fmt.Errorf("opening SSH session: %w", err)
	}
	defer func() { _ = session.Close() }()

	if forwardAgent {
		stop := context.AfterFunc(ctx, func() { _ = session.Close() })
		defer stop()
		if err := agent.RequestAgentForwarding(session); err != nil {
			return false, fmt.Errorf("requesting agent forwarding on bastion: %w", err)
		}
	}

	out, err := session.StdoutPipe()
	if err != nil {
		return false, err
	}
	var stderr sshStderr
	session.Stdin = strings.NewReader(c.script)
	session.Stderr = &stderr

	if err := session.Start(cmd); err != nil {
		return false, fmt.Errorf("starting node batch: %w", err)
	}

	started, batchErr := readBatch(out, artifacts, dir)
	// Drain stdout before Wait so a still-running remote process cannot block
	// on the SSH channel window if readBatch stopped early on a corrupt frame.
	_, drainErr := io.Copy(io.Discard, out)
	err = errors.Join(batchErr, drainErr, session.Wait())
	if err != nil && len(stderr) != 0 {
		if msg := strings.TrimSpace(sanitizeText(string(stderr))); msg != "" {
			err = fmt.Errorf("%w; stderr: %s", err, msg)
		}
	}
	return started, err
}
