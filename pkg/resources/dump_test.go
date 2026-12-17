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

package resources

import (
	"context"
	"errors"
	"testing"
)

func TestBuildDumpPartial(t *testing.T) {
	denied := errors.New("access denied")
	trackers := map[string]*Resource{
		"missing": nil,
		"failed": {
			Dumper: func(*DumpOperation, *Resource) error {
				return denied
			},
		},
		"good": {
			Dumper: func(op *DumpOperation, _ *Resource) error {
				op.Dump.Instances = append(op.Dump.Instances, &Instance{Name: "b"}, &Instance{Name: "a"})
				return nil
			},
		},
	}

	d, err := BuildDump(t.Context(), nil, trackers)
	if !errors.Is(err, denied) {
		t.Fatalf("BuildDump() err = %v, want %v", err, denied)
	}
	if d == nil || len(d.Instances) != 2 || d.Instances[0].Name != "a" || d.Instances[1].Name != "b" {
		t.Fatalf("BuildDump() instances = %+v, want sorted [a, b]", d)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d, err = BuildDump(ctx, nil, trackers)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("BuildDump(canceled) err = %v, want context.Canceled", err)
	}
	if len(d.Instances) != 0 {
		t.Fatalf("BuildDump(canceled) instances = %+v, want empty", d.Instances)
	}
}
