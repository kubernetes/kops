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

package gce

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
)

func TestForwardingRulePatchSendsGlobalAccess(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(strconv.FormatBool(allow), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const path = "/projects/test-project/regions/us-test1/forwardingRules/api"
				if r.Method != http.MethodPatch || r.URL.Path != path {
					t.Errorf("request = %s %s, want PATCH %s", r.Method, r.URL.Path, path)
				}
				var patch map[string]bool
				if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
					t.Errorf("decoding patch: %v", err)
				}
				if got, ok := patch["allowGlobalAccess"]; len(patch) != 1 || !ok || got != allow {
					t.Errorf("patch = %v, want only allowGlobalAccess: %t", patch, allow)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"status":"DONE"}`)
			}))
			defer server.Close()

			service, err := compute.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			client := &forwardingRuleClientImpl{srv: service.ForwardingRules}
			op, err := client.SetAllowGlobalAccess(t.Context(), "test-project", "us-test1", "api", allow)
			if err != nil {
				t.Fatal(err)
			}
			if op == nil || op.Status != "DONE" {
				t.Fatalf("expected completed patch operation, got %+v", op)
			}
		})
	}
}
