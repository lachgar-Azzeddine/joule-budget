#!/usr/bin/env bash
# quickstart.sh: joule-budget on a local kind cluster, in a few minutes.
#
# Creates a kind cluster with cert-manager, Capsule (tenants), VictoriaMetrics (scraping the
# kubelet's cAdvisor CPU metrics) and joule-budget, then one tenant running a
# CPU-hungry pod with a tiny budget. Watch it go over budget and fall asleep:
#
#   kubectl get energybudgets -w
#
# There is no power meter on a laptop, so the cluster is assumed to draw a
# fixed CLUSTER_WATTS for its work, plus IDLE_WATTS at rest; on real hardware, point --cluster-power-query at Kepler.
# Requires docker, kind, kubectl and helm. Delete with: kind delete cluster --name joule
set -euo pipefail

CLUSTER=${CLUSTER:-joule}
CLUSTER_WATTS=${CLUSTER_WATTS:-30}
IDLE_WATTS=${IDLE_WATTS:-5}
CPUS=$(docker info --format '{{.NCPU}}')
IMAGE=${IMAGE:-ghcr.io/lachgar-azzeddine/joule-budget:main}
CERT_MANAGER_VERSION=v1.21.3
CAPSULE_VERSION=0.15.2
VM_VERSION=0.52.0
CHART=${CHART:-$(cd "$(dirname "$0")/.." && pwd)/charts/joule-budget}

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }

step "kind cluster $CLUSTER"
kind get clusters 2>/dev/null | grep -qx "$CLUSTER" || kind create cluster --name "$CLUSTER" --wait 120s
kubectl config use-context "kind-$CLUSTER" >/dev/null
if docker image inspect "$IMAGE" >/dev/null 2>&1; then kind load docker-image "$IMAGE" --name "$CLUSTER"; fi

step "cert-manager $CERT_MANAGER_VERSION (Capsule's webhook certificate)"
helm upgrade --install cert-manager cert-manager --repo https://charts.jetstack.io \
  --version "$CERT_MANAGER_VERSION" -n cert-manager --create-namespace \
  --set crds.enabled=true --wait --timeout 5m >/dev/null

step "Capsule $CAPSULE_VERSION (tenants)"
helm upgrade --install capsule capsule --repo https://projectcapsule.github.io/charts \
  --version "$CAPSULE_VERSION" -n capsule-system --create-namespace --wait --timeout 5m >/dev/null

step "VictoriaMetrics $VM_VERSION (cAdvisor CPU metrics)"
helm upgrade --install vm victoria-metrics-single --repo https://victoriametrics.github.io/helm-charts \
  --version "$VM_VERSION" -n monitoring --create-namespace --wait --timeout 5m -f - >/dev/null <<'EOF'
server:
  fullnameOverride: victoria-metrics
  persistentVolume:
    enabled: false
  scrape:
    enabled: true
    config:
      global:
        scrape_interval: 15s
      scrape_configs:
        - job_name: kubernetes-nodes-cadvisor
          scheme: https
          tls_config:
            ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
            insecure_skip_verify: true
          bearer_token_file: /var/run/secrets/kubernetes.io/serviceaccount/token
          kubernetes_sd_configs:
            - role: node
          metrics_path: /metrics/cadvisor
          honor_timestamps: false
          metric_relabel_configs:
            - source_labels: [__name__]
              regex: container_cpu_usage_seconds_total
              action: keep
EOF

step "joule-budget ($IMAGE)"
helm upgrade --install joule-budget "$CHART" -n joule-system --create-namespace \
  --set image.repository="${IMAGE%:*}" --set image.tag="${IMAGE##*:}" \
  --set prometheusURL=http://victoria-metrics.monitoring.svc:8428 \
  --set clusterPowerQuery="vector($CLUSTER_WATTS)" \
  --set idle.powerQuery="vector($IDLE_WATTS)" --set idle.machineCPUs="$CPUS" \
  --set idle.machinePowerQuery="vector($((CLUSTER_WATTS + IDLE_WATTS)))" \
  --set bindTenantRoleClusterWide=true --wait --timeout 3m >/dev/null

step "tenant demo: one namespace, a busy pod, a 2 Wh budget per hour"
kubectl apply -f - <<'EOF'
apiVersion: capsule.clastix.io/v1beta2
kind: Tenant
metadata:
  name: demo
spec:
  owners:
    - kind: User
      name: alice
EOF
kubectl wait tenant/demo --for=jsonpath='{.status.state}'=Active --timeout 60s >/dev/null
# Capsule gives a namespace to a tenant when one of its owners creates it
kubectl create namespace demo-app --as alice --as-group projectcapsule.dev
kubectl apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: busy
  namespace: demo-app
spec:
  replicas: 1
  selector:
    matchLabels: {app: busy}
  template:
    metadata:
      labels: {app: busy}
    spec:
      containers:
        - name: busy
          image: busybox:1.37
          command: ["sh", "-c", "while :; do :; done"]
          resources:
            limits: {cpu: 500m, memory: 16Mi}
---
apiVersion: joule.azzhomelab.tech/v1alpha1
kind: EnergyBudget
metadata:
  name: demo
spec:
  tenant: demo
  budget: "2"          # watt-hours per window
  window: 1h
  warnPercent: 50
  onExceeded: Sleep
EOF

cat <<EOF

Done. The first measurement comes about 2 minutes after the start of the
window (windows are aligned to UTC hours). Then:

  kubectl get energybudgets -w            # Within -> Warning -> Exceeded -> Sleeping
  kubectl -n demo-app get deploy busy     # scaled to 0 while asleep
  kubectl get tenant demo -o jsonpath='{.spec.cordoned}'

The tenant wakes up when the next hour starts. Raise the budget to wake it now:

  kubectl patch energybudget demo --type merge -p '{"spec":{"budget":"100"}}'
EOF
