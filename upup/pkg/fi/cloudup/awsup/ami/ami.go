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

// Package ami interprets AMI owners and names without loading the AWS cloud implementation.
package ami

const (
	OwnerAmazonLinux2023 = "137112412989"
	OwnerDebian          = "136693071363"
	OwnerFlatcar         = "075585003325"
	OwnerRedhat          = "309956199498"
	OwnerUbuntu          = "099720109477"
	OwnerRockyLinux      = "792107900819"
)

// ResolveOwnerAlias maps a well-known image owner alias (e.g. "ubuntu") to its
// AWS account ID. Unrecognized owners are returned unchanged.
func ResolveOwnerAlias(owner string) string {
	switch owner {
	case "amazon", "amazon.com":
		return OwnerAmazonLinux2023
	case "debian", "debian11":
		return OwnerDebian
	case "flatcar":
		return OwnerFlatcar
	case "redhat", "redhat.com":
		return OwnerRedhat
	case "ubuntu":
		return OwnerUbuntu
	case "rocky", "rockylinux":
		return OwnerRockyLinux
	}
	return owner
}
