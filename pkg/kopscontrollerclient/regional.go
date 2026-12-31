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

package kopscontrollerclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
)

// RegionalBootstrapEndpoint matches kops-controller's GET /bootstrap/endpoint response.
type RegionalBootstrapEndpoint struct {
	Region   string `json:"Region"`
	Address  string `json:"Address"`
	Priority int    `json:"Priority"`
	Healthy  bool   `json:"Healthy"`
}

// ResolveRegionalBaseURL queries kops-controller's /bootstrap/endpoint?region=<localRegion>
// and returns the preferred regional base URL, falling back to c.BaseURL if the endpoint
// is unavailable or unconfigured.
func (c *Client) ResolveRegionalBaseURL(ctx context.Context, localRegion string) url.URL {
	if localRegion == "" {
		return c.BaseURL
	}
	u := c.BaseURL
	u.Path = path.Join(u.Path, "/bootstrap/endpoint")
	q := u.Query()
	q.Set("region", localRegion)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return c.BaseURL
	}
	if c.Authenticator != nil {
		if token, err := c.Authenticator.CreateToken(nil); err == nil && token != "" {
			req.Header.Set("Authorization", token)
		}
	}
	hc := c.httpClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return c.BaseURL
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return c.BaseURL
	}
	var ep RegionalBootstrapEndpoint
	if err := json.NewDecoder(resp.Body).Decode(&ep); err != nil || ep.Address == "" {
		return c.BaseURL
	}
	resolved := c.BaseURL
	resolved.Host = ep.Address
	resolved.Path = ""
	resolved.RawQuery = ""
	if resolved.Scheme == "" {
		resolved.Scheme = "https"
	}
	return resolved
}

// String formats RegionalBootstrapEndpoint for logging.
func (e RegionalBootstrapEndpoint) String() string {
	return fmt.Sprintf("%s (%s)", e.Address, e.Region)
}
