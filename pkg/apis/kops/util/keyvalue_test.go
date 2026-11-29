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

package util

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseKeyValueList(t *testing.T) {
	tests := []struct {
		name            string
		in              string
		sep             string
		want            map[string]string
		wantErrContains string
	}{
		{name: "empty input returns nil map", in: "", sep: "<", want: nil},
		{name: "less-than separator", in: "memory.available<100Mi,nodefs.available<10%", sep: "<", want: map[string]string{"memory.available": "100Mi", "nodefs.available": "10%"}},
		{name: "equals separator", in: "memory.available=30s", sep: "=", want: map[string]string{"memory.available": "30s"}},
		{name: "trims whitespace around keys and values", in: " memory.available = 100Mi ", sep: "=", want: map[string]string{"memory.available": "100Mi"}},
		{name: "last value wins for a repeated key", in: "memory.available<100Mi,memory.available<200Mi", sep: "<", want: map[string]string{"memory.available": "200Mi"}},
		{name: "empty value is kept", in: "memory.available<", sep: "<", want: map[string]string{"memory.available": ""}},
		{name: "missing separator returns error", in: "memory.available", sep: "<", wantErrContains: "expected separator"},
		{name: "trailing comma returns error", in: "memory.available<100Mi,", sep: "<", wantErrContains: "expected separator"},
		{name: "wrong separator returns error", in: "memory.available>100Mi", sep: "<", wantErrContains: "expected separator"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseKeyValueList(tc.in, tc.sep)
			if tc.wantErrContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Fatalf("ParseKeyValueList(%q, %q) error = %v, want error containing %q", tc.in, tc.sep, err, tc.wantErrContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseKeyValueList(%q, %q) unexpected error: %v", tc.in, tc.sep, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseKeyValueList(%q, %q) = %v, want %v", tc.in, tc.sep, got, tc.want)
			}
		})
	}
}
