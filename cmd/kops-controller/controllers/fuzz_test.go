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

package controllers

import "testing"

func FuzzParseProviderID(f *testing.F) {
	f.Add("")
	f.Add("aws:///eu-central-1a/i-07577a7bcf3e576f2")
	f.Add("aws://broken")
	f.Add("gce://example-project-id/us-west2-a/instance-id")
	f.Add("gce://proj/onlyone")
	f.Add("://bad-url")

	f.Fuzz(func(t *testing.T, input string) {
		_, _ = parseAWSProviderID(input)
		_, _, _, _ = parseGCEProviderID(input)
	})
}
