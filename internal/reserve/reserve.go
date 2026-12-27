// Package reserve reads how much CPU a tenant's pods reserve.
package reserve

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/component-helpers/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// CPU is the CPU, in cores, requested by the pods of the namespaces that hold
// a place on a node: scheduled and not finished.
func CPU(ctx context.Context, c client.Reader, namespaces []string) (float64, error) {
	var milli int64
	for _, ns := range namespaces {
		var pods corev1.PodList
		if err := c.List(ctx, &pods, client.InNamespace(ns)); err != nil {
			return 0, fmt.Errorf("pods of %s: %w", ns, err)
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
				continue
			}
			requests := resource.PodRequests(p, resource.PodResourcesOptions{})
			milli += requests.Cpu().MilliValue()
		}
	}
	return float64(milli) / 1000, nil
}
