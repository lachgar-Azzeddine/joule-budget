# v0.2 build plan: idle power

Spec: [2026-12-27-idle-power.md](2026-12-27-idle-power.md). Every task is test first and ends with
a commit. Without `--idle-power-query` and `--machine-cpus`, behaviour must stay that of v0.1.

## 1. The rule (`internal/energy/idle.go`)

- `Prometheus.Lookup(ctx, query, at) (value float64, found bool, err error)`: an empty result, NaN
  or infinity is "not found". `Scalar` does not change.
- `Share(reserved, cpus float64) float64`: 0 to 1.
- `IdleMeter{Querier, Power, MachineCPUs, Step}.Measure(ctx, Reservation, start, end) (IdleSample, bool, error)`
  with `Reservation{Namespaces, Requests, VirtualMachines, VirtualMachineCPUs}` and
  `IdleSample{Joules, Reserved, Share, Seconds}`. `Seconds` is the time that had power data.
- `Split(total, used, idle float64, shares []float64) (Parts, error)` for the energy map.
- Tests: 2.23/20 at 2.8 W for a day = 7.49 Wh; cap; max(request, usage); stopped VM; half the gap
  without data; no data; property test on `Split`.

## 2. Reserved CPU (`internal/reserve`)

- `CPU(ctx, client.Reader, namespaces) (float64, error)`: `PodRequests` of scheduled, unfinished pods.
- Tests: init container, overhead, pending, finished, other namespace.

## 3. API and accumulator (`api/v1alpha1`, `internal/controller/idle.go`)

- `spec.charge` (Usage, UsageAndIdle), `spec.virtualMachineCPUs`, `status.idle`, condition
  `IdleMeasured`, column `Idle (Wh)`, metric `joule_budget_idle_watt_hours`.
- `status.idle` also holds `joules`, `measuredSeconds` and `measuredUntil`. Coverage is measured
  time over time since the window began, so a budget created late shows a low coverage.
- `measuredUntil` only moves when there was data. The next measurement covers the gap.
- Tests: 1440 steps without drift, gap, new window, restart, failure keeps the old value and never
  blocks a wake, v0.1 status unchanged, UsageAndIdle sleeps, missing VM CPUs is "unknown".

## 4. Energy map (`internal/controller/machine.go`)

- A leader-only loop exporting `joule_machine_watts{part}` from 5-minute averages. One budget per
  tenant (first by name). Any failure removes the metric.

## 5. Wiring

- Flags, chart values, pods `get, list` in `joule-budget-tenant`, README, quickstart.
- `make generate manifests lint test build`, `helm template` with and without idle.

## 6. Proof on the hub

- Run the quickstart, then one full UTC day on the hub against an independent PromQL calculation
  (within 5%). Only then tag v0.2.0.

## Inputs most likely to bite

- The idle query returns several series: an error that says so, not a random one.
- `virtualMachines` set without `virtualMachineCPUs`: "unknown" with a reason, not a small share.
- The controller lacks the pods right after an upgrade: "unknown", usage still measured.
- Two reconciles seconds apart: nothing counted twice.
- The clock moves back: nothing negative.
