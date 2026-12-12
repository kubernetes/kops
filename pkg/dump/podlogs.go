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

package dump

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const (
	podLogDumpConcurrency = 20
	podLogStreamTimeout   = 3 * time.Minute
)

type logRequest struct {
	namespace string
	pod       string
	container string
	previous  bool
}

func (k *KubernetesDumper) dumpLogs(ctx context.Context) error {
	pods, err := k.pods()
	if err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}
	return parallel(ctx, podLogDumpConcurrency, k.logRequests(pods), func(req logRequest) error {
		return k.downloadLog(ctx, req)
	})
}

func (k *KubernetesDumper) logRequests(pods *v1.PodList) iter.Seq[logRequest] {
	return func(yield func(logRequest) bool) {
		for i := range pods.Items {
			p := &pods.Items[i]
			if !safeComponent(p.Namespace) || !safeComponent(p.Name) {
				k.artifacts.RecordError(fmt.Errorf("unsafe pod path %q/%q", p.Namespace, p.Name))
				continue
			}
			k.artifacts.recordPod(p)

			enqueue := func(containers []v1.Container, statuses []v1.ContainerStatus) bool {
				for j := range containers {
					name := containers[j].Name
					if !safeComponent(name) {
						k.artifacts.RecordError(fmt.Errorf("unsafe container name %q for %s/%s", name, p.Namespace, p.Name))
						continue
					}
					req := logRequest{
						namespace: p.Namespace,
						pod:       p.Name,
						container: name,
					}
					if !yield(req) {
						return false
					}
					if mayHavePrevious(name, statuses) {
						req.previous = true
						if !yield(req) {
							return false
						}
					}
				}
				return true
			}

			if !enqueue(p.Spec.InitContainers, p.Status.InitContainerStatuses) ||
				!enqueue(p.Spec.Containers, p.Status.ContainerStatuses) {
				return
			}
		}
	}
}

// mayHavePrevious reports whether a container might have a previous terminated
// instance. When status is absent (for example due to stale API data), it
// returns true so previous logs are still attempted.
func mayHavePrevious(name string, statuses []v1.ContainerStatus) bool {
	for i := range statuses {
		s := &statuses[i]
		if s.Name == name {
			return s.RestartCount > 0 || s.LastTerminationState.Terminated != nil
		}
	}
	return true
}

func (a *Artifacts) recordPod(p *v1.Pod) {
	unhealthy := p.Status.Phase != v1.PodRunning && p.Status.Phase != v1.PodSucceeded
	for _, c := range p.Status.Conditions {
		if c.Type == v1.PodReady && c.Status != v1.ConditionTrue && p.Status.Phase != v1.PodSucceeded {
			unhealthy = true
		}
	}
	reason := p.Status.Reason
	var restarts int64
	for _, statuses := range [][]v1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for i := range statuses {
			status := &statuses[i]
			restarts += int64(status.RestartCount)
			switch state := status.State; {
			case state.Waiting != nil:
				unhealthy = true
				reason = state.Waiting.Reason
			case state.Terminated != nil && state.Terminated.ExitCode != 0:
				unhealthy = true
				reason = state.Terminated.Reason
			case state.Running != nil && !status.Ready:
				unhealthy = true
			}
		}
	}
	if unhealthy || restarts > 0 {
		a.addPod(podSummary{
			Namespace:    p.Namespace,
			Name:         p.Name,
			Phase:        bounded(string(p.Status.Phase), 64),
			Reason:       bounded(sanitizeText(reason), 160),
			Restarts:     restarts,
			LogDirectory: "cluster-info/" + p.Namespace + "/" + p.Name,
		})
	}
}

func (k *KubernetesDumper) downloadLog(ctx context.Context, req logRequest) error {
	name := req.namespace + "/" + req.pod + "/" + req.container
	if req.previous {
		name += ".previous"
	}
	name += ".log"

	streamCtx, cancel := context.WithTimeout(ctx, podLogStreamTimeout)
	defer cancel()

	stream, err := k.logClient.Pods(req.namespace).GetLogs(req.pod, &v1.PodLogOptions{
		Container: req.container,
		Previous:  req.previous,
	}).Stream(streamCtx)
	if err != nil {
		// Kubernetes returns HTTP 400 for containers that have not started yet
		// or have no previous terminated instance, and HTTP 404 when a pod is
		// deleted between listing and log retrieval.
		if apierrors.IsBadRequest(err) || apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("opening pod log %s: %w", name, err)
	}

	_, writeErr := k.artifacts.writeLog("cluster-info/"+name, stream)
	closeErr := stream.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("streaming pod log %s: %w", name, err)
	}
	return nil
}
