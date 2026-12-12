/*
Copyright The Kubernetes Authors.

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
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/resources"
)

func TestMatchNodesToInstancesAllClouds(t *testing.T) {
	grid := []struct {
		name           string
		nodes          []corev1.Node
		cloudInstances []*resources.Instance
		wantSpecial    int
		wantRegular    int
		wantMissing    int
		wantInstID     string
		wantSSHUser    string
	}{
		{
			name: "aws resource-based node name",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "i-012345", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
				Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-2a/i-012345"},
			}},
			cloudInstances: []*resources.Instance{{Name: "i-012345", SSHUser: "ubuntu"}},
			wantSpecial:    1,
			wantInstID:     "i-012345",
			wantSSHUser:    "ubuntu",
		},
		{
			name: "aws IP-based node name",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "ip-172-20-1-10.ec2.internal", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
				Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-2a/i-0abcdef"},
			}},
			cloudInstances: []*resources.Instance{{Name: "i-0abcdef", SSHUser: "ec2-user"}},
			wantSpecial:    1,
			wantInstID:     "i-0abcdef",
			wantSSHUser:    "ec2-user",
		},
		{
			name: "gce instance name",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "nodes-us-central1-a-1234"},
				Spec:       corev1.NodeSpec{ProviderID: "gce://proj/us-central1-a/nodes-us-central1-a-1234"},
			}},
			cloudInstances: []*resources.Instance{{Name: "nodes-us-central1-a-1234", SSHUser: "ubuntu"}},
			wantRegular:    1,
			wantInstID:     "nodes-us-central1-a-1234",
			wantSSHUser:    "ubuntu",
		},
		{
			name: "azure vmss provider ID",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "nodes-eastus000000"},
				Spec:       corev1.NodeSpec{ProviderID: "azure:///subscriptions/s/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/nodes-eastus/virtualMachines/0"},
			}},
			cloudInstances: []*resources.Instance{{Name: "nodes-eastus_0", SSHUser: "kops"}},
			wantRegular:    1,
			wantInstID:     "nodes-eastus_0",
			wantSSHUser:    "kops",
		},
		{
			name: "digitalocean droplet ID vs private IP node name",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "10.10.0.5"},
				Spec:       corev1.NodeSpec{ProviderID: "digitalocean://99887766"},
			}},
			cloudInstances: []*resources.Instance{{Name: "99887766", SSHUser: "root"}},
			wantRegular:    1,
			wantInstID:     "99887766",
			wantSSHUser:    "root",
		},
		{
			name: "hetzner server ID vs hostname",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "worker-fsn1-1"},
				Spec:       corev1.NodeSpec{ProviderID: "hcloud://554433"},
			}},
			cloudInstances: []*resources.Instance{{Name: "554433"}},
			wantRegular:    1,
			wantInstID:     "554433",
		},
		{
			name: "openstack linode scaleway metal with no cloud instances",
			nodes: []corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "metal-cp-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
					Spec:       corev1.NodeSpec{ProviderID: "openstack:///uuid-1111"},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "metal-node-1"},
					Spec:       corev1.NodeSpec{ProviderID: "scaleway://instance/fr-par-1/scw-2222"},
				},
			},
			cloudInstances: nil,
			wantSpecial:    1,
			wantRegular:    1,
			wantInstID:     "uuid-1111",
		},
		{
			name: "IP address fallback matching",
			nodes: []corev1.Node{{
				ObjectMeta: metav1.ObjectMeta{Name: "custom-hostname"},
				Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.99.0.7"}}},
			}},
			cloudInstances: []*resources.Instance{{Name: "inst-ip-match", PrivateAddresses: []string{"10.99.0.7"}, SSHUser: "rocky"}},
			wantRegular:    1,
			wantInstID:     "inst-ip-match",
			wantSSHUser:    "rocky",
		},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			special, regular, missing := matchNodesToInstances(g.nodes, g.cloudInstances)
			if len(special) != g.wantSpecial || len(regular) != g.wantRegular || len(missing) != g.wantMissing {
				t.Fatalf("matchNodesToInstances() = (%d special, %d regular, %d missing), want (%d, %d, %d)",
					len(special), len(regular), len(missing), g.wantSpecial, g.wantRegular, g.wantMissing)
			}
			var first registeredNodeTarget
			if len(special) > 0 {
				first = special[0]
			} else if len(regular) > 0 {
				first = regular[0]
			}
			if first.instanceID != g.wantInstID {
				t.Errorf("instanceID = %q, want %q", first.instanceID, g.wantInstID)
			}
			if first.sshUser != g.wantSSHUser {
				t.Errorf("sshUser = %q, want %q", first.sshUser, g.wantSSHUser)
			}
		})
	}
}

func TestFrameDemuxWriterSafetyAndCollisions(t *testing.T) {
	dir := t.TempDir()
	nonce := "deadbeef01020304"
	demux := newFrameDemuxWriter(dir, nonce)

	stream := strings.Join([]string{
		"__KOPS_DUMP_BEGIN_" + nonce + ":kern.log__",
		"journalctl kernel line",
		"__KOPS_DUMP_END_" + nonce + "__",
		"__KOPS_DUMP_BEGIN_" + nonce + ":kern.log__",
		"/var/log/kern.log line",
		"__KOPS_DUMP_END_" + nonce + "__",
		"__KOPS_DUMP_BEGIN_" + nonce + ":empty.log__",
		"",
		"__KOPS_DUMP_END_" + nonce + "__",
		"__KOPS_DUMP_BEGIN_" + nonce + ":../../escape.log__",
		"should not escape",
		"__KOPS_DUMP_END_" + nonce + "__",
		// Truncated mid-section (simulating timeout) with no content yet: must not create 0-byte file.
		"__KOPS_DUMP_BEGIN_" + nonce + ":timedout.log__",
	}, "\n") + "\n"

	if _, err := demux.Write([]byte(stream)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := demux.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	kern, err := os.ReadFile(filepath.Join(dir, "kern.log"))
	if err != nil || strings.TrimSpace(string(kern)) != "journalctl kernel line" {
		t.Errorf("kern.log = %q (err=%v), want journalctl kernel line", kern, err)
	}
	varLogKern, err := os.ReadFile(filepath.Join(dir, "var-log-kern.log"))
	if err != nil || strings.TrimSpace(string(varLogKern)) != "/var/log/kern.log line" {
		t.Errorf("var-log-kern.log = %q (err=%v), want /var/log/kern.log line", varLogKern, err)
	}
	for _, absent := range []string{"empty.log", "timedout.log"} {
		if _, err := os.Stat(filepath.Join(dir, absent)); !os.IsNotExist(err) {
			t.Errorf("%s should not exist; stat err = %v", absent, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(dir)), "escape.log")); !os.IsNotExist(err) {
		t.Errorf("path traversal file should not have been created")
	}
}

// TestRealSSHBastionTunnelingAndPerInstanceUser exercises sshClientFactoryImplementation
// end-to-end against real in-process golang.org/x/crypto/ssh servers (direct + bastion direct-tcpip).
func TestRealSSHBastionTunnelingAndPerInstanceUser(t *testing.T) {
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}

	startSSHServer := func(t *testing.T, expectedUser string, allowTunnel bool, execOutput string) (string, *[]string, *sync.Mutex) {
		t.Helper()
		_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		hostSigner, err := ssh.NewSignerFromKey(hostPriv)
		if err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var seenUsers []string

		cfg := &ssh.ServerConfig{
			PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
				mu.Lock()
				seenUsers = append(seenUsers, conn.User())
				mu.Unlock()
				if conn.User() != expectedUser {
					return nil, io.EOF
				}
				return &ssh.Permissions{}, nil
			},
		}
		cfg.AddHostKey(hostSigner)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(nc net.Conn) {
					defer nc.Close()
					_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
					if err != nil {
						return
					}
					go ssh.DiscardRequests(reqs)
					for newChan := range chans {
						switch newChan.ChannelType() {
						case "direct-tcpip":
							if !allowTunnel {
								_ = newChan.Reject(ssh.Prohibited, "tunnel disabled")
								continue
							}
							var payload struct {
								Host       string
								Port       uint32
								OriginAddr string
								OriginPort uint32
							}
							if err := ssh.Unmarshal(newChan.ExtraData(), &payload); err != nil {
								_ = newChan.Reject(ssh.ConnectionFailed, err.Error())
								continue
							}
							targetConn, err := net.DialTimeout("tcp", net.JoinHostPort(payload.Host, strconv.Itoa(int(payload.Port))), 2*time.Second)
							if err != nil {
								_ = newChan.Reject(ssh.ConnectionFailed, err.Error())
								continue
							}
							ch, creqs, err := newChan.Accept()
							if err != nil {
								_ = targetConn.Close()
								continue
							}
							go ssh.DiscardRequests(creqs)
							go func() {
								_, _ = io.Copy(targetConn, ch)
								_ = targetConn.Close()
							}()
							go func() {
								_, _ = io.Copy(ch, targetConn)
								_ = ch.Close()
							}()
						case "session":
							ch, creqs, err := newChan.Accept()
							if err != nil {
								continue
							}
							go func() {
								defer ch.Close()
								for req := range creqs {
									if req.Type == "exec" {
										_ = req.Reply(true, nil)
										_, _ = io.WriteString(ch, execOutput)
										var exitStatus [4]byte
										binary.BigEndian.PutUint32(exitStatus[:], 0)
										_, _ = ch.SendRequest("exit-status", false, exitStatus[:])
										return
									}
									_ = req.Reply(false, nil)
								}
							}()
						default:
							_ = newChan.Reject(ssh.UnknownChannelType, "unknown")
						}
					}
				}(conn)
			}
		}()

		return ln.Addr().String(), &seenUsers, &mu
	}

	bastionAddr, bastionUsers, bastionMu := startSSHServer(t, "ubuntu", true, "")
	targetAddr, targetUsers, targetMu := startSSHServer(t, "rocky", false, "hello-from-rocky\n")

	sshCfg := &ssh.ClientConfig{
		User:            "ubuntu",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(clientSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test connects to local ephemeral in-process SSH servers.
	}

	factory := &sshClientFactoryImplementation{
		bastion:   bastionAddr,
		sshConfig: sshCfg,
	}
	defer factory.Close()

	// Dial target through bastion using per-instance SSHUser "rocky" while bastion uses "ubuntu".
	client, err := factory.DialWithUser(t.Context(), targetAddr, "rocky", true)
	if err != nil {
		t.Fatalf("DialWithUser via bastion: %v", err)
	}
	defer client.Close()

	var stdout, stderr strings.Builder
	if err := client.ExecPiped(t.Context(), "echo test", &stdout, &stderr); err != nil {
		t.Fatalf("ExecPiped: %v", err)
	}
	if stdout.String() != "hello-from-rocky\n" {
		t.Errorf("ExecPiped stdout = %q, want %q", stdout.String(), "hello-from-rocky\n")
	}

	bastionMu.Lock()
	bUsers := append([]string(nil), (*bastionUsers)...)
	bastionMu.Unlock()
	targetMu.Lock()
	tUsers := append([]string(nil), (*targetUsers)...)
	targetMu.Unlock()

	if len(bUsers) != 1 || bUsers[0] != "ubuntu" {
		t.Errorf("bastion users = %v, want [ubuntu]", bUsers)
	}
	if len(tUsers) != 1 || tUsers[0] != "rocky" {
		t.Errorf("target users = %v, want [rocky]", tUsers)
	}
}

func TestFrameDemuxWriterPreservesGzipBinaryExact(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	for i := range 2000 {
		_, _ = fmt.Fprintf(zw, "Jan 1 00:00:%02d host kernel: line %d some text here\n", i%60, i)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	d := newFrameDemuxWriter(dir, "abcd")
	_, _ = fmt.Fprintf(d, "__KOPS_DUMP_BEGIN_abcd:kern.log.2.gz__\n")
	_, _ = d.Write(gz.Bytes())
	_, _ = fmt.Fprintf(d, "\n__KOPS_DUMP_END_abcd__\n")
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "kern.log.2.gz"))
	if err != nil {
		t.Fatalf("reading kern.log.2.gz: %v", err)
	}
	if !bytes.Equal(got, gz.Bytes()) {
		t.Fatalf("gzip file corrupted: got %d bytes, want %d bytes", len(got), gz.Len())
	}
	zr, err := gzip.NewReader(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	_ = zr.Close()

	// Binary payloads starting with 0x0a bytes must preserve leading newlines verbatim.
	d2 := newFrameDemuxWriter(dir, "ef01")
	_, _ = fmt.Fprintf(d2, "__KOPS_DUMP_BEGIN_ef01:leading.gz__\n")
	_, _ = d2.Write([]byte("\n\nAB"))
	_, _ = fmt.Fprintf(d2, "\n__KOPS_DUMP_END_ef01__\n")
	if err := d2.Close(); err != nil {
		t.Fatalf("Close leading.gz: %v", err)
	}
	gotLead, err := os.ReadFile(filepath.Join(dir, "leading.gz"))
	if err != nil {
		t.Fatalf("reading leading.gz: %v", err)
	}
	if !bytes.Equal(gotLead, []byte("\n\nAB")) {
		t.Errorf("leading.gz = %q, want %q", gotLead, "\n\nAB")
	}
}

type failingScriptSSHClient struct{}

func (failingScriptSSHClient) Close() error { return nil }
func (failingScriptSSHClient) ExecPiped(_ context.Context, _ string, _ io.Writer, _ io.Writer) error {
	return errors.New("script timed out")
}

type recordingUserSSHFactory struct {
	mu     sync.Mutex
	users  []string
	client sshClient
}

func (f *recordingUserSSHFactory) HasBastion() bool { return false }
func (f *recordingUserSSHFactory) Dial(_ context.Context, _ string, _ bool) (sshClient, error) {
	f.mu.Lock()
	f.users = append(f.users, "")
	f.mu.Unlock()
	return f.client, nil
}
func (f *recordingUserSSHFactory) DialWithUser(_ context.Context, _ string, user string, _ bool) (sshClient, error) {
	f.mu.Lock()
	f.users = append(f.users, user)
	f.mu.Unlock()
	return f.client, nil
}

func TestDumpAllNodesPartialStatusAndSSHUserPrecedence(t *testing.T) {
	dir := t.TempDir()
	factory := &recordingUserSSHFactory{client: failingScriptSSHClient{}}
	d := &logDumper{
		sshClientFactory: factory,
		artifactsDir:     dir,
		nodeDumpTimeout:  time.Minute,
	}
	// Explicit --ssh-user must take precedence over cloud-guessed Instance.SSHUser.
	d.SetExplicitSSHUser(true)

	nodes := corev1.NodeList{Items: []corev1.Node{{
		ObjectMeta: metav1.ObjectMeta{Name: "i-cp-0", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
		Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeExternalIP, Address: "203.0.113.1"}}},
	}}}
	cloudDump := &resources.Dump{Instances: []*resources.Instance{{
		Name:            "i-cp-0",
		PublicAddresses: []string{"203.0.113.1"},
		SSHUser:         "cloud-guessed-user",
	}}}

	if err := d.DumpAllNodes(t.Context(), nodes, 10, cloudDump); err != nil {
		t.Fatalf("DumpAllNodes: %v", err)
	}
	if len(factory.users) != 1 || factory.users[0] != "" {
		t.Errorf("explicit --ssh-user should keep sshUser empty (using sshConfig.User), got %v", factory.users)
	}

	// Verify dump-summary.json marks node as "partial" with the script error.
	sumBytes, err := os.ReadFile(filepath.Join(dir, DumpSummaryFileName))
	if err != nil {
		t.Fatalf("reading summary: %v", err)
	}
	var summary DumpSummary
	if err := json.Unmarshal(sumBytes, &summary); err != nil {
		t.Fatalf("unmarshaling summary: %v", err)
	}
	if len(summary.Nodes) != 1 || summary.Nodes[0].Status != "partial" || !strings.Contains(summary.Nodes[0].Error, "script timed out") {
		t.Errorf("expected node summary status=partial with error, got %+v", summary.Nodes)
	}

	// When --ssh-user is not explicit, Instance.SSHUser should be forwarded.
	factory.users = nil
	d.SetExplicitSSHUser(false)
	if err := d.DumpAllNodes(t.Context(), nodes, 10, cloudDump); err != nil {
		t.Fatalf("DumpAllNodes: %v", err)
	}
	if len(factory.users) != 1 || factory.users[0] != "cloud-guessed-user" {
		t.Errorf("unset --ssh-user should forward Instance.SSHUser, got %v", factory.users)
	}
}

func TestBastionFallbackToAgentForwardingWhenTunnelProhibited(t *testing.T) {
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var execCmds []string
	var agentFwdRequested bool

	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, _ ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				_, chans, reqs, err := ssh.NewServerConn(nc, srvCfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					switch newChan.ChannelType() {
					case "direct-tcpip":
						// Simulate AllowTcpForwarding no on the bastion.
						_ = newChan.Reject(ssh.Prohibited, "administratively prohibited")
					case "session":
						ch, creqs, err := newChan.Accept()
						if err != nil {
							continue
						}
						go func() {
							defer ch.Close()
							for req := range creqs {
								switch req.Type {
								case "auth-agent-req@openssh.com":
									mu.Lock()
									agentFwdRequested = true
									mu.Unlock()
									_ = req.Reply(true, nil)
								case "exec":
									var payload struct{ Cmd string }
									_ = ssh.Unmarshal(req.Payload, &payload)
									mu.Lock()
									execCmds = append(execCmds, payload.Cmd)
									mu.Unlock()
									_ = req.Reply(true, nil)
									_, _ = io.WriteString(ch, "proxy-ok\n")
									var exitStatus [4]byte
									binary.BigEndian.PutUint32(exitStatus[:], 0)
									_, _ = ch.SendRequest("exit-status", false, exitStatus[:])
									return
								default:
									_ = req.Reply(false, nil)
								}
							}
						}()
					default:
						_ = newChan.Reject(ssh.UnknownChannelType, "unknown")
					}
				}
			}(conn)
		}
	}()

	kr := agent.NewKeyring()
	if err := kr.Add(agent.AddedKey{PrivateKey: clientPriv}); err != nil {
		t.Fatal(err)
	}
	factory := &sshClientFactoryImplementation{
		bastion: ln.Addr().String(),
		sshConfig: &ssh.ClientConfig{
			User:            "ubuntu",
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(clientSigner)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test connects to local ephemeral in-process SSH server.
		},
		keyRing: kr,
	}
	defer factory.Close()

	client, err := factory.DialWithUser(t.Context(), "10.0.0.42", "rocky", true)
	if err != nil {
		t.Fatalf("DialWithUser fallback failed: %v", err)
	}
	defer client.Close()

	var stdout strings.Builder
	if err := client.ExecPiped(t.Context(), "echo hi", &stdout, io.Discard); err != nil {
		t.Fatalf("ExecPiped via proxy fallback: %v", err)
	}
	if stdout.String() != "proxy-ok\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "proxy-ok\n")
	}

	mu.Lock()
	defer mu.Unlock()
	if !agentFwdRequested {
		t.Errorf("expected agent forwarding request on fallback bastion connection")
	}
	if len(execCmds) != 1 || !strings.Contains(execCmds[0], "-l 'rocky'") || !strings.Contains(execCmds[0], "'10.0.0.42'") {
		t.Errorf("unexpected fallback ssh command: %v", execCmds)
	}
}

// Test-only convenience helpers kept out of production code.
func (d *logDumper) connectToNode(ctx context.Context, nodeName string, host string, useBastion bool) (*logDumperNode, error) {
	return d.connectToNodeWithUser(ctx, nodeName, host, "", useBastion)
}

func newFrameDemuxWriter(baseDir, nonce string) *frameDemuxWriter {
	d := &frameDemuxWriter{
		lineBuf:     make([]byte, 0, 1024),
		bw:          bufio.NewWriterSize(io.Discard, defaultFileBufSize),
		seenFiles:   make(map[string]struct{}, 32),
		createdDirs: make(map[string]struct{}, 4),
	}
	d.reset(baseDir, nonce)
	return d
}
