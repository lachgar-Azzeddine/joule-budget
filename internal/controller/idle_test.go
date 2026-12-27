package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	joulev1alpha1 "github.com/lachgar-Azzeddine/joule-budget/api/v1alpha1"
	"github.com/lachgar-Azzeddine/joule-budget/internal/energy"
	"github.com/lachgar-Azzeddine/joule-budget/internal/sleep"
)

// fakeIdle charges watts x share for the time it is asked about.
type fakeIdle struct {
	watts, share float64
	covered      float64 // part of the time with data; 0 means none
	err          error
	got          energy.Reservation
	calls        int
}

func (f *fakeIdle) Measure(_ context.Context, r energy.Reservation, start, end time.Time) (energy.IdleSample, bool, error) {
	f.got = r
	f.calls++
	d := end.Sub(start).Seconds()
	if f.err != nil || f.covered == 0 || d < 60 {
		return energy.IdleSample{}, false, f.err
	}
	return energy.IdleSample{Joules: f.watts * f.share * d * f.covered, Seconds: d * f.covered, Share: f.share, Reserved: f.share * 20}, true, nil
}

func newBudget(t *testing.T, name, wh string, change func(*joulev1alpha1.EnergyBudgetSpec)) {
	t.Helper()
	tenant(t, name, name+"-web")
	eb := &joulev1alpha1.EnergyBudget{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: joulev1alpha1.EnergyBudgetSpec{Tenant: name, Budget: resource.MustParse(wh)}}
	if change != nil {
		change(&eb.Spec)
	}
	if err := k8s.Create(context.Background(), eb); err != nil {
		t.Fatal(err)
	}
}

// step reconciles with a new reconciler each time, as after a restart.
func step(t *testing.T, r EnergyBudgetReconciler, name string, now time.Time) joulev1alpha1.EnergyBudgetStatus {
	t.Helper()
	if r.Client == nil {
		r.Client = k8s
	}
	r.Now = func() time.Time { return now }
	if r.Meter == nil {
		r.Meter = &fakeMeter{}
	}
	if r.Pods == nil {
		r.Pods = r.Client
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatal(err)
	}
	var eb joulev1alpha1.EnergyBudget
	if err := r.Get(context.Background(), types.NamespacedName{Name: name}, &eb); err != nil {
		t.Fatal(err)
	}
	return eb.Status
}

func idleReason(s joulev1alpha1.EnergyBudgetStatus) string {
	c := meta.FindStatusCondition(s.Conditions, joulev1alpha1.ConditionIdleMeasured)
	if c == nil {
		return ""
	}
	return string(c.Status) + "/" + c.Reason
}

var midnight = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

func TestIdleOffIsV01(t *testing.T) {
	newBudget(t, "off", "5", nil)
	s := step(t, EnergyBudgetReconciler{Meter: &fakeMeter{usage: energy.Usage{Hub: 3600}}}, "off", midnight.Add(time.Hour))
	if s.Idle != nil || idleReason(s) != "" || s.Used != "1.000" || s.UsedPercent != 20 || s.State != joulev1alpha1.StateWithin {
		t.Errorf("status = %+v", s)
	}
}

func TestIdleOneDayWithoutDrift(t *testing.T) {
	// In memory: a real etcd takes minutes to write 1440 times.
	tnt := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"namespaces": []any{"day-web"}}}}
	tnt.SetGroupVersionKind(TenantGVK)
	tnt.SetName("day")
	eb := &joulev1alpha1.EnergyBudget{ObjectMeta: metav1.ObjectMeta{Name: "day"}, Spec: joulev1alpha1.EnergyBudgetSpec{
		Tenant: "day", Budget: resource.MustParse("5"), VirtualMachines: []string{"day-worker"}, VirtualMachineCPUs: 2}}
	c := fake.NewClientBuilder().WithScheme(k8s.Scheme()).WithObjects(tnt, eb).WithStatusSubresource(eb).Build()
	f := &fakeIdle{watts: 2.8, share: 0.1115, covered: 1}
	r := EnergyBudgetReconciler{Client: c, Idle: f}

	s := step(t, r, "day", midnight)
	if s.Idle == nil || s.Idle.Share != "" || idleReason(s) != "Unknown/Starting" {
		t.Errorf("before the first measurement: %+v, %s", s.Idle, idleReason(s))
	}
	for i := 1; i < 1440; i++ {
		s = step(t, r, "day", midnight.Add(time.Duration(i)*time.Minute))
	}
	// 2.8 W x 11.15 % x 23 h 59 min
	if s.Idle.Share != "7.488" || s.Idle.CoveragePercent != 100 || s.Idle.SharePercent != "11.15" || s.Idle.ReservedCPU != "2.230" {
		t.Errorf("idle = %+v", s.Idle)
	}
	if idleReason(s) != "True/Measured" || s.UsedPercent != 0 || s.State != joulev1alpha1.StateWithin {
		t.Errorf("idle must not be charged by default: %+v", s)
	}
	if f.got.VirtualMachineCPUs != 2 || len(f.got.VirtualMachines) != 1 || len(f.got.Namespaces) != 1 {
		t.Errorf("reservation = %+v", f.got)
	}

	// A new window starts from its first second, not from the last measurement.
	s = step(t, r, "day", midnight.Add(24*time.Hour+time.Minute))
	if s.Idle.Joules != "18.732" || s.Idle.MeasuredSeconds != 60 {
		t.Errorf("new window: %+v", s.Idle)
	}
}

func TestIdleGapsAndFailures(t *testing.T) {
	newBudget(t, "gap", "5", nil)
	f := &fakeIdle{watts: 10, share: 0.1, covered: 1}
	r := EnergyBudgetReconciler{Idle: f}
	at := func(m int) time.Time { return midnight.Add(time.Duration(m) * time.Minute) }

	step(t, r, "gap", at(0))
	s := step(t, r, "gap", at(60))
	if s.Idle.Share != "1.000" {
		t.Fatalf("1 W for an hour = %+v", s.Idle)
	}
	// Seconds later (a spec change): nothing counted twice, nothing alarming.
	s = step(t, r, "gap", at(60).Add(10*time.Second))
	if s.Idle.Joules != "3600.000" || idleReason(s) != "True/Measured" {
		t.Errorf("too early: %+v, %s", s.Idle, idleReason(s))
	}
	// The database is down, then the power data is missing: old value, "unknown".
	f.err = errors.New("down")
	if s = step(t, r, "gap", at(70)); s.Idle.Share != "1.000" || idleReason(s) != "False/QueryFailed" {
		t.Errorf("query failed: %+v, %s", s.Idle, idleReason(s))
	}
	if !meta.IsStatusConditionTrue(s.Conditions, joulev1alpha1.ConditionMeasured) {
		t.Error("an idle failure must not hide the usage")
	}
	f.err, f.covered = nil, 0
	if s = step(t, r, "gap", at(90)); s.Idle.Share != "1.000" || idleReason(s) != "False/NoPowerData" || s.Idle.CoveragePercent != 66 {
		t.Errorf("no data: %+v, %s", s.Idle, idleReason(s))
	}
	// Back, with data for half of the missing hour.
	f.covered = 0.5
	if s = step(t, r, "gap", at(120)); s.Idle.Share != "1.500" || s.Idle.CoveragePercent != 75 || idleReason(s) != "True/Measured" {
		t.Errorf("after the gap: %+v, %s", s.Idle, idleReason(s))
	}
	// The clock moves back.
	if s = step(t, r, "gap", at(100)); s.Idle.Joules != "5400.000" || s.Idle.CoveragePercent > 100 {
		t.Errorf("clock back: %+v", s.Idle)
	}
	// Idle power is no longer configured.
	if s = step(t, EnergyBudgetReconciler{}, "gap", at(121)); s.Idle != nil || idleReason(s) != "" {
		t.Errorf("idle off: %+v, %s", s.Idle, idleReason(s))
	}
}

func TestIdleReservationUnknown(t *testing.T) {
	newBudget(t, "nocpus", "5", func(s *joulev1alpha1.EnergyBudgetSpec) { s.VirtualMachines = []string{"w"} })
	f := &fakeIdle{watts: 10, share: 0.1, covered: 1}
	step(t, EnergyBudgetReconciler{Idle: f}, "nocpus", midnight)
	s := step(t, EnergyBudgetReconciler{Idle: f}, "nocpus", midnight.Add(time.Hour))
	if s.Idle.Share != "" || idleReason(s) != "False/VirtualMachineCPUsMissing" || f.calls != 0 {
		t.Errorf("VMs without CPUs: %+v, %s", s.Idle, idleReason(s))
	}

	newBudget(t, "forbidden", "5", nil)
	pods := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("forbidden")
		}}).Build()
	r := EnergyBudgetReconciler{Idle: f, Pods: pods, Meter: &fakeMeter{usage: energy.Usage{Hub: 3600}}}
	step(t, r, "forbidden", midnight)
	s = step(t, r, "forbidden", midnight.Add(time.Hour))
	if s.Idle.Share != "" || idleReason(s) != "False/PodsUnavailable" || s.Used != "1.000" {
		t.Errorf("no right on pods: %+v, %s", s, idleReason(s))
	}
}

func TestIdleReadsPodRequests(t *testing.T) {
	newBudget(t, "pods", "5", nil)
	ctx := context.Background()
	if err := k8s.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "pods-web"}}); err != nil {
		t.Fatal(err)
	}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "pods-web"},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "web", Image: "web",
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("230m")}}}}}}
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	f := &fakeIdle{watts: 1, share: 0.1, covered: 1}
	step(t, EnergyBudgetReconciler{Idle: f}, "pods", midnight)
	step(t, EnergyBudgetReconciler{Idle: f}, "pods", midnight.Add(time.Minute))
	if f.got.Requests != 0.23 {
		t.Errorf("requests = %v", f.got.Requests)
	}
}

func TestChargeUsageAndIdle(t *testing.T) {
	newBudget(t, "both", "2", func(s *joulev1alpha1.EnergyBudgetSpec) {
		s.Charge, s.OnExceeded = joulev1alpha1.ChargeUsageAndIdle, joulev1alpha1.ActionSleep
	})
	f := &fakeIdle{watts: 10, share: 0.1, covered: 1}
	sl := sleep.Sleeper{Client: k8s}
	r := EnergyBudgetReconciler{Idle: f, Sleeper: sl, Meter: &fakeMeter{usage: energy.Usage{Hub: 1800}}}
	step(t, r, "both", midnight)
	s := step(t, r, "both", midnight.Add(time.Hour)) // 0.5 Wh used + 1 Wh idle
	if s.Used != "0.500" || s.UsedPercent != 75 || s.State != joulev1alpha1.StateWithin {
		t.Errorf("status = %+v", s)
	}
	if s = step(t, r, "both", midnight.Add(2*time.Hour)); s.State != joulev1alpha1.StateSleeping {
		t.Errorf("2.5 of 2 Wh: %s", s.State)
	}
	// Idle fails in the next window: the tenant must still wake up.
	f.err = errors.New("down")
	if s = step(t, r, "both", midnight.Add(24*time.Hour)); s.State != joulev1alpha1.StateWithin || s.SleepingSince != nil {
		t.Errorf("not woken: %+v", s)
	}

	newBudget(t, "unset", "2", func(s *joulev1alpha1.EnergyBudgetSpec) { s.Charge = joulev1alpha1.ChargeUsageAndIdle })
	if s = step(t, EnergyBudgetReconciler{}, "unset", midnight.Add(time.Hour)); idleReason(s) != "False/NotConfigured" {
		t.Errorf("charging idle without idle power: %s", idleReason(s))
	}
}
