package energy

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
)

const testIdlePower = `clamp_max(sum(rate(kepler_node_cpu_idle_joules_total{zone="package"}[2m])), 2.8)`

// fakeFinder answers by substring; a query with no answer finds nothing.
type fakeFinder struct {
	answers map[string]float64
	fail    string // queries containing it fail
	queries []string
}

func (f *fakeFinder) Lookup(_ context.Context, q string, _ time.Time) (float64, bool, error) {
	f.queries = append(f.queries, q)
	if f.fail != "" && strings.Contains(q, f.fail) {
		return 0, false, errors.New("down")
	}
	for k, v := range f.answers {
		if strings.Contains(q, k) {
			return v, true, nil
		}
	}
	return 0, false, nil
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestShare(t *testing.T) {
	for _, tc := range []struct{ reserved, cpus, want float64 }{
		{2.23, 20, 0.1115},
		{0, 20, 0},
		{40, 20, 1}, // overcommitted
		{-1, 20, 0},
		{2, 0, 0},
	} {
		if got := Share(tc.reserved, tc.cpus); !near(got, tc.want) {
			t.Errorf("Share(%v, %v) = %v, want %v", tc.reserved, tc.cpus, got, tc.want)
		}
	}
}

func TestIdleMeasure(t *testing.T) {
	start := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	atlas := Reservation{Namespaces: []string{"atlas-k8s", "atlas-web"}, Requests: 0.23,
		VirtualMachines: []string{"atlas-worker-141"}, VirtualMachineCPUs: 2}
	const watts, samples, cores, vms = "avg_over_time((clamp_max", "count_over_time", "container_cpu_usage", "kepler_vm_cpu_watts"

	measure := func(t *testing.T, f *fakeFinder, r Reservation, d time.Duration) (IdleSample, bool) {
		t.Helper()
		s, ok, err := IdleMeter{Querier: f, Power: testIdlePower, MachineCPUs: 20, Step: time.Minute}.
			Measure(context.Background(), r, start, start.Add(d))
		if err != nil {
			t.Fatal(err)
		}
		return s, ok
	}

	t.Run("one day of atlas", func(t *testing.T) {
		s, ok := measure(t, &fakeFinder{answers: map[string]float64{watts: 2.8, samples: 1440, cores: 0.044, vms: 1}}, atlas, 24*time.Hour)
		if !ok || !near(s.Reserved, 2.23) || !near(s.Share, 0.1115) || !near(WattHours(s.Joules), 7.4928) || s.Seconds != 86400 {
			t.Errorf("sample = %+v, %v", s, ok)
		}
	})
	t.Run("usage above the requests counts", func(t *testing.T) {
		s, _ := measure(t, &fakeFinder{answers: map[string]float64{watts: 2.8, samples: 1, cores: 1.5, vms: 1}}, atlas, time.Minute)
		if !near(s.Reserved, 3.5) {
			t.Errorf("reserved = %v", s.Reserved)
		}
	})
	t.Run("a stopped VM reserves nothing", func(t *testing.T) {
		asleep := atlas
		asleep.Requests = 0
		s, ok := measure(t, &fakeFinder{answers: map[string]float64{watts: 2.8, samples: 1}}, asleep, time.Minute)
		if !ok || s.Reserved != 0 || s.Joules != 0 || s.Seconds != 60 {
			t.Errorf("sample = %+v, %v", s, ok)
		}
	})
	t.Run("time without power data is not counted", func(t *testing.T) {
		s, _ := measure(t, &fakeFinder{answers: map[string]float64{watts: 2, samples: 30, vms: 1}}, atlas, time.Hour)
		if s.Seconds != 1800 || !near(s.Joules, 2*1800*0.1115) {
			t.Errorf("sample = %+v", s)
		}
	})
	t.Run("an extra sample at the edge adds no time", func(t *testing.T) {
		if s, _ := measure(t, &fakeFinder{answers: map[string]float64{watts: 2, samples: 2, vms: 1}}, atlas, time.Minute); s.Seconds != 60 {
			t.Errorf("seconds = %v", s.Seconds)
		}
	})
	t.Run("a gap that is not a whole number of steps is counted whole", func(t *testing.T) {
		if s, _ := measure(t, &fakeFinder{answers: map[string]float64{watts: 2, samples: 1, vms: 1}}, atlas, 61*time.Second); s.Seconds != 61 {
			t.Errorf("seconds = %v, want 61", s.Seconds)
		}
	})
	t.Run("no power data is unknown", func(t *testing.T) {
		if s, ok := measure(t, &fakeFinder{answers: map[string]float64{vms: 1}}, atlas, time.Hour); ok {
			t.Errorf("sample = %+v", s)
		}
	})
	t.Run("too early, or a clock moving back", func(t *testing.T) {
		for _, d := range []time.Duration{30 * time.Second, 0, -time.Hour} {
			f := &fakeFinder{answers: map[string]float64{watts: 2.8, samples: 1}}
			if _, ok := measure(t, f, atlas, d); ok || len(f.queries) != 0 {
				t.Errorf("%s: measured, queries %v", d, f.queries)
			}
		}
	})
	t.Run("any failing query is an error", func(t *testing.T) {
		for _, fail := range []string{watts, samples, cores, vms} {
			f := &fakeFinder{answers: map[string]float64{watts: 2.8, samples: 1}, fail: fail}
			if _, ok, err := (IdleMeter{Querier: f, Power: testIdlePower, MachineCPUs: 20}).Measure(context.Background(), atlas, start, start.Add(time.Hour)); err == nil || ok {
				t.Errorf("%s: ok = %v, err = %v", fail, ok, err)
			}
		}
	})
}

func TestCoresQuery(t *testing.T) {
	// Averaged step by step: a single rate over the whole range would add up
	// pods that ran one after the other as if they ran together. A step
	// without pods counts as 0.
	got := coresQuery([]string{"a", "b"}, 300, 60)
	want := `avg_over_time((sum(rate(container_cpu_usage_seconds_total{namespace=~"^(a|b)$",id=~"` + podCgroups + `"}[2m])) or vector(0))[300s:60s])`
	if got != want {
		t.Errorf("coresQuery:\n got %s\nwant %s", got, want)
	}
}

func TestSplit(t *testing.T) {
	p, err := Split(12, 0.2, 2.8, []float64{0.1115})
	if err != nil || !near(p.IdleTenants, 0.3122) || !near(p.IdleUnallocated, 2.4878) || !near(p.Platform, 9) {
		t.Errorf("parts = %+v, %v", p, err)
	}
	if p, err = Split(12, 0, 2, []float64{0.8, 0.9}); err != nil || p.IdleTenants != 2 || p.IdleUnallocated != 0 || !p.Overcommitted {
		t.Errorf("overcommitted = %+v, %v", p, err)
	}
	if _, err = Split(5, 4, 2, nil); err == nil {
		t.Error("parts above the total must be an error")
	}
	if p, err = Split(10, 7.15, 2.9, nil); err != nil || p.Platform != 0 {
		t.Errorf("rounding noise = %+v, %v", p, err)
	}
}

func TestSplitAddsUp(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		total := r.Float64() * 500
		used := r.Float64() * total
		idle := r.Float64() * (total - used)
		shares := make([]float64, r.IntN(8))
		for i := range shares {
			shares[i] = r.Float64()
		}
		p, err := Split(total, used, idle, shares)
		if err != nil {
			t.Fatal(err)
		}
		if sum := p.Used + p.IdleTenants + p.IdleUnallocated + p.Platform; math.Abs(sum-total) > 1e-9*math.Max(total, 1) {
			t.Fatalf("parts of %v add up to %v: %+v", total, sum, p)
		}
		if min(p.Used, p.IdleTenants, p.IdleUnallocated, p.Platform) < 0 {
			t.Fatalf("negative part: %+v", p)
		}
	}
}

func TestLookupValue(t *testing.T) {
	if _, ok, err := lookup(model.Vector{}); ok || err != nil {
		t.Errorf("empty: %v, %v", ok, err)
	}
	if v, ok, _ := lookup(model.Vector{{Value: 0}}); !ok || v != 0 {
		t.Error("a real 0 must be found")
	}
	if _, ok, _ := lookup(model.Vector{{Value: model.SampleValue(math.NaN())}}); ok {
		t.Error("NaN must not be found")
	}
	if _, _, err := lookup(model.Vector{{}, {}}); err == nil {
		t.Error("two series must be an error")
	}
}
