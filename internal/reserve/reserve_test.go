package reserve

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func pod(ns, name, cpu string, change func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{container(cpu)}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if change != nil {
		change(p)
	}
	return p
}

func container(cpu string) corev1.Container {
	return corev1.Container{Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}}}
}

func TestCPU(t *testing.T) {
	c := fake.NewClientBuilder().WithObjects(
		pod("a", "two-containers", "100m", func(p *corev1.Pod) { p.Spec.Containers = append(p.Spec.Containers, container("130m")) }),
		pod("a", "big-init", "100m", func(p *corev1.Pod) { p.Spec.InitContainers = []corev1.Container{container("500m")} }),
		pod("b", "overhead", "200m", func(p *corev1.Pod) {
			p.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")}
		}),
		pod("b", "no-requests", "0", func(p *corev1.Pod) { p.Spec.Containers[0].Resources = corev1.ResourceRequirements{} }),
		pod("a", "waiting", "4", func(p *corev1.Pod) { p.Spec.NodeName = ""; p.Status.Phase = corev1.PodPending }),
		pod("a", "done", "4", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }),
		pod("a", "failed", "4", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }),
		pod("other", "not-ours", "4", nil),
	).Build()
	got, err := CPU(context.Background(), c, []string{"a", "b"})
	if err != nil || got < 0.9799 || got > 0.9801 { // 230m + 500m + 250m
		t.Errorf("CPU = %v, %v, want 0.98", got, err)
	}
	if got, err = CPU(context.Background(), c, nil); got != 0 || err != nil {
		t.Errorf("no namespaces = %v, %v", got, err)
	}
}

func TestCPUForbidden(t *testing.T) {
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("forbidden")
		}}).Build()
	if _, err := CPU(context.Background(), c, []string{"a"}); err == nil {
		t.Error("expected an error, not a reservation of 0")
	}
}
