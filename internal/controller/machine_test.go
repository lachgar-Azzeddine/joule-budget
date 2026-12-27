package controller

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	joulev1alpha1 "github.com/lachgar-Azzeddine/joule-budget/api/v1alpha1"
	"github.com/lachgar-Azzeddine/joule-budget/internal/energy"
)

type fakeFinder struct {
	total, idle float64
	missing     string
	err         error
}

func (f fakeFinder) Lookup(_ context.Context, q string, _ time.Time) (float64, bool, error) {
	if f.err != nil || (f.missing != "" && strings.Contains(q, f.missing)) {
		return 0, false, f.err
	}
	if strings.Contains(q, "machine_power") {
		return f.total, true, nil
	}
	return f.idle, true, nil
}

func TestMachineMap(t *testing.T) {
	var objs []client.Object
	for _, name := range []string{"a", "b"} {
		tnt := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"namespaces": []any{name + "-web"}}}}
		tnt.SetGroupVersionKind(TenantGVK)
		tnt.SetName(name)
		objs = append(objs, tnt)
	}
	// "a" has two budgets and "gone" has no tenant: each tenant counts once.
	for name, tenant := range map[string]string{"a-day": "a", "a-hour": "a", "b": "b", "gone": "gone"} {
		objs = append(objs, &joulev1alpha1.EnergyBudget{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: joulev1alpha1.EnergyBudgetSpec{Tenant: tenant, Budget: resource.MustParse("1")}})
	}
	c := fake.NewClientBuilder().WithScheme(k8s.Scheme()).WithObjects(objs...).Build()
	newMap := func(f fakeFinder) *MachineMap {
		return &MachineMap{
			// each tenant used 0.5 W over the 5 minutes, and holds 10 % of the machine
			Reconciler: &EnergyBudgetReconciler{Client: c, Pods: c, Meter: &fakeMeter{usage: energy.Usage{Hub: 150}},
				Idle: &fakeIdle{watts: 3, share: 0.1, covered: 1}, Now: func() time.Time { return midnight }},
			Finder: f, MachinePower: "machine_power", IdlePower: "idle_power",
		}
	}
	ctx := context.Background()

	m := newMap(fakeFinder{total: 12, idle: 3})
	p, err := m.measure(ctx)
	if err != nil || p.Used != 1 || math.Abs(p.IdleTenants-0.6) > 1e-9 || math.Abs(p.IdleUnallocated-2.4) > 1e-9 || p.Platform != 8 {
		t.Errorf("parts = %+v, %v", p, err)
	}
	m.update(ctx)
	if n := testutil.CollectAndCount(machineWatts); n != 4 {
		t.Errorf("%d series, want 4", n)
	}
	if v := testutil.ToFloat64(machineWatts.WithLabelValues("platform")); v != 8 {
		t.Errorf("platform = %v", v)
	}

	for name, f := range map[string]fakeFinder{
		"query fails":     {err: errors.New("down")},
		"no idle power":   {total: 12, missing: "idle_power"},
		"no total":        {idle: 3, missing: "machine_power"},
		"above the total": {total: 2, idle: 3},
	} {
		newMap(fakeFinder{total: 12, idle: 3}).update(ctx)
		newMap(f).update(ctx)
		if n := testutil.CollectAndCount(machineWatts); n != 0 {
			t.Errorf("%s: %d series left, want none", name, n)
		}
	}
}
