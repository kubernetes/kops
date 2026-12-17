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

package ami

import "testing"

func TestResolveOwnerAlias(t *testing.T) {
	for alias, want := range map[string]string{
		"amazon.com":   "137112412989",
		"debian11":     "136693071363",
		"flatcar":      "075585003325",
		"redhat.com":   "309956199498",
		"ubuntu":       "099720109477",
		"rockylinux":   "792107900819",
		"123456789012": "123456789012",
		"custom":       "custom",
	} {
		if got := ResolveOwnerAlias(alias); got != want {
			t.Errorf("ResolveOwnerAlias(%q) = %q, want %q", alias, got, want)
		}
	}
}
