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

// allocatableEvictionSignals are the eviction signals whose hard thresholds the kubelet and
// Karpenter subtract from the node capacity to compute the allocatable capacity.
var allocatableEvictionSignals = []string{"memory.available", "nodefs.available"}

// AllocatableEvictionThresholds parses a "signal<value,signal<value" list and returns the
// thresholds that reduce the allocatable capacity. A signal that the list omits is 0%, because the
// kubelet reserves nothing for it. An empty list returns nil, as the kubelet uses its defaults.
func AllocatableEvictionThresholds(evictionHard string) (map[string]string, error) {
	thresholds, err := ParseKeyValueList(evictionHard, "<")
	if err != nil || thresholds == nil {
		return nil, err
	}
	result := make(map[string]string, len(allocatableEvictionSignals))
	for _, signal := range allocatableEvictionSignals {
		if value, found := thresholds[signal]; found {
			result[signal] = value
		} else {
			result[signal] = "0%"
		}
	}
	return result, nil
}
