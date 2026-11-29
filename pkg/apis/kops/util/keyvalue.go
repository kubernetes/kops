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
	"fmt"
	"strings"
)

// ParseKeyValueList parses a comma-separated list of key/value pairs separated by sep, for example
// "memory.available<100Mi" with sep "<". An empty input returns (nil, nil), so that callers can
// leave the corresponding kubelet configuration field unset.
func ParseKeyValueList(in string, sep string) (map[string]string, error) {
	if in == "" {
		return nil, nil
	}
	result := make(map[string]string, strings.Count(in, ",")+1)
	for kv := range strings.SplitSeq(in, ",") {
		k, v, ok := strings.Cut(kv, sep)
		if !ok {
			return nil, fmt.Errorf("invalid key/value pair %q (expected separator %q)", kv, sep)
		}
		result[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return result, nil
}
