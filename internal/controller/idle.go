package controller

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	joulev1alpha1 "github.com/lachgar-Azzeddine/joule-budget/api/v1alpha1"
	"github.com/lachgar-Azzeddine/joule-budget/internal/energy"
	"github.com/lachgar-Azzeddine/joule-budget/internal/reserve"
)

// IdleMeter measures a tenant's share of the idle energy between two instants;
// false when there is no power data, or too little time, to tell.
type IdleMeter interface {
	Measure(ctx context.Context, r energy.Reservation, start, end time.Time) (energy.IdleSample, bool, error)
}

// measureIdle adds the tenant's idle energy since the last measurement to the
// budget's status. The metrics do not say what was reserved in the past, so the
// sum lives in the status. A failure keeps the sum, and the next measurement
// covers the missing time.
func (r *EnergyBudgetReconciler) measureIdle(ctx context.Context, eb *joulev1alpha1.EnergyBudget, namespaces []string, windowStart, now time.Time) {
	if r.Idle == nil {
		eb.Status.Idle = nil
		meta.RemoveStatusCondition(&eb.Status.Conditions, joulev1alpha1.ConditionIdleMeasured)
		if eb.Spec.Charge == joulev1alpha1.ChargeUsageAndIdle {
			r.setIdleMeasured(eb, metav1.ConditionFalse, "NotConfigured", "charge is UsageAndIdle but the controller has no idle power query")
		}
		return
	}
	idle := eb.Status.Idle
	switch {
	case idle == nil || idle.MeasuredUntil == nil:
		// The past is unknown: start counting now.
		eb.Status.Idle = &joulev1alpha1.IdleStatus{MeasuredUntil: &metav1.Time{Time: now}}
		r.setIdleMeasured(eb, metav1.ConditionUnknown, "Starting", "waiting for the first measurement")
		return
	case idle.MeasuredUntil.Time.Before(windowStart):
		idle = &joulev1alpha1.IdleStatus{MeasuredUntil: &metav1.Time{Time: windowStart}}
		eb.Status.Idle = idle
	}
	defer func() { idle.CoveragePercent = coverage(idle.MeasuredSeconds, now.Sub(windowStart)) }()

	if len(eb.Spec.VirtualMachines) > 0 && eb.Spec.VirtualMachineCPUs == 0 {
		r.setIdleMeasured(eb, metav1.ConditionFalse, "VirtualMachineCPUsMissing", "set spec.virtualMachineCPUs to share idle energy with virtual machines")
		return
	}
	res, err := r.reservation(ctx, eb, namespaces)
	if err != nil {
		r.setIdleMeasured(eb, metav1.ConditionFalse, "PodsUnavailable", err.Error())
		return
	}
	from := idle.MeasuredUntil.Time
	s, ok, err := r.Idle.Measure(ctx, res, from, now)
	if err != nil {
		log.FromContext(ctx).Error(err, "measuring idle energy", "tenant", eb.Spec.Tenant)
		r.setIdleMeasured(eb, metav1.ConditionFalse, "QueryFailed", err.Error())
		return
	}
	if !ok {
		if now.Sub(from) >= 2*time.Minute {
			r.setIdleMeasured(eb, metav1.ConditionFalse, "NoPowerData", fmt.Sprintf("no idle power data since %s", from.UTC().Format(time.RFC3339)))
		}
		return
	}
	joules := idleJoules(eb) + s.Joules
	idle.Joules = energy.Format(joules)
	idle.Share = energy.Format(energy.WattHours(joules))
	idle.ReservedCPU = energy.Format(s.Reserved)
	idle.SharePercent = strconv.FormatFloat(s.Share*100, 'f', 2, 64)
	idle.MeasuredSeconds += int64(math.Round(s.Seconds))
	idle.MeasuredUntil = &metav1.Time{Time: now}
	r.setIdleMeasured(eb, metav1.ConditionTrue, "Measured", "")
}

// reservation is what the tenant holds of the machine now.
func (r *EnergyBudgetReconciler) reservation(ctx context.Context, eb *joulev1alpha1.EnergyBudget, namespaces []string) (energy.Reservation, error) {
	requests, err := reserve.CPU(ctx, r.Pods, namespaces)
	return energy.Reservation{
		Namespaces: namespaces, Requests: requests,
		VirtualMachines: eb.Spec.VirtualMachines, VirtualMachineCPUs: eb.Spec.VirtualMachineCPUs,
	}, err
}

// idleJoules is the idle energy measured so far in the window.
func idleJoules(eb *joulev1alpha1.EnergyBudget) float64 {
	if eb.Status.Idle == nil {
		return 0
	}
	j, err := strconv.ParseFloat(eb.Status.Idle.Joules, 64)
	if err != nil {
		return 0
	}
	return j
}

// coverage is the measured part of the elapsed time, in percent.
func coverage(measured int64, elapsed time.Duration) int32 {
	if elapsed < time.Second {
		return 0
	}
	return int32(min(float64(measured)/elapsed.Seconds()*100, 100))
}

func (r *EnergyBudgetReconciler) setIdleMeasured(eb *joulev1alpha1.EnergyBudget, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&eb.Status.Conditions, metav1.Condition{
		Type:               joulev1alpha1.ConditionIdleMeasured,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: eb.Generation,
	})
}
