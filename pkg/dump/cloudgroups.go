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

package dump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/cloudinstances"
	"k8s.io/kops/upup/pkg/fi"
	"sigs.k8s.io/yaml"
)

// CloudInstanceGroupsFileName is the artifact the cloud group state is written to.
const CloudInstanceGroupsFileName = "cloud-instance-groups.yaml"

// CloudInstanceGroupDump is the cloud provider's view of one instance group.
type CloudInstanceGroupDump struct {
	// Name is the cloud provider's name for the group, e.g. the ASG or MIG name.
	Name string `json:"name"`
	// InstanceGroup is the name of the kOps InstanceGroup the group backs.
	InstanceGroup string `json:"instanceGroup"`
	MinSize       int    `json:"minSize"`
	TargetSize    int    `json:"targetSize"`
	MaxSize       int    `json:"maxSize"`

	Instances []CloudInstanceDump `json:"instances,omitempty"`
	// ManagedInstances is the provider's view of the instances the group is
	// managing, which on GCE includes ones it is still failing to create. Absent
	// on providers that do not report it.
	ManagedInstances []cloudinstances.GroupInstanceStatus `json:"managedInstances,omitempty"`
	// Failures are the provisioning failures the cloud provider attributes to
	// the group. An empty group with failures here is the signature of a group
	// that could not launch, e.g. InsufficientInstanceCapacity.
	Failures []cloudinstances.GroupFailure `json:"failures,omitempty"`
}

// CloudInstanceDump is the cloud provider's view of one instance in a group.
type CloudInstanceDump struct {
	ID                string    `json:"id"`
	MachineType       string    `json:"machineType,omitempty"`
	Status            string    `json:"status,omitempty"`
	State             string    `json:"state,omitempty"`
	Roles             []string  `json:"roles,omitempty"`
	PrivateIP         string    `json:"privateIP,omitempty"`
	ExternalIP        string    `json:"externalIP,omitempty"`
	CreationTimestamp time.Time `json:"creationTimestamp,omitzero"`
	// Node is the name of the Kubernetes node the instance registered as, empty
	// if it never joined the cluster.
	Node string `json:"node,omitempty"`
}

// DumpCloudInstanceGroups writes the cloud provider's view of every instance
// group, including provisioning errors, to CloudInstanceGroupsFileName and
// updates the artifact summary. It returns any collected group inventory even
// if writing the file or querying optional capabilities fails.
func (a *Artifacts) DumpCloudInstanceGroups(
	ctx context.Context,
	cloud fi.Cloud,
	cluster *kops.Cluster,
	instanceGroups []*kops.InstanceGroup,
	nodes []v1.Node,
) ([]CloudInstanceGroupDump, error) {
	cloudGroups, groupErr := cloud.GetCloudGroups(cluster, instanceGroups, false, nodes)
	if groupErr != nil && len(cloudGroups) == 0 {
		return nil, groupErr
	}

	failureReporter, _ := cloud.(cloudinstances.GroupFailureReporter)
	statusReporter, _ := cloud.(cloudinstances.GroupInstanceStatusReporter)

	dumps := make([]CloudInstanceGroupDump, 0, len(cloudGroups))
	for name, group := range cloudGroups {
		if group == nil {
			a.RecordError(fmt.Errorf("missing cloud group %q", name))
			continue
		}
		d := CloudInstanceGroupDump{
			Name:       group.HumanName,
			MinSize:    group.MinSize,
			TargetSize: group.TargetSize,
			MaxSize:    group.MaxSize,
			Instances:  make([]CloudInstanceDump, 0, len(group.Ready)+len(group.NeedUpdate)),
		}
		if d.Name == "" {
			d.Name = name
		}
		if group.InstanceGroup != nil {
			d.InstanceGroup = group.InstanceGroup.Name
		}

		for _, members := range [][]*cloudinstances.CloudInstance{group.Ready, group.NeedUpdate} {
			for _, m := range members {
				if m == nil {
					continue
				}
				inst := CloudInstanceDump{
					ID:                m.ID,
					MachineType:       m.MachineType,
					Status:            m.Status,
					State:             string(m.State),
					Roles:             m.Roles,
					PrivateIP:         m.PrivateIP,
					ExternalIP:        m.ExternalIP,
					CreationTimestamp: m.CreationTimestamp,
				}
				if m.Node != nil {
					inst.Node = m.Node.Name
				}
				d.Instances = append(d.Instances, inst)
			}
		}
		sort.Slice(d.Instances, func(i, j int) bool {
			return d.Instances[i].ID < d.Instances[j].ID
		})

		if statusReporter != nil && ctx.Err() == nil {
			statuses, err := statusReporter.GetGroupInstanceStatuses(ctx, group)
			if err != nil {
				a.RecordError(fmt.Errorf("managed instances for group %q: %w", d.Name, err))
			}
			d.ManagedInstances = statuses
		}
		if failureReporter != nil && ctx.Err() == nil {
			failures, err := failureReporter.GetGroupFailures(ctx, group)
			if err != nil {
				a.RecordError(fmt.Errorf("provisioning failures for group %q: %w", d.Name, err))
			}
			d.Failures = failures
		}

		a.addGroup(&d, len(group.NeedUpdate))
		dumps = append(dumps, d)
	}

	sort.Slice(dumps, func(i, j int) bool {
		return dumps[i].Name < dumps[j].Name
	})

	writeErr := a.writeFile(CloudInstanceGroupsFileName, func(w io.Writer) error {
		b, err := yaml.Marshal(dumps)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	})
	return dumps, errors.Join(groupErr, writeErr)
}

func (a *Artifacts) addGroup(d *CloudInstanceGroupDump, needsUpdate int) {
	g := groupSummary{
		Name:        bounded(sanitizeText(d.Name), 255),
		Target:      d.TargetSize,
		Instances:   len(d.Instances),
		NeedsUpdate: needsUpdate,
	}
	for i := range d.Instances {
		if d.Instances[i].Node != "" {
			g.Registered++
		}
	}

	truncated := false
	addFailures := func(failures []cloudinstances.GroupFailure) {
		for i := range failures {
			f := &failures[i]
			f.Message = sanitizeText(f.Message)
			f.Code = sanitizeText(f.Code)
			msg := f.Code + ": " + f.Message
			if f.Count > 1 {
				msg = fmt.Sprintf("%s (%d occurrences)", msg, f.Count)
			}
			if insertDetail(&g.Failures, bounded(msg, maxSummaryMessage), maxGroupFailures, stringKey) {
				truncated = true
			}
		}
	}
	addFailures(d.Failures)
	for i := range d.ManagedInstances {
		addFailures(d.ManagedInstances[i].Failures)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if insertDetail(&a.summary.CloudGroups, g, maxSummaryDetails, func(g groupSummary) string { return g.Name }) || truncated {
		a.summary.Truncated = true
	}
}
