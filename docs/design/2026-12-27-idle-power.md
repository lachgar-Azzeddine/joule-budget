# v0.2: who pays for idle power

Status: approved on 2026-12-27

## Why

v0.1 charges a tenant for the energy its CPU time caused. On the reference machine that is a
small part of the bill. One full day (2026-12-25, UTC), i5-14500T running one hub VM and one
tenant worker VM:

| | Wh | |
|---|---|---|
| Whole CPU package | 289.4 | 100% |
| Tenant `atlas`, as v0.1 charges it | 3.6 | 1.3% |
| True idle (2.8 W, measured with every VM off) | 67.2 | 23.2% |
| Everything else: the platform | 218.6 | 75.5% |

v0.2 makes the other 98.7% visible and gives each tenant its fair part of the idle, without
changing what anybody is charged unless the administrator asks for it.

## Goals

- Report each tenant's share of true idle energy, next to what it used.
- Show where every measured watt goes, in parts that add up to the total.
- Let an administrator count idle against a budget, one budget at a time.
- Say "unknown" when idle cannot be measured. Never show an invented 0.

## Non-goals

- Finding the idle power automatically. Of the four methods tried on 28 days of data from this
  machine, the closest was 25% too high and the others 2 to 3.7 times too high. The
  administrator gives the value (see kepler#2822 for that discussion).
- Splitting the platform's cost between tenants. It is shown once, not billed.
- Money, carbon, DRAM, disk or wall power. The scope stays the CPU package.

It would be a failure if a tenant went to sleep because of idle it was never told about, or if
the same joule were charged twice.

## The rule

    idle share = idle power x reserved CPU / machine CPUs

**Reserved CPU** has two parts:

- in the cluster: max(CPU requests of the tenant's scheduled pods, CPU they really use)
- worker VMs: the vCPUs of those that are running

Sources:

- The SCI specification counts "all energy consumed by hardware reserved or provisioned, not
  just the hardware actually used". It uses reserved vCPUs as its example of a resource share,
  in the formula for embodied emissions; using it for idle energy is our choice.
- OpenCost defines workload cost as max(request, usage), and leaves distributing idle optional.
  OpenCost applies the max per container; we apply it to the tenant's total, which can be lower
  when one pod is over its request and another under.

CPU and not memory, because the measured power is the CPU package's.

For `atlas`: 2 vCPUs + 0.23 requested = 2.23 of 20 CPUs, 11.15%, or 7.49 Wh on that day.

A sleeping tenant reserves nothing: its pods are gone and its VMs are off. Its share goes back
to "unallocated". The machine's idle power itself does not drop.

### Not charging twice

Kepler's active power is `total x CPU usage`, so at high load it already contains part of the
idle. Idle is therefore limited to what Kepler left unattributed, in the query itself:

    clamp_max(sum(rate(kepler_node_cpu_idle_joules_total{zone="package"}[2m])), 2.8)

The reference machine is never that busy: over 28 days, 2-minute averages of the unattributed
power stayed above 10 W. A machine running near full load would be charged twice without it.

The query uses Kepler's energy counters, not `kepler_node_cpu_watts`: reading that gauge once a
minute misses spikes and was 2% low over a day, while the counters matched the exact energy.
If Kepler is down the query returns nothing, which means "unknown".

On bare metal, `--cluster-power-query` must then be `kepler_node_cpu_active_watts`, because
`kepler_node_cpu_watts` already spreads idle by usage. The README will say so.

## What the administrator sees

```console
$ kubectl get energybudgets
NAME    TENANT   USED (WH)   IDLE (WH)   BUDGET (WH)   USED %   STATE    ACTION
atlas   atlas    3.630       7.490       5             72       Within   Sleep
```

```yaml
spec:
  charge: Usage              # default, as in v0.1; or UsageAndIdle
  virtualMachines: [atlas-worker-141]
  virtualMachineCPUs: 2      # new: vCPUs of each listed VM
status:
  used: "3.630"              # unchanged meaning
  usedPercent: 72            # of what `charge` selects
  idle:
    share: "7.490"           # Wh in this window
    reservedCPU: "2.230"
    sharePercent: "11.15"
    coveragePercent: 100     # part of the window that was measured
  conditions:
    - type: IdleMeasured     # False, with a reason, when unknown
```

With `UsageAndIdle`, `atlas` would need 11.1 Wh on a normal day, so its budget of 5 would put it
to sleep every day. The README warns to raise the budget first.

New metrics:

- `joule_budget_idle_watt_hours{budget,tenant}`
- `joule_machine_watts{part="used|idle_tenants|idle_unallocated|platform"}`: averages of the last
  5 minutes. `platform` is the total minus the other three, so the parts always add up. It holds
  everything not charged to a tenant with a budget, including other VMs. A result below zero
  means wrong queries: it is logged and the metric is not exported.

## Settings

| Flag / chart value | Example |
|---|---|
| `--idle-power-query` / `idle.powerQuery` | the `clamp_max` query above |
| `--machine-cpus` / `idle.machineCPUs` | `20` |
| `--machine-power-query` / `idle.machinePowerQuery` | `sum(rate(kepler_node_cpu_joules_total{zone="package"}[2m]))`, optional, only for `joule_machine_watts` |

Without the first two nothing changes from v0.1. An upgrade alone changes no number, state or
sleep decision.

## Approaches

The open question is how to know what was reserved over time: requests are not in the metrics
kubelet exposes, and this cluster has no kube-state-metrics.

- **A. Add up in the budget's status (chosen).** At each measurement, add the energy since the
  last one, using the reservation read from the API. No new dependency, survives restarts, works
  in the quickstart. It cannot be recomputed later from the metrics.
- **B. Require kube-state-metrics.** Everything stays one PromQL query, but every user must
  install and scrape it, and it knows nothing about the VMs.
- **C. Export the reservation as our own metric and query it back.** Recomputable, but wrong
  whenever the controller is not scraped, and a loop between the controller and its database.

## How it is built

- `internal/energy`: a pure function from (idle joules, reserved, machine CPUs) to a share, capped
  at 100%. `Scalar` returns 0 for an empty result today; idle needs a variant that tells empty
  from 0. `Meter.Measure` does not change.
- `internal/reserve`: sums effective pod requests with Kubernetes' own
  `k8s.io/component-helpers/resource.PodRequests` (init containers and overhead included), for
  pods that have a node and are not finished. Pods are read uncached, per tenant namespace.
- Running VMs are counted from Kepler (`state="running"`), so no hypervisor access is needed.
- **Accumulator**: `status.idle` keeps joules, not the rounded Wh. One minute of `atlas` is about
  0.005 Wh, and rounding it to three decimals each time would drift by up to 10%.
- **Gaps**: after a stop, the missing time uses the average idle power of the gap and the current
  reservation. Time without power data adds nothing and lowers `coveragePercent`.
- **Windows**: a new window starts from zero, a budget created mid-window counts from its creation.
- **Failure**: an idle error sets `IdleMeasured=False` and never blocks usage measurement, waking
  or sleeping. With `UsageAndIdle`, only idle already accumulated counts.
- **Rights**: one addition, `get, list` on pods, in the existing `joule-budget-tenant` role, so
  it stays limited to tenant namespaces.

## Limits

- `virtualMachineCPUs` is one size for all of a tenant's VMs, and is declared, not discovered.
- If VMs are overcommitted, shares can add up to more than the machine. `idle_tenants` is capped
  at the idle power and a warning is logged.
- 2.8 W is one machine and three 1-minute readings. Each user has to measure their own; the
  README will explain how, in five steps.

## Done when

1. Unit tests, written first: the rule, the cap, max(request, usage), rounding drift over 1440
   steps, gaps, new window, restart, empty versus zero, sleeping tenant.
2. A property test with random inputs: the four parts add up to the total and none is negative.
3. envtest: a v0.1 budget keeps the same status and state after the upgrade; `UsageAndIdle`
   exceeds and sleeps; an idle failure does not stop a wake.
4. The quickstart shows an idle share.
5. On the hub, one full day matches an independent PromQL calculation within 5%, before v0.2.0
   is tagged. `atlas` stays on `charge: Usage`.
