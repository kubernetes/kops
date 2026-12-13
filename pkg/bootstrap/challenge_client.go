/*
Copyright 2023 The Kubernetes Authors.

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

package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/pki"
	pb "k8s.io/kops/proto/kops/bootstrap/v1"
	"k8s.io/kops/upup/pkg/fi"
)

const (
	defaultChallengeTimeout = 10 * time.Second
	clientCertValidity      = 1 * time.Hour
	clientCertRotateBefore  = clientCertValidity / 2
)

type ChallengeClient struct {
	keystore         pki.Keystore
	ChallengeTimeout time.Duration

	mu    sync.RWMutex
	certs map[string]*tls.Certificate
	sf    singleflight.Group
	now   func() time.Time
}

func NewChallengeClient(keystore pki.Keystore) (*ChallengeClient, error) {
	return &ChallengeClient{
		keystore:         keystore,
		ChallengeTimeout: defaultChallengeTimeout,
		certs:            make(map[string]*tls.Certificate),
		now:              time.Now,
	}, nil
}

func (c *ChallengeClient) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *ChallengeClient) certNeedsRotation(cert *tls.Certificate) bool {
	if cert == nil || cert.Leaf == nil {
		return true
	}
	return cert.Leaf.NotAfter.Sub(c.currentTime()) <= clientCertRotateBefore
}

// getClientCertificate issues and caches the ECDSA P-384 client certificate to
// present to the challenge server, rotating it before half its validity elapses.
func (c *ChallengeClient) getClientCertificate(ctx context.Context, clusterName string) (*tls.Certificate, error) {
	c.mu.RLock()
	cached := c.certs[clusterName]
	c.mu.RUnlock()

	if !c.certNeedsRotation(cached) {
		return cached, nil
	}

	v, err, _ := c.sf.Do(clusterName, func() (any, error) {
		c.mu.RLock()
		cached := c.certs[clusterName]
		c.mu.RUnlock()
		if !c.certNeedsRotation(cached) {
			return cached, nil
		}

		key, err := ecdsa.GenerateKey(elliptic.P384(), cryptorand.Reader)
		if err != nil {
			return nil, fmt.Errorf("error generating private key: %w", err)
		}

		subject := challengeKopsControllerSubject(clusterName)
		certificate, _, _, err := pki.IssueCert(ctx, &pki.IssueCertRequest{
			Validity:   clientCertValidity,
			Signer:     fi.CertificateIDCA,
			Type:       "client",
			Subject:    subject,
			PrivateKey: &pki.PrivateKey{Key: key},
		}, c.keystore)
		if err != nil {
			return nil, fmt.Errorf("error creating certificate: %w", err)
		}

		clientCertificate := &tls.Certificate{
			PrivateKey:  key,
			Certificate: [][]byte{certificate.Certificate.Raw},
			Leaf:        certificate.Certificate,
		}

		c.mu.Lock()
		if c.certs == nil {
			c.certs = make(map[string]*tls.Certificate)
		}
		c.certs[clusterName] = clientCertificate
		c.mu.Unlock()

		return clientCertificate, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*tls.Certificate), nil
}

func buildChallengeTLSConfig(clusterName string, serverCAs *x509.CertPool, clientCertificate *tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      serverCAs,
		Certificates: []tls.Certificate{*clientCertificate},
		ServerName:   challengeServerHostName(clusterName),
	}
}

func (c *ChallengeClient) DoCallbackChallenge(ctx context.Context, clusterName string, targetEndpoint string, bootstrapRequest *nodeup.BootstrapRequest) error {
	challenge := bootstrapRequest.Challenge

	if challenge == nil {
		return fmt.Errorf("challenge not set")
	}
	if challenge.ChallengeID == "" {
		return fmt.Errorf("challenge.id not set")
	}
	if len(challenge.ChallengeSecret) == 0 {
		return fmt.Errorf("challenge.secret not set")
	}
	if challenge.Endpoint == "" {
		return fmt.Errorf("challenge.endpoint not set")
	}
	if len(challenge.ServerCA) == 0 {
		return fmt.Errorf("challenge.ca not set")
	}

	clientCertificate, err := c.getClientCertificate(ctx, clusterName)
	if err != nil {
		return err
	}

	serverCAs := x509.NewCertPool()
	if !serverCAs.AppendCertsFromPEM(challenge.ServerCA) {
		return fmt.Errorf("error loading certificate pool")
	}

	tlsConfig := buildChallengeTLSConfig(clusterName, serverCAs, clientCertificate)

	kospControllerNonce := randomBytes(16)
	req := &pb.ChallengeRequest{
		ChallengeId:     challenge.ChallengeID,
		ChallengeRandom: kospControllerNonce,
	}

	expectedChallengeResponse := buildChallengeResponse(challenge.ChallengeSecret, kospControllerNonce)

	timeout := c.ChallengeTimeout
	if timeout <= 0 {
		timeout = defaultChallengeTimeout
	}
	challengeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var opts []grpc.DialOption
	opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	conn, err := grpc.DialContext(challengeCtx, targetEndpoint, opts...)
	if err != nil {
		return fmt.Errorf("error dialing target %q: %w", targetEndpoint, err)
	}
	defer conn.Close()
	client := pb.NewCallbackServiceClient(conn)

	response, err := client.Challenge(challengeCtx, req)
	if err != nil {
		return fmt.Errorf("error from callback challenge: %w", err)
	}

	if subtle.ConstantTimeCompare(response.GetChallengeResponse(), expectedChallengeResponse) != 1 {
		return fmt.Errorf("callback challenge returned wrong result")
	}
	return nil
}
