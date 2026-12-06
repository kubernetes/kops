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

package model

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/bootstrap/awsbootstrap"
	"k8s.io/kops/pkg/bootstrap/pkibootstrap"
	"k8s.io/kops/pkg/kopscontrollerclient"
	"k8s.io/kops/pkg/wellknownports"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/azure/azuremetadata"
	"k8s.io/kops/upup/pkg/fi/cloudup/do/dometadata"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce/tpm/gcetpmsigner"
	"k8s.io/kops/upup/pkg/fi/cloudup/hetzner/hetznermetadata"
	"k8s.io/kops/upup/pkg/fi/cloudup/linode/linodemetadata"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack/openstackmetadata"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway/scalewaymetadata"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
)

// BootstrapClientBuilder calls kops-controller to bootstrap the node.
type BootstrapClientBuilder struct {
	*NodeupModelContext
}

func (b BootstrapClientBuilder) Build(c *fi.NodeupModelBuilderContext) error {
	if b.canSignCertificates() {
		return nil
	}

	var authenticator bootstrap.Authenticator

	switch b.CloudProvider() {
	case kops.CloudProviderAWS:
		a, err := awsbootstrap.NewAWSAuthenticator(c.Context(), b.Cloud.Region())
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderGCE:
		a, err := gcetpmsigner.NewTPMAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderHetzner:
		a, err := hetznermetadata.NewHetznerAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderOpenstack:
		a, err := openstackmetadata.NewOpenstackAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderDO:
		a, err := dometadata.NewAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderScaleway:
		a, err := scalewaymetadata.NewScalewayAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderAzure:
		a, err := azuremetadata.NewAzureAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a
	case kops.CloudProviderLinode:
		a, err := linodemetadata.NewLinodeAuthenticator()
		if err != nil {
			return err
		}
		authenticator = a

	case kops.CloudProviderMetal:
		a, err := pkibootstrap.NewAuthenticatorFromFile("/etc/kubernetes/kops/pki/machine/private.pem")
		if err != nil {
			return err
		}
		authenticator = a

	default:
		return fmt.Errorf("unsupported cloud provider for authenticator %q", b.CloudProvider())
	}

	bootstrapClient, servers := b.buildBootstrapClient(authenticator)
	bootstrapClientTask := &nodetasks.BootstrapClientTask{
		Client:     bootstrapClient,
		Servers:    servers,
		Certs:      b.bootstrapCerts,
		KeypairIDs: b.bootstrapKeypairIDs,
	}
	bootstrapClientTask.UseChallengeCallback = b.UseChallengeCallback(b.CloudProvider())
	bootstrapClientTask.ClusterName = b.NodeupConfig.ClusterName

	for _, cert := range b.bootstrapCerts {
		cert.Cert.Task = bootstrapClientTask
		cert.Key.Task = bootstrapClientTask
	}

	c.AddTask(bootstrapClientTask)
	return nil
}

// perServerBootstrapBackoff bounds retries per server when multiple config
// server addresses are configured so an unreachable address family does not
// starve a reachable one.
var perServerBootstrapBackoff = wait.Backoff{
	Duration: 1 * time.Second,
	Factor:   2,
	Jitter:   0.1,
	Cap:      15 * time.Second,
	Steps:    8,
}

func (b BootstrapClientBuilder) buildBootstrapClient(authenticator bootstrap.Authenticator) (*kopscontrollerclient.Client, []string) {
	cas := []byte(b.NodeupConfig.CAs[fi.CertificateIDCA])
	if b.BootConfig != nil && b.BootConfig.ConfigServer != nil && len(b.BootConfig.ConfigServer.Servers) > 0 {
		if len(cas) == 0 {
			cas = []byte(b.BootConfig.ConfigServer.CACertificates)
		}
		client := kopscontrollerclient.NewWithTLSServerName(authenticator, cas, url.URL{}, b.BootConfig.ConfigServer.TLSServerName)
		if len(b.BootConfig.ConfigServer.Servers) > 1 {
			client.Backoff = perServerBootstrapBackoff
		}
		return client, b.BootConfig.ConfigServer.Servers
	}

	baseURL := url.URL{
		Scheme: "https",
		Host:   net.JoinHostPort("kops-controller.internal."+b.NodeupConfig.ClusterName, strconv.Itoa(wellknownports.KopsControllerPort)),
		Path:   "/",
	}
	return kopscontrollerclient.New(authenticator, cas, baseURL), nil
}

var _ fi.NodeupModelBuilder = &BootstrapClientBuilder{}
