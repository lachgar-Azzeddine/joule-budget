package energy

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/prometheus/common/model"
)

// Finder runs an instant query and returns the single value of its result.
// An empty result is not found: unlike a Querier, it tells "unknown" from 0.
type Finder interface {
	Lookup(ctx context.Context, query string, at time.Time) (value float64, found bool, err error)
}

// Reservation is what a tenant holds of the machine.
type Reservation struct {
	// Namespaces of the tenant in the cluster.
	Namespaces []string
	// Requests is the CPU requested by the pods of these namespaces, in cores.
	Requests float64
	// VirtualMachines of the tenant (Kepler vm_name); only running ones count.
	VirtualMachines []string
	// VirtualMachineCPUs is the number of vCPUs of each of them.
	VirtualMachineCPUs int32
}

// IdleSample is a tenant's share of the idle energy over some time.
type IdleSample struct {
	// Joules of idle energy the tenant answers for.
	Joules float64
	// Reserved CPU, in cores.
	Reserved float64
	// Share of the machine's CPUs, from 0 to 1.
	Share float64
	// Seconds that had power data. The rest is not in Joules.
	Seconds float64
}

// IdleMeter shares the machine's idle energy by reserved CPU.
type IdleMeter struct {
	Querier Finder
	// Power is a PromQL expression for the idle power, in watts, that is not
	// already charged as usage.
	Power string
	// MachineCPUs is the number of CPUs (hardware threads) of the machine.
	MachineCPUs float64
	// Step is the resolution of the power average.
	Step time.Duration
}

// Share is the part of the machine that is reserved, from 0 to 1.
func Share(reserved, cpus float64) float64 {
	if cpus <= 0 || reserved <= 0 {
		return 0
	}
	return math.Min(reserved/cpus, 1)
}

// Measure returns the tenant's share of the idle energy between start and end,
// or false when there is no power data (or less than one step to measure).
func (m IdleMeter) Measure(ctx context.Context, r Reservation, start, end time.Time) (IdleSample, bool, error) {
	step := int64(m.Step.Seconds())
	if step <= 0 {
		step = 60
	}
	rng := int64(end.Sub(start).Seconds())
	if rng < step {
		return IdleSample{}, false, nil
	}

	watts, found, err := m.Querier.Lookup(ctx, AverageQuery(m.Power, rng, step), end)
	if err != nil {
		return IdleSample{}, false, fmt.Errorf("idle power: %w", err)
	}
	samples, counted, err := m.Querier.Lookup(ctx, fmt.Sprintf(`count_over_time((%s)[%ds:%ds])`, m.Power, rng, step), end)
	if err != nil {
		return IdleSample{}, false, fmt.Errorf("idle power samples: %w", err)
	}
	if !found || !counted || samples <= 0 {
		return IdleSample{}, false, nil
	}

	covered := math.Min(samples/float64(rng/step), 1)
	s := IdleSample{Reserved: r.Requests, Seconds: covered * float64(rng)}
	if len(r.Namespaces) > 0 {
		used, _, err := m.Querier.Lookup(ctx, coresQuery(r.Namespaces, rng, step), end)
		if err != nil {
			return IdleSample{}, false, fmt.Errorf("used cpu: %w", err)
		}
		s.Reserved = math.Max(s.Reserved, used)
	}
	if len(r.VirtualMachines) > 0 {
		running, _, err := m.Querier.Lookup(ctx, runningQuery(r.VirtualMachines), end)
		if err != nil {
			return IdleSample{}, false, fmt.Errorf("running virtual machines: %w", err)
		}
		s.Reserved += running * float64(r.VirtualMachineCPUs)
	}
	s.Share = Share(s.Reserved, m.MachineCPUs)
	s.Joules = math.Max(watts, 0) * s.Seconds * s.Share
	return s, true, nil
}

// AverageQuery is the average of a power expression over the last rng seconds.
func AverageQuery(power string, rng, step int64) string {
	return fmt.Sprintf(`avg_over_time((%s)[%ds:%ds])`, power, rng, step)
}

// coresQuery is the average CPU used by the namespaces' pods, in cores. It
// averages the sum at each step: one rate over the whole range would count pods
// that ran one after the other as if they ran together.
func coresQuery(namespaces []string, rng, step int64) string {
	used := fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{namespace=~"%s",id=~"%s"}[2m])) or vector(0)`,
		anyOf(namespaces), podCgroups)
	return AverageQuery(used, rng, step)
}

// runningQuery counts the VMs that are running.
func runningQuery(vms []string) string {
	return fmt.Sprintf(`count(kepler_vm_cpu_watts{vm_name=~"%s",zone="package",state="running"})`, anyOf(vms))
}

// Parts is where the machine's power goes, in watts. The four parts add up to
// the total.
type Parts struct {
	// Used by the tenants.
	Used float64
	// IdleTenants is the idle power of the CPU the tenants reserve.
	IdleTenants float64
	// IdleUnallocated is the rest of the idle power.
	IdleUnallocated float64
	// Platform is everything else on the machine.
	Platform float64
	// Overcommitted is set when the tenants reserve more than the machine has.
	Overcommitted bool
}

// splitTolerance absorbs the noise between two averages of the same power.
const splitTolerance = 0.02

// Split divides the total power, given what tenants used, the idle power and
// each tenant's share of it.
func Split(total, used, idle float64, shares []float64) (Parts, error) {
	var share float64
	for _, s := range shares {
		share += s
	}
	p := Parts{Used: used, Overcommitted: share > 1}
	p.IdleTenants = idle * math.Min(share, 1)
	p.IdleUnallocated = idle - p.IdleTenants
	p.Platform = total - used - idle
	if p.Platform < -splitTolerance*total {
		return Parts{}, fmt.Errorf("used (%.2f W) and idle (%.2f W) are above the machine's %.2f W: check the power queries", used, idle, total)
	}
	p.Platform = math.Max(p.Platform, 0)
	return p, nil
}

// Lookup runs query at the given time; an empty result is not found.
func (p *Prometheus) Lookup(ctx context.Context, query string, at time.Time) (float64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, _, err := p.api.Query(ctx, query, at)
	if err != nil {
		return 0, false, err
	}
	return lookup(v)
}

func lookup(v model.Value) (float64, bool, error) {
	var f float64
	switch r := v.(type) {
	case model.Vector:
		if len(r) == 0 {
			return 0, false, nil
		}
		if len(r) > 1 {
			return 0, false, fmt.Errorf("expected one series, got %d", len(r))
		}
		f = float64(r[0].Value)
	case *model.Scalar:
		f = float64(r.Value)
	default:
		return 0, false, fmt.Errorf("unexpected result type %s", v.Type())
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, nil
	}
	return f, true, nil
}
