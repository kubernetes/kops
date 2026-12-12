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

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/smithy-go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/client/clientset_generated/clientset/typed/kops/internalversion"
	"k8s.io/kops/pkg/client/simple"
	"k8s.io/kops/pkg/commands/commandutils"
	"k8s.io/kops/pkg/dump"
	"k8s.io/kops/pkg/resources"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
	"sigs.k8s.io/yaml"
)

type dumpFactory struct {
	commandutils.Factory
	client simple.Clientset
}

func (f dumpFactory) KopsClient() (simple.Clientset, error) { return f.client, nil }

type dumpClient struct {
	simple.Clientset
	metal bool
}

func (c dumpClient) GetCluster(ctx context.Context, name string) (*kops.Cluster, error) {
	cluster := &kops.Cluster{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if c.metal {
		cluster.Labels = map[string]string{kops.AlphaLabelCloudProvider: "metal"}
	}
	return cluster, nil
}

func (dumpClient) InstanceGroupsFor(*kops.Cluster) internalversion.InstanceGroupInterface {
	return dumpGroups{}
}

type dumpGroups struct {
	internalversion.InstanceGroupInterface
}

func (dumpGroups) List(context.Context, metav1.ListOptions) (*kops.InstanceGroupList, error) {
	return &kops.InstanceGroupList{
		Items: []kops.InstanceGroup{
			{ObjectMeta: metav1.ObjectMeta{Name: "workers"}},
		},
	}, nil
}

func TestRunToolboxDumpPartial(t *testing.T) {
	tests := []struct {
		name        string
		keyError    string
		invalidKey  bool
		brokenCloud bool
		brokenAPI   bool
	}{
		{name: "missing key", keyError: "reading private key"},
		{name: "invalid key", keyError: "parsing private key", invalidKey: true},
		{name: "cloud unavailable", keyError: "reading private key", brokenCloud: true},
		{name: "API unavailable", keyError: "reading private key", brokenAPI: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			dir := t.TempDir()
			var nodeLists, podLists atomic.Int32
			logStarted := make(chan struct{})
			resourceStarted := make(chan struct{})

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.brokenAPI {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				switch r.URL.Path {
				case "/api":
					_, _ = io.WriteString(w, `{"versions":["v1"]}`)
				case "/apis":
					_, _ = io.WriteString(w, `{"groups":[]}`)
				case "/api/v1":
					_, _ = io.WriteString(w, `{"groupVersion":"v1","resources":[{"name":"nodes","verbs":["list"]},{"name":"namespaces","verbs":["list"]},{"name":"pods","namespaced":true,"verbs":["list"]}]}`)
				case "/api/v1/nodes":
					nodeLists.Add(1)
					_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"NodeList","items":[{"metadata":{"name":"vm"}}]}`)
				case "/api/v1/namespaces":
					close(resourceStarted)
					select {
					case <-logStarted:
					case <-ctx.Done():
						return
					}
					_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"NamespaceList","items":[{"metadata":{"name":"system"}}]}`)
				case "/api/v1/pods":
					podLists.Add(1)
					_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"namespace":"system","name":"p"},"spec":{"containers":[{"name":"app"}]},"status":{"phase":"Pending","containerStatuses":[{"name":"app","restartCount":0}]}}]}`)
				case "/api/v1/namespaces/system/pods/p/log":
					close(logStarted)
					select {
					case <-resourceStarted:
					case <-ctx.Done():
						return
					}
					_, _ = io.WriteString(w, "ready\n")
				default:
					t.Errorf("unexpected API request: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			kubeconfigPath := filepath.Join(dir, "kubeconfig")
			kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: user
current-context: test
users:
- name: user
  user: {}
`, srv.URL)
			if err := os.WriteFile(kubeconfigPath, []byte(kubeconfig), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KUBECONFIG", kubeconfigPath)

			var opts ToolboxDumpOptions
			opts.InitDefaults()
			opts.ClusterName = "test"
			opts.K8sResources = true
			opts.Dir = filepath.Join(dir, "artifacts")
			opts.PrivateKey = filepath.Join(dir, "key")
			if tc.invalidKey {
				if err := os.WriteFile(opts.PrivateKey, []byte("not a key"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var stdout bytes.Buffer
			err := RunToolboxDump(ctx, dumpFactory{client: dumpClient{metal: !tc.brokenCloud}}, &stdout, &opts)
			if err == nil || !strings.Contains(err.Error(), tc.keyError) || ctx.Err() != nil {
				t.Fatalf("RunToolboxDump() = %v (ctx=%v), want error containing %q", err, ctx.Err(), tc.keyError)
			}

			data, err := os.ReadFile(filepath.Join(opts.Dir, dump.SummaryFileName))
			if err != nil || !json.Valid(data) || !bytes.Contains(data, []byte(tc.keyError)) {
				t.Fatalf("summary %s invalid or missing %q: err=%v\n%s", dump.SummaryFileName, tc.keyError, err, data)
			}
			if !tc.brokenCloud {
				if _, err := os.Stat(filepath.Join(opts.Dir, dump.CloudInstanceGroupsFileName)); err != nil {
					t.Fatalf("missing %s: %v", dump.CloudInstanceGroupsFileName, err)
				}
				if stdout.Len() == 0 {
					t.Fatal("expected cloud inventory on stdout")
				}
			}
			if !tc.brokenAPI {
				if nodeLists.Load() != 1 || podLists.Load() != 1 {
					t.Fatalf("API list counts: nodes=%d pods=%d, want 1 each", nodeLists.Load(), podLists.Load())
				}
				wantFiles := []string{
					"cluster-info/nodes.yaml",
					"cluster-info/namespaces.yaml",
					"cluster-info/system/pods.yaml",
					"cluster-info/system/p/app.log",
				}
				for _, rel := range wantFiles {
					if content, err := os.ReadFile(filepath.Join(opts.Dir, rel)); err != nil || len(content) == 0 {
						t.Errorf("missing or empty %s: err=%v", rel, err)
					}
				}
			} else if !bytes.Contains(data, []byte("listing nodes")) {
				t.Errorf("summary missing API failure:\n%s", data)
			}
		})
	}
}

func TestToolboxDumpCloudOnly(t *testing.T) {
	for _, format := range []string{OutputYaml, OutputJSON} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			opts := &ToolboxDumpOptions{
				Output:         format,
				ClusterName:    "test",
				CloudResources: true,
				PrivateKey:     "absent",
			}
			if err := RunToolboxDump(t.Context(), dumpFactory{client: dumpClient{metal: true}}, &out, opts); err != nil {
				t.Fatalf("RunToolboxDump() unexpected error: %v", err)
			}
			if got := strings.TrimSpace(out.String()); got != "{}" {
				t.Fatalf("cloud-only output = %q, want {}", got)
			}

			out.Reset()
			inventory := &resources.Dump{
				Instances: []*resources.Instance{
					{Name: "vm", SSHUser: "admin", PublicAddresses: []string{"203.0.113.1"}},
				},
			}
			if err := writeCloudDump(&out, format, inventory); err != nil {
				t.Fatalf("writeCloudDump() unexpected error: %v", err)
			}
			var got resources.Dump
			if err := yaml.Unmarshal(out.Bytes(), &got); err != nil || len(got.Instances) != 1 || got.Instances[0].SSHUser != "admin" {
				t.Fatalf("unmarshaled dump = %+v (err=%v), want 1 instance with SSHUser=admin", got, err)
			}
		})
	}
}

// fakeEC2 answers GetConsoleOutput, optionally rejecting requests for the latest output.
type fakeEC2 struct {
	output      *string
	latestErr   error
	snapshotErr error

	latestRequests   int
	snapshotRequests int
	instanceIDs      []string
}

func (f *fakeEC2) GetConsoleOutput(ctx context.Context, params *ec2.GetConsoleOutputInput, optFns ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error) {
	f.instanceIDs = append(f.instanceIDs, aws.ToString(params.InstanceId))
	if aws.ToBool(params.Latest) {
		f.latestRequests++
		if f.latestErr != nil {
			return nil, f.latestErr
		}
	} else {
		f.snapshotRequests++
		if f.snapshotErr != nil {
			return nil, f.snapshotErr
		}
	}
	return &ec2.GetConsoleOutputOutput{InstanceId: params.InstanceId, Output: f.output}, nil
}

func TestGetEC2ConsoleOutput(t *testing.T) {
	const instanceID = "i-0123"
	encoded := aws.String(base64.StdEncoding.EncodeToString([]byte("[    0.000000] Booting Linux\n")))
	unsupported := &smithy.GenericAPIError{Code: "UnsupportedOperation", Message: "latest output is not supported"}

	grid := []struct {
		name                 string
		ec2                  *fakeEC2
		want                 string
		wantErr              bool
		wantErrCode          string
		wantLatestRequests   int
		wantSnapshotRequests int
	}{
		{
			name:               "latest output",
			ec2:                &fakeEC2{output: encoded},
			want:               "[    0.000000] Booting Linux\n",
			wantLatestRequests: 1,
		},
		{
			name:               "nothing captured yet",
			ec2:                &fakeEC2{},
			wantLatestRequests: 1,
		},
		{
			name:                 "latest unsupported falls back to snapshot",
			ec2:                  &fakeEC2{output: encoded, latestErr: unsupported},
			want:                 "[    0.000000] Booting Linux\n",
			wantLatestRequests:   1,
			wantSnapshotRequests: 1,
		},
		{
			name:                 "snapshot fallback also fails",
			ec2:                  &fakeEC2{latestErr: unsupported, snapshotErr: &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound"}},
			wantErr:              true,
			wantErrCode:          "InvalidInstanceID.NotFound",
			wantLatestRequests:   1,
			wantSnapshotRequests: 1,
		},
		{
			name:               "other API errors are not retried",
			ec2:                &fakeEC2{latestErr: &smithy.GenericAPIError{Code: "UnauthorizedOperation"}},
			wantErr:            true,
			wantErrCode:        "UnauthorizedOperation",
			wantLatestRequests: 1,
		},
		{
			name:               "non-API error is not retried",
			ec2:                &fakeEC2{latestErr: errors.New("connection reset")},
			wantErr:            true,
			wantLatestRequests: 1,
		},
		{
			name:               "invalid base64",
			ec2:                &fakeEC2{output: aws.String("not base64!")},
			wantErr:            true,
			wantLatestRequests: 1,
		},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			got, err := getEC2ConsoleOutput(t.Context(), g.ec2, instanceID)
			if (err != nil) != g.wantErr {
				t.Errorf("getEC2ConsoleOutput(ctx, fake, %q) error = %v, wantErr %t", instanceID, err, g.wantErr)
			}
			if code := awsup.AWSErrorCode(err); g.wantErrCode != "" && code != g.wantErrCode {
				t.Errorf("getEC2ConsoleOutput(ctx, fake, %q) error code = %q, want %q (err = %v)", instanceID, code, g.wantErrCode, err)
			}
			if string(got) != g.want {
				t.Errorf("getEC2ConsoleOutput(ctx, fake, %q) = %q, want %q", instanceID, got, g.want)
			}
			if g.ec2.latestRequests != g.wantLatestRequests || g.ec2.snapshotRequests != g.wantSnapshotRequests {
				t.Errorf("getEC2ConsoleOutput(ctx, fake, %q) made %d latest and %d snapshot requests, want %d and %d",
					instanceID, g.ec2.latestRequests, g.ec2.snapshotRequests, g.wantLatestRequests, g.wantSnapshotRequests)
			}
			for _, id := range g.ec2.instanceIDs {
				if id != instanceID {
					t.Errorf("getEC2ConsoleOutput(ctx, fake, %q) sent InstanceId %q", instanceID, id)
				}
			}
		})
	}
}
