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

package gce

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type fakeUnstructuredReader struct {
	claims  []unstructured.Unstructured
	classes map[string]unstructured.Unstructured
}

func (f *fakeUnstructuredReader) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return fmt.Errorf("unexpected object type %T", obj)
	}
	switch u.GetKind() {
	case "NodeClaim":
		for i := range f.claims {
			if f.claims[i].GetName() == key.Name {
				u.Object = f.claims[i].DeepCopy().Object
				return nil
			}
		}
		return fmt.Errorf("NodeClaim %q not found", key.Name)
	case "GCENodeClass":
		c, exists := f.classes[key.Name]
		if !exists {
			return fmt.Errorf("GCENodeClass %q not found", key.Name)
		}
		u.Object = c.DeepCopy().Object
		return nil
	default:
		return fmt.Errorf("unexpected kind %q", u.GetKind())
	}
}

func (f *fakeUnstructuredReader) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	ul, ok := list.(*unstructured.UnstructuredList)
	if !ok {
		return fmt.Errorf("unexpected list type %T", list)
	}
	ul.Items = make([]unstructured.Unstructured, len(f.claims))
	for i := range f.claims {
		ul.Items[i] = *f.claims[i].DeepCopy()
	}
	return nil
}

func TestKarpenterVerifier(t *testing.T) {
	const (
		project      = "test-project"
		zone         = "us-central1-a"
		clusterName  = "cluster.example.com"
		instanceName = "kp-abc123"
		templateName = "nodes-us-central1-a-tpl"
		nodeClass    = "nodes-us-central1-a"
	)

	templateURL := "https://www.googleapis.com/compute/v1/projects/" + project + "/global/instanceTemplates/" + templateName
	providerID := "gce://" + project + "/" + zone + "/" + instanceName

	newClaim := func(name, pid, classGroup, classKind, className string, deleting bool) unstructured.Unstructured {
		obj := unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "karpenter.sh/v1",
				"kind":       "NodeClaim",
				"metadata": map[string]any{
					"name": name,
				},
				"spec": map[string]any{
					"nodeClassRef": map[string]any{
						"group": classGroup,
						"kind":  classKind,
						"name":  className,
					},
				},
				"status": map[string]any{
					"providerID": pid,
				},
			},
		}
		if deleting {
			now := metav1.Now()
			obj.SetDeletionTimestamp(&now)
			obj.SetFinalizers([]string{"karpenter.sh/termination"})
		}
		return obj
	}

	newClass := func(name, tpl string) unstructured.Unstructured {
		return unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "karpenter.kops.k8s.io/v1alpha1",
				"kind":       "GCENodeClass",
				"metadata": map[string]any{
					"name": name,
				},
				"spec": map[string]any{
					"instanceTemplate": tpl,
				},
			},
		}
	}

	var templateGets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/projects/"+project+"/global/instanceTemplates/"+templateName {
			templateGets.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(&compute.InstanceTemplate{
				Name: templateName,
				Properties: &compute.InstanceProperties{
					Metadata: &compute.Metadata{
						Items: []*compute.MetadataItems{
							{Key: "cluster-name", Value: new(clusterName)},
							{Key: "kops-k8s-io-instance-group-name", Value: new("nodes-us-central1-a")},
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	computeService, err := compute.NewService(context.Background(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("building compute client: %v", err)
	}

	validInstance := func() *compute.Instance {
		return &compute.Instance{
			Name: instanceName,
			Zone: "https://www.googleapis.com/compute/v1/projects/" + project + "/zones/" + zone,
			Labels: map[string]string{
				gceLabelNameKubernetesCluster: SafeClusterName(clusterName),
			},
		}
	}

	tests := []struct {
		name          string
		instance      *compute.Instance
		reader        *fakeUnstructuredReader
		requireActive bool
		wantErr       string
	}{
		{
			name:     "valid active NodeClaim returns instance template",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				claims:  []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, false)},
				classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
			},
			requireActive: true,
		},
		{
			name: "wrong cluster label is rejected",
			instance: &compute.Instance{
				Name: instanceName,
				Zone: "https://www.googleapis.com/compute/v1/projects/" + project + "/zones/" + zone,
				Labels: map[string]string{
					gceLabelNameKubernetesCluster: "other-cluster",
				},
			},
			reader: &fakeUnstructuredReader{
				claims:  []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, false)},
				classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
			},
			requireActive: true,
			wantErr:       "cluster label",
		},
		{
			name:     "missing NodeClaim is rejected",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
			},
			requireActive: true,
			wantErr:       "no Karpenter NodeClaim found",
		},
		{
			name:     "deleting NodeClaim is rejected when requireActive is true",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				claims:  []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, true)},
				classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
			},
			requireActive: true,
			wantErr:       "is being deleted",
		},
		{
			name:     "deleting NodeClaim is allowed when requireActive is false",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				claims:  []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, true)},
				classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
			},
			requireActive: false,
		},
		{
			name:     "wrong nodeClassRef kind is rejected",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				claims: []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.k8s.aws", "EC2NodeClass", nodeClass, false)},
			},
			requireActive: true,
			wantErr:       "is not a GCENodeClass",
		},
		{
			name:     "cross-project instanceTemplate is rejected",
			instance: validInstance(),
			reader: &fakeUnstructuredReader{
				claims: []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, false)},
				classes: map[string]unstructured.Unstructured{
					nodeClass: newClass(nodeClass, "https://www.googleapis.com/compute/v1/projects/other-project/global/instanceTemplates/"+templateName),
				},
			},
			requireActive: true,
			wantErr:       "does not match cluster project",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := NewKarpenterVerifier(tc.reader, computeService, project, clusterName)
			tpl, err := v.GetInstanceTemplateForNode(context.Background(), tc.instance, tc.requireActive)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tpl.Name != templateName {
				t.Fatalf("expected template %q, got %q", templateName, tpl.Name)
			}
		})
	}

	t.Run("caches fetched instance template", func(t *testing.T) {
		templateGets.Store(0)
		reader := &fakeUnstructuredReader{
			claims:  []unstructured.Unstructured{newClaim("claim-1", providerID, "karpenter.kops.k8s.io", "GCENodeClass", nodeClass, false)},
			classes: map[string]unstructured.Unstructured{nodeClass: newClass(nodeClass, templateURL)},
		}
		v := NewKarpenterVerifier(reader, computeService, project, clusterName)
		for range 2 {
			if _, err := v.GetInstanceTemplateForNode(context.Background(), validInstance(), true); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if got := templateGets.Load(); got != 1 {
			t.Fatalf("expected 1 compute InstanceTemplates.Get call, got %d", got)
		}
	})
}
