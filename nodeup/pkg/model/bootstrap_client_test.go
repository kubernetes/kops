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

package model

import (
	"reflect"
	"testing"

	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/kopscontrollerclient"
	"k8s.io/kops/upup/pkg/fi"
)

type stubAuthenticator struct{}

func (stubAuthenticator) CreateToken([]byte) (string, error) {
	return "token", nil
}

func TestBuildBootstrapClient_UsesConfigServerWhenSet(t *testing.T) {
	b := BootstrapClientBuilder{
		NodeupModelContext: &NodeupModelContext{
			BootConfig: &nodeup.BootConfig{
				ConfigServer: &nodeup.ConfigServerOptions{
					Servers:        []string{"https://10.0.1.2:3988/", "https://[fd00::2]:3988/"},
					TLSServerName:  "kops-controller.internal.example.k8s.local",
					CACertificates: "config-server-ca-pem",
				},
			},
			NodeupConfig: &nodeup.Config{
				ClusterName: "example.k8s.local",
				CAs:         map[string]string{fi.CertificateIDCA: "ca-pem"},
			},
		},
	}

	client, servers := b.buildBootstrapClient(stubAuthenticator{})
	wantServers := []string{"https://10.0.1.2:3988/", "https://[fd00::2]:3988/"}
	if !reflect.DeepEqual(servers, wantServers) {
		t.Fatalf("servers = %v, want %v", servers, wantServers)
	}
	if got, want := string(client.CAs), "config-server-ca-pem"; got != want {
		t.Fatalf("client.CAs = %q, want %q", got, want)
	}
	if got, want := client.Backoff, kopscontrollerclient.PerServerBackoff; got != want {
		t.Fatalf("client.Backoff = %+v, want %+v", got, want)
	}

	b.BootConfig.ConfigServer.CACertificates = ""
	client, _ = b.buildBootstrapClient(stubAuthenticator{})
	if got, want := string(client.CAs), "ca-pem"; got != want {
		t.Fatalf("with no config server CA, client.CAs = %q, want %q", got, want)
	}
}

func TestBuildBootstrapClient_FallsBackToDNSName(t *testing.T) {
	b := BootstrapClientBuilder{
		NodeupModelContext: &NodeupModelContext{
			NodeupConfig: &nodeup.Config{
				ClusterName: "example.k8s.local",
				CAs:         map[string]string{fi.CertificateIDCA: "ca-pem"},
			},
		},
	}

	client, servers := b.buildBootstrapClient(stubAuthenticator{})
	if len(servers) != 0 {
		t.Fatalf("servers = %v, want empty", servers)
	}
	wantURL := "https://kops-controller.internal.example.k8s.local:3988/"
	if got := client.BaseURL.String(); got != wantURL {
		t.Fatalf("client.BaseURL = %q, want %q", got, wantURL)
	}
}
