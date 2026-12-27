package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	joulev1alpha1 "github.com/lachgar-Azzeddine/joule-budget/api/v1alpha1"
	"github.com/lachgar-Azzeddine/joule-budget/internal/energy"
)

// machineRange is the time the machine's power is averaged over.
const machineRange = 5 * time.Minute

var machineWatts = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "joule_machine_watts",
	Help: "Where the machine's power goes, in watts (5 minute average). The parts add up to the measured total: " +
		"used (by tenants), idle_tenants (idle power of the CPU they reserve), idle_unallocated, platform (everything else).",
}, []string{"part"})

func init() {
	metrics.Registry.MustRegister(machineWatts)
}

// MachineMap exports where the whole machine's power goes. It runs in the
// manager, on the leader only.
type MachineMap struct {
	Reconciler *EnergyBudgetReconciler
	Finder     energy.Finder
	// MachinePower and IdlePower are PromQL expressions in watts.
	MachinePower string
	IdlePower    string
}

// Start updates the metric until ctx is done.
func (m *MachineMap) Start(ctx context.Context) error {
	ticker := time.NewTicker(m.Reconciler.interval())
	defer ticker.Stop()
	for {
		m.update(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// update sets the metric, or removes it when a part is unknown.
func (m *MachineMap) update(ctx context.Context) {
	p, err := m.measure(ctx)
	if err != nil {
		machineWatts.Reset()
		if ctx.Err() == nil {
			log.FromContext(ctx).Error(err, "measuring the machine")
		}
		return
	}
	if p.Overcommitted {
		log.FromContext(ctx).Info("tenants reserve more CPU than the machine has; their idle power is capped")
	}
	machineWatts.WithLabelValues("used").Set(p.Used)
	machineWatts.WithLabelValues("idle_tenants").Set(p.IdleTenants)
	machineWatts.WithLabelValues("idle_unallocated").Set(p.IdleUnallocated)
	machineWatts.WithLabelValues("platform").Set(p.Platform)
}

func (m *MachineMap) measure(ctx context.Context) (energy.Parts, error) {
	r := m.Reconciler
	end := r.now()
	start := end.Add(-machineRange)

	total, err := m.average(ctx, "machine power", m.MachinePower, end)
	if err != nil {
		return energy.Parts{}, err
	}
	idle, err := m.average(ctx, "idle power", m.IdlePower, end)
	if err != nil {
		return energy.Parts{}, err
	}

	var budgets joulev1alpha1.EnergyBudgetList
	if err := r.List(ctx, &budgets); err != nil {
		return energy.Parts{}, err
	}
	// A tenant with several budgets counts once, with its first one by name.
	slices.SortFunc(budgets.Items, func(a, b joulev1alpha1.EnergyBudget) int { return strings.Compare(a.Name, b.Name) })
	var used float64
	var shares []float64
	seen := map[string]bool{}
	for i := range budgets.Items {
		eb := &budgets.Items[i]
		tenant := eb.Spec.Tenant
		if seen[tenant] {
			continue
		}
		seen[tenant] = true
		namespaces, err := r.tenantNamespaces(ctx, tenant)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return energy.Parts{}, err
		}
		u, err := r.Meter.Measure(ctx, energy.Tenant{Namespaces: namespaces, VirtualMachines: eb.Spec.VirtualMachines}, start, end)
		if err != nil {
			return energy.Parts{}, fmt.Errorf("tenant %s: %w", tenant, err)
		}
		used += u.Total() / machineRange.Seconds()

		if len(eb.Spec.VirtualMachines) > 0 && eb.Spec.VirtualMachineCPUs == 0 {
			return energy.Parts{}, fmt.Errorf("budget %s: virtualMachineCPUs is not set", eb.Name)
		}
		res, err := r.reservation(ctx, eb, namespaces)
		if err != nil {
			return energy.Parts{}, fmt.Errorf("tenant %s: %w", tenant, err)
		}
		s, ok, err := r.Idle.Measure(ctx, res, start, end)
		if err != nil {
			return energy.Parts{}, fmt.Errorf("tenant %s: %w", tenant, err)
		}
		if !ok {
			return energy.Parts{}, errors.New("no idle power data")
		}
		shares = append(shares, s.Share)
	}
	return energy.Split(total, used, idle, shares)
}

func (m *MachineMap) average(ctx context.Context, what, power string, at time.Time) (float64, error) {
	v, found, err := m.Finder.Lookup(ctx, energy.AverageQuery(power, int64(machineRange.Seconds()), 60), at)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	if !found {
		return 0, fmt.Errorf("%s: no data", what)
	}
	return v, nil
}
