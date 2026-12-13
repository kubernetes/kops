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

package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	// BootstrapRequestsTotal counts /bootstrap HTTP requests by outcome and status code class.
	BootstrapRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "bootstrap_requests_total",
			Help:      "Total number of /bootstrap requests handled, labeled by status code and outcome.",
		},
		[]string{"status", "outcome"},
	)

	// BootstrapDurationSeconds observes /bootstrap end-to-end latency.
	BootstrapDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "kops_controller",
			Name:      "bootstrap_duration_seconds",
			Help:      "Latency of /bootstrap requests in seconds.",
			Buckets:   prometheus.DefBuckets,
		},
		[]string{"outcome"},
	)

	// BootstrapOverloadShedTotal counts /bootstrap requests rejected by overload or rate-limit gates.
	BootstrapOverloadShedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "bootstrap_overload_shed_total",
			Help:      "Total number of /bootstrap requests shed due to overload or rate limiting.",
		},
		[]string{"reason"},
	)

	// CertIssuedTotal counts certificates issued by /bootstrap.
	CertIssuedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "cert_issued_total",
			Help:      "Total number of node certificates issued by kops-controller.",
		},
		[]string{"name", "signer"},
	)

	// CANotAfterTimestampSeconds exposes the NotAfter unix timestamp of each loaded signing CA.
	CANotAfterTimestampSeconds = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "kops_controller",
			Name:      "ca_not_after_timestamp_seconds",
			Help:      "Unix timestamp when each loaded signing CA certificate expires.",
		},
		[]string{"ca"},
	)

	// CloudAPIRequestsTotal counts controller cloud API invocations.
	CloudAPIRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "cloud_api_requests_total",
			Help:      "Total number of cloud API calls made by kops-controller reconcilers.",
		},
		[]string{"controller", "result"},
	)

	// CloudAPIDurationSeconds observes controller cloud API latency.
	CloudAPIDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "kops_controller",
			Name:      "cloud_api_duration_seconds",
			Help:      "Latency of cloud API calls made by kops-controller reconcilers in seconds.",
			Buckets:   prometheus.DefBuckets,
		},
		[]string{"controller"},
	)

	// CacheLookupsTotal counts internal cache hits and misses.
	CacheLookupsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "cache_lookups_total",
			Help:      "Total number of cache lookups by cache name and result (hit/miss).",
		},
		[]string{"cache", "result"},
	)

	// LabelPruneBlockedTotal counts label pruning operations halted by safety guards.
	LabelPruneBlockedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "kops_controller",
			Name:      "label_prune_blocked_total",
			Help:      "Total number of node label prune operations blocked by blast-radius guards.",
		},
		[]string{"reason"},
	)
)

func init() {
	ctrlmetrics.Registry.MustRegister(
		BootstrapRequestsTotal,
		BootstrapDurationSeconds,
		BootstrapOverloadShedTotal,
		CertIssuedTotal,
		CANotAfterTimestampSeconds,
		CloudAPIRequestsTotal,
		CloudAPIDurationSeconds,
		CacheLookupsTotal,
		LabelPruneBlockedTotal,
	)
}
