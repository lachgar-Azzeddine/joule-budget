# joule-budget

An energy budget for each tenant of a multi-tenant Kubernetes cluster.

Quotas cap what a tenant may **hold** (CPU, memory, pods). Nothing caps what it
**spends** over time: a cluster left running all night costs the tenant
nothing. `joule-budget` gives each [Capsule](https://projectcapsule.dev) tenant
a budget in watt-hours per window, measures what it really uses, warns, and
puts the tenant to sleep when it runs out.

```console
$ kubectl get energybudgets
NAME   TENANT   USED (WH)   IDLE (WH)   BUDGET (WH)   USED %   AVG W    STATE      ACTION
demo   demo     2.246       0.042       2             112      13.210   Sleeping   Sleep
```

It can also show who answers for the energy a machine burns while doing nothing:
see [Idle power](#idle-power).

## Quickstart

On a laptop, with docker, [kind](https://kind.sigs.k8s.io), kubectl and helm:

```sh
git clone https://github.com/lachgar-Azzeddine/joule-budget && cd joule-budget
./hack/quickstart.sh
kubectl get energybudgets -w
```

The script creates a kind cluster with cert-manager, Capsule, VictoriaMetrics
and joule-budget (about 2 minutes), then a tenant `demo` running one busy pod
with a 2 Wh budget per hour. In about 7 minutes it goes `Within` → `Warning` →
`Sleeping`: its Deployment is scaled to 0 and the tenant is cordoned. Wake it
by raising the budget:

```sh
kubectl patch energybudget demo --type merge -p '{"spec":{"budget":"100"}}'
```

A laptop has no power meter, so the quickstart assumes the cluster draws a
fixed 30 W (`CLUSTER_WATTS`). Delete it with `kind delete cluster --name joule`.

## The EnergyBudget

```yaml
apiVersion: joule.azzhomelab.tech/v1alpha1
kind: EnergyBudget
metadata:
  name: demo
spec:
  tenant: demo             # Capsule Tenant
  budget: "5"              # watt-hours per window
  window: 24h              # aligned to UTC: a 24h window resets at 00:00 UTC
  warnPercent: 80
  onExceeded: Sleep        # or Warn
  virtualMachines: []      # optional: worker VMs whose whole energy is charged
  virtualMachineCPUs: 2    # vCPUs of each of them, to share idle power
  charge: Usage            # or UsageAndIdle
status:
  used: "1.912"
  usedPercent: 38
  averageWatts: "0.152"
  breakdown:
    hub: "0.441"
    virtualMachines: "1.471"
  state: Within            # Within | Warning | Exceeded | Sleeping
```

EnergyBudgets are cluster-scoped: the platform administrator sets them, not
the tenant. The controller raises an event at Warning and Exceeded, and exports
`joule_budget_used_watt_hours` and `joule_budget_watt_hours` per budget for
dashboards and alerts.

## How energy is measured

A tenant is charged in two places:

- **In the cluster**: the cluster's power times the tenant's share of the
  cluster's CPU time (cAdvisor `container_cpu_usage_seconds_total` of its
  namespaces' pods), integrated every minute over the window. The cluster's
  power is any PromQL expression in watts (`--cluster-power-query`):

  | Where the cluster runs | `--cluster-power-query` |
  |---|---|
  | Bare metal with [Kepler](https://sustainable-computing.io) | `kepler_node_cpu_watts{zone="package"}` |
  | One VM, Kepler on the hypervisor | empty, with `--hub-vm=<vm_name>` (the default) |
  | No power meter | `vector(30)`, a fixed estimate |

- **On its own worker VMs**, listed in `virtualMachines`: their whole energy,
  from Kepler's per-VM counters (`kepler_vm_cpu_joules_total`).

The metrics are read from any Prometheus-compatible API (Prometheus,
VictoriaMetrics).

## Idle power

A machine draws power even when nobody uses it. Usage does not show who that is
for: a tenant can hold half of the machine and use none of it. On our reference
machine, one tenant used 3.6 Wh in a day out of 289.4 Wh.

With `idle.powerQuery` and `idle.machineCPUs` set, each budget also reports the
tenant's share of the idle energy:

```
idle share = idle power x reserved CPU / machine CPUs
```

Reserved CPU is what the tenant's pods request, or use when that is more, plus
the vCPUs of its running `virtualMachines` (set `virtualMachineCPUs`). A
sleeping tenant reserves nothing.

```yaml
status:
  used: "3.630"
  idle:
    share: "7.490"         # Wh in this window
    reservedCPU: "2.230"
    sharePercent: "11.15"
    coveragePercent: 100   # part of the window that was measured
```

**Idle is only reported by default.** With `charge: UsageAndIdle` it also counts
against the budget: raise the budget first, or the tenant may go to sleep for
energy it never used. When idle cannot be measured, `share` keeps its last value
(or stays empty) and the `IdleMeasured` condition says why.

### Measure your machine's idle power

No method we tried could find it from normal use: on the reference machine they
were 25% to 270% too high, because the machine is never really idle. So measure it:

1. Stop everything that is not the operating system (VMs, or drain the node).
2. Wait a minute, then read the energy counter:
   `E1=$(sudo cat /sys/class/powercap/intel-rapl:0/energy_uj)`
3. Wait 60 seconds and read it again as `E2`.
4. Idle power in watts is `(E2 - E1) / 60000000`. Repeat, and keep the average.
5. Start everything again and set the value, here 2.8 W on a 20-thread CPU:

```yaml
idle:
  powerQuery: clamp_max(sum(rate(kepler_node_cpu_idle_joules_total{zone="package"}[2m])), 2.8)
  machineCPUs: 20
  machinePowerQuery: sum(rate(kepler_node_cpu_joules_total{zone="package"}[2m]))
```

`clamp_max` keeps idle from being charged twice: Kepler's active power already
contains part of it when the CPU is busy. For the same reason, on bare metal set
`clusterPowerQuery` to `kepler_node_cpu_active_watts{zone="package"}`, because
`kepler_node_cpu_watts` already spreads idle by usage.

### Where every watt goes

`machinePowerQuery` adds `joule_machine_watts{part}`, four parts that add up to
the machine's measured power: `used` by tenants, `idle_tenants`,
`idle_unallocated`, and `platform` (everything else, other VMs included).
`joule_budget_idle_watt_hours` holds each tenant's idle share.

Limits: one VM size per tenant, declared and not discovered; CPU package power
only; tenants without an EnergyBudget are part of `platform`.

## Sleep and wake

With `onExceeded: Sleep`, a tenant over budget sleeps until the next window:

- its Deployments and StatefulSets are scaled to 0, except those a controller
  owns;
- its [Kamaji](https://kamaji.clastix.io) `TenantControlPlane`s, if any, are
  scaled to 0 (Kamaji reports them `Sleeping`);
- its Capsule Tenant is cordoned, so its owners cannot create or change anything.

Each object keeps its replicas in the `joule.azzhomelab.tech/replicas-before-sleep`
annotation, and waking restores exactly what was there. The tenant wakes when
the next window starts, or as soon as it is back under budget (budget raised,
`onExceeded: Warn`). While asleep, anything scaled up again is scaled back
down: Capsule's cordon does not cover the `scale` subresource. A tenant an
administrator cordoned by hand stays cordoned.

## Install

```sh
helm install joule-budget oci://ghcr.io/lachgar-azzeddine/charts/joule-budget --version 0.2.0 \
  -n joule-system --create-namespace \
  --set prometheusURL=http://prometheus.monitoring.svc:9090 \
  --set clusterPowerQuery='kepler_node_cpu_watts{zone="package"}'
```

Upgrading from 0.1.0: Helm does not update CRDs, so update this one first.

```sh
kubectl apply -f https://raw.githubusercontent.com/lachgar-Azzeddine/joule-budget/v0.2.0/charts/joule-budget/crds/joule.azzhomelab.tech_energybudgets.yaml
```

Requirements: Capsule, kubelet cAdvisor metrics in a Prometheus-compatible API,
and a source of power (Kepler, or a fixed estimate).

The chart gives the controller cluster-wide rights only on EnergyBudgets,
Tenants (to read and cordon them) and events. The rights to scale workloads and
TenantControlPlanes, and to read pods, are in the `joule-budget-tenant` ClusterRole, which the
chart does not bind: bind it in each tenant namespace, for instance with a
Capsule `GlobalTenantResource` holding a RoleBinding, so the controller can
touch nothing outside tenants (or set `bindTenantRoleClusterWide=true`, as the
quickstart does).

The image and the chart are signed keylessly by this repository's CI with
cosign, with SLSA build provenance attached. For a release:

```sh
for ref in ghcr.io/lachgar-azzeddine/joule-budget:0.2.0 ghcr.io/lachgar-azzeddine/charts/joule-budget:0.2.0; do
  cosign verify "$ref" \
    --certificate-identity https://github.com/lachgar-Azzeddine/joule-budget/.github/workflows/ci.yaml@refs/tags/v0.2.0 \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
```

## Powering VMs off (Proxmox VE)

With `power.enabled`, a sleeping tenant's worker VMs are also shut down
through the Proxmox VE API, and started again on wake. The controller only
touches VMs listed in the budget **and** tagged `tenant-<tenant>` in Proxmox,
and only restarts the VMs it shut down itself (`status.poweredOff`).

The Proxmox API token never sits in Kubernetes: the controller fetches a
JWT-SVID from SPIRE (its SPIFFE ID), logs in to OpenBao's jwt auth with it,
reads the token, revokes the OpenBao token, and keeps the Proxmox token in
memory for 10 minutes. The Proxmox API certificate is verified against
Proxmox's own CA. Give the token a role with only `VM.PowerMgmt` and
`VM.Audit`, on a pool holding the tenant VMs.

## Development

```sh
make test     # unit tests + envtest
make lint
make run      # against the current kubeconfig; PROMETHEUS_URL=http://...
docker build -t joule-budget:dev . && IMAGE=joule-budget:dev ./hack/quickstart.sh
```

## License

Apache 2.0
