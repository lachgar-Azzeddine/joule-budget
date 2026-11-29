# joule-budget

An energy budget for each tenant of a multi-tenant Kubernetes cluster.

Quotas cap what a tenant may **hold** (CPU, memory, pods). Nothing caps what it
**spends** over time: a cluster left running all night costs the tenant
nothing. `joule-budget` gives each [Capsule](https://projectcapsule.dev) tenant
a budget in watt-hours per window, measures what it really uses, warns, and
puts the tenant to sleep when it runs out.

```console
$ kubectl get energybudgets
NAME   TENANT   USED (WH)   BUDGET (WH)   USED %   AVG W   STATE     ACTION
demo   demo     1.217       2             60       1.498   Warning   Sleep
```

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
helm install joule-budget oci://ghcr.io/lachgar-azzeddine/charts/joule-budget --version 0.1.0 \
  -n joule-system --create-namespace \
  --set prometheusURL=http://prometheus.monitoring.svc:9090 \
  --set clusterPowerQuery='kepler_node_cpu_watts{zone="package"}'
```

Requirements: Capsule, kubelet cAdvisor metrics in a Prometheus-compatible API,
and a source of power (Kepler, or a fixed estimate).

The chart gives the controller cluster-wide rights only on EnergyBudgets,
Tenants (to read and cordon them) and events. The rights to scale workloads and
TenantControlPlanes are in the `joule-budget-tenant` ClusterRole, which the
chart does not bind: bind it in each tenant namespace, for instance with a
Capsule `GlobalTenantResource` holding a RoleBinding, so the controller can
touch nothing outside tenants (or set `bindTenantRoleClusterWide=true`, as the
quickstart does).

The image and the chart are signed keylessly by this repository's CI with
cosign, with SLSA build provenance attached. For a release:

```sh
for ref in ghcr.io/lachgar-azzeddine/joule-budget:0.1.0 ghcr.io/lachgar-azzeddine/charts/joule-budget:0.1.0; do
  cosign verify "$ref" \
    --certificate-identity https://github.com/lachgar-Azzeddine/joule-budget/.github/workflows/ci.yaml@refs/tags/v0.1.0 \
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
