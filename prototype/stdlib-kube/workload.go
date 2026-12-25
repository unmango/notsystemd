package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
)

const replicasAnnotation = "notsystemd.unmango.dev/replicas"

type scale struct {
	Spec struct {
		Replicas int `json:"replicas"`
	} `json:"spec"`
}

// Scale sets a Deployment's replica count through its scale subresource and
// records the count it replaced in an annotation, which is what stop needs for
// start to restore. They are two writes because the scale subresource takes
// no annotations for the workload.
func (c *Client) Scale(ctx context.Context, deployment string, replicas int) (previous int, err error) {
	path := "/apis/apps/v1/namespaces/" + c.Namespace + "/deployments/" + deployment
	var was scale
	if err := c.do(ctx, "GET", path+"/scale", nil, "", nil, &was); err != nil {
		return 0, err
	}
	const mergePatch = "application/merge-patch+json"
	note := map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		replicasAnnotation: strconv.Itoa(was.Spec.Replicas),
	}}}
	if err := c.do(ctx, "PATCH", path, nil, mergePatch, note, nil); err != nil {
		return 0, err
	}
	want := map[string]any{"spec": map[string]any{"replicas": replicas}}
	return was.Spec.Replicas, c.do(ctx, "PATCH", path+"/scale", nil, mergePatch, want, nil)
}

// RunJob creates a Job of one pod that is never retried, waits for it to
// finish, and returns the pod's exit code and log.
func (c *Client) RunJob(ctx context.Context, name, image string, command []string) (int, []byte, error) {
	job := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"backoffLimit": 0,
			"template": map[string]any{"spec": map[string]any{
				"restartPolicy": "Never",
				"containers": []any{map[string]any{
					"name": "main", "image": image, "command": command, "imagePullPolicy": "IfNotPresent",
				}},
			}},
		},
	}
	jobs := "/apis/batch/v1/namespaces/" + c.Namespace + "/jobs"
	if err := c.do(ctx, "POST", jobs, nil, "application/json", job, nil); err != nil {
		return -1, nil, err
	}
	only := url.Values{"fieldSelector": {"metadata.name=" + name}}
	err := c.Watch(ctx, jobs, only, "", func(ev Event) error {
		var j struct {
			Status struct {
				Conditions []struct{ Type, Status string }
			}
		}
		json.Unmarshal(ev.Object, &j)
		for _, cond := range j.Status.Conditions {
			if (cond.Type == "Complete" || cond.Type == "Failed") && cond.Status == "True" {
				return errStop
			}
		}
		return nil
	})
	if err != nil {
		return -1, nil, err
	}

	pods := "/api/v1/namespaces/" + c.Namespace + "/pods"
	var list struct{ Items []pod }
	if err := c.do(ctx, "GET", pods, url.Values{"labelSelector": {"job-name=" + name}}, "", nil, &list); err != nil {
		return -1, nil, err
	}
	if len(list.Items) != 1 || len(list.Items[0].Status.ContainerStatuses) != 1 {
		return -1, nil, fmt.Errorf("job %s: want one pod with one container, got %d pods", name, len(list.Items))
	}
	p := list.Items[0]
	var log []byte
	if err := c.do(ctx, "GET", pods+"/"+p.Metadata.Name+"/log", nil, "", nil, &log); err != nil {
		return -1, nil, err
	}
	terminated := p.Status.ContainerStatuses[0].State.Terminated
	if terminated == nil {
		return -1, log, fmt.Errorf("job %s: finished but its container has not terminated", name)
	}
	return terminated.ExitCode, log, nil
}
