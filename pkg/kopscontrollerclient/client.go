/*
Copyright 2020 The Kubernetes Authors.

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
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/dns"
	"k8s.io/kops/upup/pkg/fi"
)

type Client struct {
	// Authenticator generates authentication credentials for requests.
	Authenticator bootstrap.Authenticator
	// CAs are the CA certificates for kops-controller.
	CAs []byte

	// BaseURL is the base URL for the server
	BaseURL url.URL

	// Backoff controls how long a single Query keeps retrying BaseURL before giving up.
	// If unset, DefaultBackoff is used. Bootstrap callers can use PerServerBackoff
	// so one unreachable server does not consume their entire retry budget.
	Backoff wait.Backoff

	httpClient *http.Client
	// onConflict is invoked on HTTP 409 Conflict responses; defaults to os.Exit(0).
	onConflict func()
}

// DefaultBackoff is the retry behaviour of a Query whose caller has not set Client.Backoff.
// The interval is capped so a control plane that takes a long time to become reachable does not
// push the next attempt tens of minutes out. Without a cap, doubling from 1s reaches a 17
// minute wait by attempt 11, so a node that has been failing for 17 minutes then sits idle
// for another 17 even once kops-controller is serving.
var DefaultBackoff = wait.Backoff{
	Duration: 1 * time.Second,
	Factor:   2,
	Jitter:   0.5,
	Cap:      30 * time.Second,
	Steps:    100,
}

// PerServerBackoff limits retries against one endpoint so bootstrap callers
// can move on to the next server without spending their entire retry budget.
var PerServerBackoff = wait.Backoff{
	Duration: 1 * time.Second,
	Factor:   2,
	Jitter:   0.5,
	Cap:      15 * time.Second,
	Steps:    8,
}

func New(authenticator bootstrap.Authenticator, cas []byte, baseURL url.URL) *Client {
	return NewWithTLSServerName(authenticator, cas, baseURL, "")
}

func NewWithTLSServerName(authenticator bootstrap.Authenticator, cas []byte, baseURL url.URL, tlsServerName string) *Client {
	client := &Client{
		Authenticator: authenticator,
		CAs:           cas,
		BaseURL:       baseURL,
	}

	certPool := x509.NewCertPool()
	certPool.AppendCertsFromPEM(cas)
	tlsConfig := &tls.Config{
		RootCAs:    certPool,
		MinVersion: tls.VersionTLS12,
	}
	if tlsServerName != "" {
		tlsConfig.ServerName = tlsServerName
	}
	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
	}
	client.httpClient = &http.Client{
		Timeout:   time.Duration(15) * time.Second,
		Transport: transport,
	}

	return client
}

func (b *Client) Query(ctx context.Context, req any, resp any) error {
	// Sanity-check DNS to provide clearer diagnostic messages.
	if ips, err := net.LookupIP(b.BaseURL.Hostname()); err != nil {
		if dnsErr, ok := err.(*net.DNSError); ok && dnsErr.IsNotFound {
			return fi.NewTryAgainLaterError(fmt.Sprintf("kops-controller DNS not setup yet (not found: %v)", dnsErr))
		}
		return err
	} else if len(ips) == 1 && (ips[0].String() == dns.PlaceholderIP || ips[0].String() == dns.PlaceholderIPv6) {
		return fi.NewTryAgainLaterError(fmt.Sprintf("kops-controller DNS not setup yet (placeholder IP found: %v)", ips))
	}

	reqBytes, err := json.Marshal(req)
	if err != nil {
		return err
	}

	bootstrapURL := b.BaseURL
	bootstrapURL.Path = path.Join(bootstrapURL.Path, "/bootstrap")

	backoff := b.Backoff
	if backoff.Steps == 0 {
		backoff = DefaultBackoff
	}

	maxCap := backoff.Cap
	if maxCap <= 0 {
		maxCap = defaultMaxRetryAfter
	}

	var response *http.Response
	duration := backoff.Duration
	overloadStreak := 0
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		var lastErr error
		var sleepDuration time.Duration
		var customSleep bool

		httpReq, reqErr := http.NewRequestWithContext(ctx, "POST", bootstrapURL.String(), bytes.NewReader(reqBytes))
		if reqErr != nil {
			lastErr = reqErr
			overloadStreak = 0
		} else {
			httpReq.Header.Set("Content-Type", "application/json")
			token, tokenErr := b.Authenticator.CreateToken(reqBytes)
			if tokenErr != nil {
				lastErr = tokenErr
				overloadStreak = 0
			} else {
				httpReq.Header.Set("Authorization", token)
				resp, doErr := b.httpClient.Do(httpReq)
				if doErr != nil {
					if ctx.Err() != nil {
						return fmt.Errorf("request to kops-controller failed: %w", doErr)
					}
					lastErr = fmt.Errorf("request to kops-controller failed: %w", doErr)
					overloadStreak = 0
				} else if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
					detail := readResponseDetail(resp.Body)
					if resp.Body != nil {
						resp.Body.Close()
					}
					overloadStreak++
					lastErr = fmt.Errorf("kops-controller returned status code %d: %s", resp.StatusCode, detail)
					if retryAfter, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now(), maxCap); ok {
						sleepDuration = wait.Jitter(retryAfter, retryAfterJitterFactor)
					} else {
						sleepDuration = duration
						if backoff.Jitter > 0.0 {
							sleepDuration = wait.Jitter(duration, backoff.Jitter)
						}
					}
					// Apply RetryGuard-style suppression during sustained overload.
					if overloadStreak >= sustainedOverloadThreshold {
						sleepDuration *= sustainedOverloadMultiplier
						if sleepDuration > maxCap {
							sleepDuration = maxCap
						}
					}
					customSleep = true
				} else {
					response = resp
					break
				}
			}
		}

		if attempt >= backoff.Steps {
			klog.V(2).Infof("hit maximum retries %d with error %v", attempt, lastErr)
			return lastErr
		}

		klog.V(2).Infof("retrying after error %v", lastErr)
		if !customSleep {
			sleepDuration = duration
			if backoff.Jitter > 0.0 {
				sleepDuration = wait.Jitter(duration, backoff.Jitter)
			}
		}
		duration = nextBackoffDuration(duration, backoff)

		if err := sleepWithContext(ctx, sleepDuration); err != nil {
			return err
		}
	}

	// if we receive StatusConflict it means that we should exit gracefully
	if response.StatusCode == http.StatusConflict {
		klog.Infof("kops-controller returned status code %d", response.StatusCode)
		if response.Body != nil {
			response.Body.Close()
		}
		if b.onConflict != nil {
			b.onConflict()
			return fmt.Errorf("kops-controller returned status code %d", response.StatusCode)
		}
		os.Exit(0)
	}

	if response.Body != nil {
		defer response.Body.Close()
	}

	if response.StatusCode != http.StatusOK {
		detail := readResponseDetail(response.Body)
		return fmt.Errorf("kops-controller returned status code %d: %s", response.StatusCode, detail)
	}

	return json.NewDecoder(response.Body).Decode(resp)
}

const (
	minRetryAfter               = 100 * time.Millisecond
	defaultMaxRetryAfter        = 60 * time.Second
	retryAfterJitterFactor      = 0.25
	sustainedOverloadThreshold  = 2
	sustainedOverloadMultiplier = 2
)

func parseRetryAfter(header string, now time.Time, maxCap time.Duration) (time.Duration, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}

	var d time.Duration
	if secs, err := strconv.ParseInt(header, 10, 64); err == nil {
		if secs <= 0 {
			d = minRetryAfter
		} else if maxSecs := int64(maxCap / time.Second); maxSecs > 0 && secs > maxSecs {
			d = maxCap
		} else {
			d = time.Duration(secs) * time.Second
		}
	} else if t, err := http.ParseTime(header); err == nil {
		d = t.Sub(now)
	} else {
		return 0, false
	}

	if d < minRetryAfter {
		d = minRetryAfter
	}
	if d > maxCap {
		d = maxCap
	}
	return d, true
}

func nextBackoffDuration(duration time.Duration, backoff wait.Backoff) time.Duration {
	if backoff.Factor <= 0 {
		return duration
	}
	next := time.Duration(float64(duration) * backoff.Factor)
	if backoff.Cap > 0 && next > backoff.Cap {
		return backoff.Cap
	}
	return next
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func readResponseDetail(body io.Reader) string {
	if body == nil {
		return ""
	}
	scanner := bufio.NewScanner(body)
	if scanner.Scan() {
		return scanner.Text()
	}
	return ""
}

func (b *Client) Close() {
	if b.httpClient != nil {
		b.httpClient.CloseIdleConnections()
	}
}
