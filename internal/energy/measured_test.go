package energy

import (
	"context"
	"testing"
	"time"
)

const (
	nodeRate   = `sum(rate(kepler_node_cpu_joules_total{zone="package"}[2m]))`
	activeRate = `sum(rate(kepler_node_cpu_active_joules_total{zone="package"}[2m]))`
	scale28    = `scalar(clamp_min(` + nodeRate + ` - 2.8, 0) / ` + activeRate + `)`
)

func TestMeasuredIdleQueries(t *testing.T) {
	m := MeasuredIdle(2.8)
	if got := m.MachinePower(); got != nodeRate {
		t.Errorf("MachinePower = %s", got)
	}
	if got, want := m.IdlePower(), `clamp_max(`+nodeRate+`, 2.8)`; got != want {
		t.Errorf("IdlePower:\n got %s\nwant %s", got, want)
	}
	if got, want := m.VMPower([]string{"hub"}), `sum(rate(kepler_vm_cpu_joules_total{vm_name=~"^(hub)$",zone="package",state="running"}[2m])) * `+scale28; got != want {
		t.Errorf("VMPower:\n got %s\nwant %s", got, want)
	}
}

func TestMeasureWithMeasuredIdle(t *testing.T) {
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	idle := MeasuredIdle(2.8)
	q := &fakeQuerier{answers: map[string]float64{"container_cpu": 10, "atlas-worker-141": 90}}
	m := Meter{Querier: q, ClusterPower: idle.VMPower([]string{"hub"}), Idle: idle, Step: time.Minute}
	u, err := m.Measure(context.Background(), Tenant{Namespaces: []string{"atlas-k8s"}, VirtualMachines: []string{"atlas-worker-141"}}, start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if u.Hub != 10 || u.VirtualMachines != 90 {
		t.Errorf("usage = %+v", u)
	}
	// The scale changes with the load, so it is applied minute by minute, never
	// to the window's total.
	want := `sum_over_time((` + idle.VMPower([]string{"atlas-worker-141"}) + `)[3600s:60s]) * 60`
	if len(q.queries) != 2 || q.queries[1] != want {
		t.Errorf("queries:\n got %v\nwant %s", q.queries, want)
	}
}
