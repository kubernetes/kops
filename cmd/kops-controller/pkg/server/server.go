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

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509/pkix"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/config"
	"k8s.io/kops/cmd/kops-controller/pkg/controllerclientset"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/kops/model"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/client/simple"
	"k8s.io/kops/pkg/pki"
	"k8s.io/kops/pkg/rbac"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/secrets"
	"k8s.io/kops/util/pkg/vfs"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

const (
	// BootstrappedNodeAnnotation is stamped on Nodes once registered so transient
	// NotReady transitions cannot be abused to re-bootstrap and mint fresh credentials.
	BootstrappedNodeAnnotation = "kops.k8s.io/bootstrapped"

	maxBootstrapBodyBytes    = 1 << 20 // 1 MiB
	defaultCertValidityHours = 455 * 24
	defaultCertJitterHours   = 30 * 24
	defaultShutdownDrain     = 5 * time.Second
	defaultShutdownTimeout   = 15 * time.Second
	defaultCertReloadPeriod  = 30 * time.Second
)

type Server struct {
	opt         *config.Options
	certNames   sets.Set[string]
	server      *http.Server
	verifier    bootstrap.Verifier
	keystore    *keystore
	tlsCert     *reloadingTLSCert
	secretStore fi.SecretStore

	clientset simple.Clientset

	// configBase is the base of the configuration storage.
	configBase vfs.Path

	// uncachedClient is an uncached client for the kube apiserver.
	uncachedClient client.Client

	// challengeClient performs our callback-challenge into the node.
	challengeClient *bootstrap.ChallengeClient

	// Overload control, rate limiting, and replay protection.
	gate        *bootstrapGate
	ipLimiter   *ipRateLimiter
	replayCache *bootstrap.ReplayCache

	// Short-TTL singleflight caches for VFS config and secrets.
	nodeConfigCache *bytesTTLCache
	secretCache     *bytesTTLCache

	// shuttingDown flips /healthz and /readyz to 503 during lame-duck shutdown.
	shuttingDown       atomic.Bool
	shutdownDrainDelay time.Duration
	certReloadPeriod   time.Duration
}

var _ manager.LeaderElectionRunnable = &Server{}

func NewServer(vfsContext *vfs.VFSContext, opt *config.Options, verifier bootstrap.Verifier, uncachedClient client.Client) (*Server, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}

	var tlsCert *reloadingTLSCert
	if opt.Server.ServerCertificatePath != "" && opt.Server.ServerKeyPath != "" {
		rc, err := newReloadingTLSCert(opt.Server.ServerCertificatePath, opt.Server.ServerKeyPath)
		if err != nil {
			return nil, fmt.Errorf("loading server TLS certificate: %w", err)
		}
		tlsCert = rc
		tlsConfig.GetCertificate = rc.GetCertificate
	}

	httpServer := &http.Server{
		Addr:              opt.Server.Listen,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	maxQueueWait := defaultMaxBootstrapQueueWait
	if opt.Server.MaxBootstrapQueueWaitMs > 0 {
		maxQueueWait = time.Duration(opt.Server.MaxBootstrapQueueWaitMs) * time.Millisecond
	}

	drainDelay := defaultShutdownDrain
	if opt.Server.ShutdownDrainSeconds > 0 {
		drainDelay = time.Duration(opt.Server.ShutdownDrainSeconds) * time.Second
	} else if opt.Server.ShutdownDrainSeconds < 0 {
		drainDelay = 0
	}

	s := &Server{
		opt:                opt,
		certNames:          sets.New(opt.Server.CertNames...),
		server:             httpServer,
		verifier:           verifier,
		tlsCert:            tlsCert,
		uncachedClient:     uncachedClient,
		gate:               newBootstrapGate(opt.Server.MaxConcurrentBootstraps, maxQueueWait),
		ipLimiter:          newIPRateLimiter(opt.Server.PerIPBootstrapQPS, opt.Server.PerIPBootstrapBurst),
		replayCache:        bootstrap.NewReplayCache(replayCacheTTL(opt.Server), 10000),
		nodeConfigCache:    newBytesTTLCache("node_config", defaultVFSCacheTTL, defaultVFSCacheMaxSize),
		secretCache:        newBytesTTLCache("node_secret", defaultVFSCacheTTL, defaultVFSCacheMaxSize),
		shutdownDrainDelay: drainDelay,
		certReloadPeriod:   defaultCertReloadPeriod,
	}

	configBase, err := vfsContext.BuildVfsPath(opt.ConfigBase)
	if err != nil {
		return nil, fmt.Errorf("cannot parse ConfigBase %q: %w", opt.ConfigBase, err)
	}
	s.configBase = configBase

	s.keystore, _, err = newKeystore(opt.Server.CABasePath, opt.Server.SigningCAs)
	if err != nil {
		return nil, err
	}

	p, err := vfsContext.BuildVfsPath(opt.SecretStore)
	if err != nil {
		return nil, fmt.Errorf("cannot parse SecretStore %q: %w", opt.SecretStore, err)
	}
	s.secretStore = secrets.NewVFSSecretStore(nil, p)

	clientset, err := controllerclientset.New(vfsContext, configBase, opt.ClusterName, s.keystore, s.secretStore)
	if err != nil {
		return nil, fmt.Errorf("building controller clientset: %w", err)
	}
	s.clientset = clientset

	challengeClient, err := bootstrap.NewChallengeClient(s.keystore)
	if err != nil {
		return nil, err
	}
	s.challengeClient = challengeClient

	r := http.NewServeMux()
	r.Handle("/healthz", http.HandlerFunc(s.healthCheck))
	r.Handle("/bootstrap", http.HandlerFunc(s.bootstrap))
	httpServer.Handler = recovery(r)

	return s, nil
}

func (s *Server) GetClientset() simple.Clientset {
	return s.clientset
}

func (s *Server) NeedLeaderElection() bool {
	return false
}

// CheckHealth validates that the server is not in lame-duck shutdown and that signing CAs are healthy.
func (s *Server) CheckHealth() error {
	if s.shuttingDown.Load() {
		return fmt.Errorf("server is shutting down")
	}
	if s.keystore == nil {
		return fmt.Errorf("keystore is not initialized")
	}
	return s.keystore.CheckHealth()
}

func (s *Server) Start(ctx context.Context) error {
	// Periodically hot-reload server TLS certs and signing CAs; fail static on reload error.
	if s.certReloadPeriod > 0 {
		go s.runCertReloader(ctx)
	}

	go func() {
		<-ctx.Done()

		// Enter lame-duck mode so load balancers drain traffic before connections close.
		s.shuttingDown.Store(true)
		if s.shutdownDrainDelay > 0 {
			klog.Infof("kops-controller entering lame-duck drain for %s", s.shutdownDrainDelay)
			time.Sleep(s.shutdownDrainDelay)
		}

		shutdownContext, cleanup := context.WithTimeout(context.Background(), defaultShutdownTimeout)
		defer cleanup()

		if err := s.server.Shutdown(shutdownContext); err != nil {
			klog.Warningf("error during HTTP server shutdown: %v", err)
		}

		if err := s.server.Close(); err != nil {
			klog.Warningf("error from HTTP server close: %v", err)
		}
	}()

	klog.Infof("kops-controller listening on %s", s.opt.Server.Listen)
	var err error
	if s.tlsCert != nil {
		// Certificate is served dynamically via TLSConfig.GetCertificate.
		err = s.server.ListenAndServeTLS("", "")
	} else {
		err = s.server.ListenAndServeTLS(s.opt.Server.ServerCertificatePath, s.opt.Server.ServerKeyPath)
	}
	if stderrors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) runCertReloader(ctx context.Context) {
	ticker := time.NewTicker(s.certReloadPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.tlsCert != nil {
				if err := s.tlsCert.reloadIfChanged(); err != nil {
					klog.Warningf("failed to hot-reload server TLS certificate (keeping active cert): %v", err)
				}
			}
			if s.keystore != nil {
				if err := s.keystore.Reload(); err != nil {
					klog.Warningf("failed to hot-reload CA keystore (keeping active keystore): %v", err)
				}
			}
		}
	}
}

func (s *Server) healthCheck(w http.ResponseWriter, r *http.Request) {
	if err := s.CheckHealth(); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("unhealthy"))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	requestID := newRequestID()
	w.Header().Set("X-Request-Id", requestID)

	statusCode := http.StatusOK
	outcome := "success"
	defer func() {
		metrics.BootstrapRequestsTotal.WithLabelValues(strconv.Itoa(statusCode), outcome).Inc()
		metrics.BootstrapDurationSeconds.WithLabelValues(outcome).Observe(time.Since(start).Seconds())
	}()

	if r.Method != http.MethodPost {
		statusCode = http.StatusMethodNotAllowed
		outcome = "method_not_allowed"
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(statusCode)
		return
	}

	if !s.ipLimiter.Allow(r.RemoteAddr) {
		statusCode = http.StatusTooManyRequests
		outcome = "rate_limited"
		metrics.BootstrapOverloadShedTotal.WithLabelValues("per_ip_rate_limit").Inc()
		retryAfter := jitteredRetryAfterSeconds(1, 5)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("rate limit exceeded"))
		emitAuditEvent(auditEvent{
			RequestID:  requestID,
			Event:      "bootstrap.rate_limit",
			Outcome:    "denied",
			Reason:     "per_ip_rate_limit",
			RemoteAddr: r.RemoteAddr,
		})
		return
	}

	release, admitted := s.gate.Acquire(r.Context())
	if !admitted {
		statusCode = http.StatusTooManyRequests
		outcome = "overload_shed"
		metrics.BootstrapOverloadShedTotal.WithLabelValues("concurrency_limit").Inc()
		retryAfter := jitteredRetryAfterSeconds(2, 8)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("server overloaded, retry later"))
		return
	}
	defer release()

	if r.Body == nil {
		statusCode = http.StatusBadRequest
		outcome = "bad_request"
		klog.Infof("bootstrap [%s] %s no body", requestID, r.RemoteAddr)
		w.WriteHeader(statusCode)
		return
	}

	limitedBody := http.MaxBytesReader(w, r.Body, maxBootstrapBodyBytes)
	body, err := io.ReadAll(limitedBody)
	if err != nil {
		var maxErr *http.MaxBytesError
		if stderrors.As(err, &maxErr) {
			statusCode = http.StatusRequestEntityTooLarge
			outcome = "body_too_large"
			klog.Warningf("bootstrap [%s] %s request body exceeded limit (%d bytes)", requestID, r.RemoteAddr, maxBootstrapBodyBytes)
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("request body too large"))
			emitAuditEvent(auditEvent{
				RequestID:  requestID,
				Event:      "bootstrap.read_body",
				Outcome:    "denied",
				Reason:     "body_too_large",
				RemoteAddr: r.RemoteAddr,
			})
			return
		}
		statusCode = http.StatusBadRequest
		outcome = "read_error"
		klog.Infof("bootstrap [%s] %s read err: %v", requestID, r.RemoteAddr, err)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("failed to read request body"))
		return
	}

	ctx := r.Context()

	id, err := s.verifier.VerifyToken(ctx, r, r.Header.Get("Authorization"), body)
	if err != nil {
		// ErrAlreadyExists signals that nodeup should exit gracefully.
		if stderrors.Is(err, bootstrap.ErrAlreadyExists) {
			statusCode = http.StatusConflict
			outcome = "already_exists"
			w.WriteHeader(statusCode)
			klog.Infof("bootstrap [%s] %s: %v", requestID, r.RemoteAddr, err)
			return
		}
		statusCode = http.StatusForbidden
		outcome = "auth_failed"
		klog.Infof("bootstrap [%s] %s verify err: %v", requestID, r.RemoteAddr, err)
		emitAuditEvent(auditEvent{
			RequestID:  requestID,
			Event:      "bootstrap.auth",
			Outcome:    "denied",
			Reason:     "token_verification_failed",
			RemoteAddr: r.RemoteAddr,
		})
		w.WriteHeader(statusCode)
		// Blind response for unauthenticated callers; details stay server-side keyed by X-Request-Id.
		_, _ = w.Write([]byte("failed to verify token"))
		return
	}

	if id == nil || id.NodeName == "" {
		statusCode = http.StatusForbidden
		outcome = "invalid_identity"
		klog.Warningf("bootstrap [%s] %s verifier returned empty identity", requestID, r.RemoteAddr)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("failed to verify token"))
		return
	}

	// Reserve the verifier-provided replay key for in-flight and completed requests,
	// rolling it back if any downstream step fails so transient errors never burn retries.
	replayCommitted := false
	if id.ReplayKey != "" {
		if !s.replayCache.CheckAndMark(id.ReplayKey) {
			statusCode = http.StatusForbidden
			outcome = "replayed_token"
			klog.Warningf("bootstrap [%s] %s rejected replayed token for node %q", requestID, r.RemoteAddr, id.NodeName)
			emitAuditEvent(auditEvent{
				RequestID:     requestID,
				Event:         "bootstrap.auth",
				Outcome:       "denied",
				Reason:        "replayed_token",
				RemoteAddr:    r.RemoteAddr,
				NodeName:      id.NodeName,
				InstanceGroup: id.InstanceGroupName,
			})
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("failed to verify token"))
			return
		}
		defer func() {
			if !replayCommitted {
				s.replayCache.Delete(id.ReplayKey)
			}
		}()
	}

	// Fail closed: require verified cluster ownership (InstanceGroup or CAPI Machine) even when
	// IncludeNodeConfig is false, so untagged VMs in the same cloud account cannot mint certificates.
	if id.InstanceGroupName == "" && id.CAPIMachine == nil {
		statusCode = http.StatusForbidden
		outcome = "missing_owner"
		klog.Warningf("bootstrap [%s] %s node %q has no verified instance group or CAPI machine", requestID, r.RemoteAddr, id.NodeName)
		emitAuditEvent(auditEvent{
			RequestID:  requestID,
			Event:      "bootstrap.authz",
			Outcome:    "denied",
			Reason:     "missing_instance_group_or_machine",
			RemoteAddr: r.RemoteAddr,
			NodeName:   id.NodeName,
		})
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("node not authorized for cluster"))
		return
	}

	// Once the node is registered, reject further bootstrap attempts to block pod/escaped-workload
	// impersonation even if the node temporarily flaps NotReady.
	{
		node := &corev1.Node{}
		err := s.uncachedClient.Get(ctx, types.NamespacedName{Name: id.NodeName}, node)
		if err == nil {
			if nodeAlreadyBootstrapped(node) {
				statusCode = http.StatusConflict
				outcome = "already_registered"
				klog.Infof("bootstrap [%s] %s node %q already registered; denying to avoid node-impersonation attacks", requestID, r.RemoteAddr, id.NodeName)
				emitAuditEvent(auditEvent{
					RequestID:     requestID,
					Event:         "bootstrap.authz",
					Outcome:       "denied",
					Reason:        "node_already_registered",
					RemoteAddr:    r.RemoteAddr,
					NodeName:      id.NodeName,
					InstanceGroup: id.InstanceGroupName,
				})
				w.WriteHeader(statusCode)
				_, _ = w.Write([]byte("node already registered"))
				return
			}
		}
		if err != nil && !apierrors.IsNotFound(err) {
			statusCode = http.StatusInternalServerError
			outcome = "apiserver_error"
			klog.Warningf("bootstrap [%s] %s error querying for node %q: %v", requestID, r.RemoteAddr, id.NodeName, err)
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("internal error"))
			return
		}
	}

	req := &nodeup.BootstrapRequest{}
	if err := json.Unmarshal(body, req); err != nil {
		statusCode = http.StatusBadRequest
		outcome = "decode_error"
		klog.Infof("bootstrap [%s] %s decode err: %v", requestID, r.RemoteAddr, err)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("failed to decode request"))
		return
	}

	if req.APIVersion != nodeup.BootstrapAPIVersion {
		statusCode = http.StatusBadRequest
		outcome = "wrong_api_version"
		klog.Infof("bootstrap [%s] %s wrong APIVersion %q", requestID, r.RemoteAddr, req.APIVersion)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte("unexpected APIVersion"))
		return
	}

	if model.UseChallengeCallback(kops.CloudProviderID(s.opt.Cloud)) {
		if id.ChallengeEndpoint == "" {
			statusCode = http.StatusBadRequest
			outcome = "challenge_failed"
			klog.Infof("bootstrap [%s] cannot determine endpoint for bootstrap callback challenge from %q", requestID, r.RemoteAddr)
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("callback failed"))
			return
		}
		if err := s.challengeClient.DoCallbackChallenge(ctx, s.opt.ClusterName, id.ChallengeEndpoint, req); err != nil {
			statusCode = http.StatusBadRequest
			outcome = "challenge_failed"
			klog.Infof("bootstrap [%s] %s callback challenge failed: %v", requestID, r.RemoteAddr, err)
			emitAuditEvent(auditEvent{
				RequestID:     requestID,
				Event:         "bootstrap.challenge",
				Outcome:       "denied",
				Reason:        "callback_failed",
				RemoteAddr:    r.RemoteAddr,
				NodeName:      id.NodeName,
				InstanceGroup: id.InstanceGroupName,
			})
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("callback failed"))
			return
		}

		klog.Infof("bootstrap [%s] performed successful callback challenge with %s; identified as %s", requestID, id.ChallengeEndpoint, id.NodeName)
	}

	resp := &nodeup.BootstrapResponse{
		Certs: map[string]string{},
	}

	// Support for nodes that have no access to the state store.
	if req.IncludeNodeConfig {
		nodeConfig, err := s.getNodeConfig(ctx, req, id)
		if err != nil {
			statusCode = http.StatusInternalServerError
			outcome = "node_config_error"
			klog.Warningf("bootstrap [%s] failed to build node config for %q: %v", requestID, id.NodeName, err)
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("failed to build node config"))
			return
		}
		resp.NodeConfig = nodeConfig
	}

	validHours := s.certValidityHoursForNode(id.NodeName)

	for name, pubKey := range req.Certs {
		cert, err := s.issueCert(ctx, requestID, r.RemoteAddr, name, pubKey, id, validHours, req.KeypairIDs)
		if err != nil {
			statusCode = http.StatusBadRequest
			outcome = "cert_issue_error"
			klog.Warningf("bootstrap [%s] %s cert %q issue err: %v", requestID, r.RemoteAddr, name, err)
			emitAuditEvent(auditEvent{
				RequestID:     requestID,
				Event:         "bootstrap.cert_issue",
				Outcome:       "denied",
				Reason:        "issuance_rejected",
				RemoteAddr:    r.RemoteAddr,
				NodeName:      id.NodeName,
				InstanceGroup: id.InstanceGroupName,
				CertName:      name,
			})
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte("failed to issue certificate"))
			return
		}
		resp.Certs[name] = cert
	}
	replayCommitted = true
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
	klog.Infof("bootstrap [%s] %s node=%q ig=%q (includeNodeConfig=%t certs=%d keypairs=%d) success",
		requestID, r.RemoteAddr, id.NodeName, id.InstanceGroupName, req.IncludeNodeConfig, len(req.Certs), len(req.KeypairIDs))
}

func replayCacheTTL(opt *config.ServerOptions) time.Duration {
	maxSkewSec := int64(300)
	if opt != nil {
		if opt.Provider.GCE != nil && opt.Provider.GCE.MaxTimeSkew > maxSkewSec {
			maxSkewSec = opt.Provider.GCE.MaxTimeSkew
		}
		if opt.PKI != nil && opt.PKI.MaxTimeSkew > maxSkewSec {
			maxSkewSec = opt.PKI.MaxTimeSkew
		}
	}
	return 2 * time.Duration(maxSkewSec) * time.Second
}

func nodeAlreadyBootstrapped(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	if node.Annotations[BootstrappedNodeAnnotation] == "true" {
		return true
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// certValidityHoursForNode computes a per-node jittered certificate lifetime so nodes created
// together do not expire simultaneously while all certs on one node expire around the same time.
func (s *Server) certValidityHoursForNode(nodeName string) uint32 {
	baseHours := uint32(defaultCertValidityHours)
	jitterHours := uint32(defaultCertJitterHours)
	if s.opt != nil && s.opt.Server != nil && s.opt.Server.CertValidityHours > 0 {
		baseHours = s.opt.Server.CertValidityHours
		if baseHours < 300*24 {
			jitterHours = max(baseHours/10, 1)
		}
	}
	hash := fnv.New32()
	_, _ = hash.Write([]byte(nodeName))
	return baseHours + (hash.Sum32() % jitterHours)
}

func (s *Server) issueCert(ctx context.Context, requestID string, remoteAddr string, name string, pubKey string, id *bootstrap.VerifyResult, validHours uint32, keypairIDs map[string]string) (string, error) {
	if !s.certNames.Has(name) {
		return "", fmt.Errorf("key name %q not enabled", name)
	}

	key, err := parsePublicKeyOrCSR(pubKey)
	if err != nil {
		return "", err
	}

	issueReq := &pki.IssueCertRequest{
		Signer:    fi.CertificateIDCA,
		Type:      "client",
		PublicKey: key,
		Validity:  time.Hour * time.Duration(validHours),
	}

	switch name {
	case "etcd-client-cilium":
		issueReq.Signer = "etcd-clients-ca-cilium"
		issueReq.Subject = pkix.Name{
			CommonName: "cilium",
		}
	case "kubelet":
		issueReq.Subject = pkix.Name{
			CommonName:   fmt.Sprintf("system:node:%s", id.NodeName),
			Organization: []string{rbac.NodesGroup},
		}
	case "kubelet-server":
		issueReq.Subject = pkix.Name{
			CommonName: id.NodeName,
		}
		issueReq.AlternateNames = id.CertificateNames
		issueReq.Type = "server"
	case "kube-proxy":
		issueReq.Subject = pkix.Name{
			CommonName: rbac.KubeProxy,
		}
	case "kube-router":
		issueReq.Subject = pkix.Name{
			CommonName: rbac.KubeRouter,
		}
	default:
		return "", fmt.Errorf("unexpected key name %q", name)
	}

	activeKeypairID := s.keystore.KeypairID(issueReq.Signer)

	// This field was added to the protocol in kOps 1.22.
	if len(keypairIDs) > 0 {
		if keypairIDs[issueReq.Signer] != activeKeypairID {
			return "", fmt.Errorf("request's keypair ID %q for %s didn't match server's %q", keypairIDs[issueReq.Signer], issueReq.Signer, activeKeypairID)
		}
	}

	cert, _, _, err := pki.IssueCert(ctx, issueReq, s.keystore)
	if err != nil {
		return "", fmt.Errorf("issuing certificate: %w", err)
	}

	if err := lintIssuedCertificate(cert.Certificate, issueReq); err != nil {
		return "", fmt.Errorf("certificate policy lint failed: %w", err)
	}

	metrics.CertIssuedTotal.WithLabelValues(name, issueReq.Signer).Inc()
	emitAuditEvent(auditEvent{
		RequestID:     requestID,
		Event:         "bootstrap.cert_issued",
		Outcome:       "allowed",
		RemoteAddr:    remoteAddr,
		NodeName:      id.NodeName,
		InstanceGroup: id.InstanceGroupName,
		CertName:      name,
		Signer:        issueReq.Signer,
		KeypairID:     activeKeypairID,
		Serial:        cert.Certificate.SerialNumber.String(),
		Subject:       cert.Certificate.Subject.String(),
		NotAfter:      cert.Certificate.NotAfter.UTC().Format(time.RFC3339),
		SANs:          issueReq.AlternateNames,
	})

	return cert.AsString()
}

// recovery is responsible for ensuring we don't exit on a panic.
func recovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				w.WriteHeader(http.StatusInternalServerError)

				klog.Errorf("failed to handle request: threw exception: %v: %s", err, debug.Stack())
			}
		}()

		next.ServeHTTP(w, req)
	})
}
