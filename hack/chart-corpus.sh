#!/usr/bin/env bash
# Render public Helm charts and check each with dangling-doctor, offline.
# Runs inside the builder pod (make charts); needs network access there.
#
# Fails if a chart has a BROKEN finding that is not listed in KNOWN below.
# KNOWN holds findings checked by hand and found to be real (upstream chart
# leftovers). Charts are not pinned, so new upstream versions can change the
# results; that is the point: new false alarms show up here first.
set -uo pipefail

HELM_VERSION=v3.22.1
export PATH=/cache/bin:$PATH HELM_CACHE_HOME=/cache/helm/cache HELM_CONFIG_HOME=/cache/helm/config HELM_DATA_HOME=/cache/helm/data
OUT=/cache/corpus
mkdir -p "$OUT" /cache/bin

if ! helm version --short 2>/dev/null | grep -q "^$HELM_VERSION"; then
  tmp=$(mktemp -d)
  arch=$(uname -m | sed 's/aarch64/arm64/; s/x86_64/amd64/')
  tgz=helm-$HELM_VERSION-linux-$arch.tar.gz
  (cd "$tmp" && curl -sSfLO "https://get.helm.sh/$tgz" &&
    curl -sSfL "https://get.helm.sh/$tgz.sha256sum" | sha256sum -c - >/dev/null &&
    tar -xzf "$tgz" && mv "linux-$arch/helm" /cache/bin/helm) || { echo "helm install failed"; exit 2; }
  rm -rf "$tmp"
fi

# Findings known to be real: "<chart> <owner> <field path>".
KNOWN='
gitea PodDisruptionBudget/gitea/gitea-postgresql-ha-postgresql-witness spec.selector
kafka PodDisruptionBudget/kafka/kafka-broker spec.selector
'

repos='
ingress-nginx https://kubernetes.github.io/ingress-nginx
prometheus-community https://prometheus-community.github.io/helm-charts
jetstack https://charts.jetstack.io
argo https://argoproj.github.io/argo-helm
grafana https://grafana.github.io/helm-charts
traefik https://traefik.github.io/charts
kyverno https://kyverno.github.io/kyverno
hashicorp https://helm.releases.hashicorp.com
metrics-server https://kubernetes-sigs.github.io/metrics-server
harbor https://helm.goharbor.io
istio https://istio-release.storage.googleapis.com/charts
cilium https://helm.cilium.io
projectcalico https://docs.tigera.io/calico/charts
longhorn https://charts.longhorn.io
vmware-tanzu https://vmware-tanzu.github.io/helm-charts
kedacore https://kedacore.github.io/charts
elastic https://helm.elastic.co
jenkins https://charts.jenkins.io
gitea https://dl.gitea.com/charts
apache-airflow https://airflow.apache.org
strimzi https://strimzi.io/charts
nats https://nats-io.github.io/k8s/helm/charts
fluxcd-community https://fluxcd-community.github.io/helm-charts
cnpg https://cloudnative-pg.github.io/charts
crossplane-stable https://charts.crossplane.io/stable
kong https://charts.konghq.com
fluent https://fluent.github.io/helm-charts
vector https://helm.vector.dev
eks https://aws.github.io/eks-charts
dapr https://dapr.github.io/helm-charts
spark-operator https://kubeflow.github.io/spark-operator
'
echo "$repos" | while read -r name url; do [ -n "$name" ] && helm repo add "$name" "$url" >/dev/null 2>&1; done
helm repo update >/dev/null 2>&1

# name chart namespace [helm flags...]
charts='
ingress-nginx ingress-nginx/ingress-nginx ingress-nginx
kps prometheus-community/kube-prometheus-stack monitoring
prometheus prometheus-community/prometheus monitoring
cert-manager jetstack/cert-manager cert-manager
argocd argo/argo-cd argocd
argo-rollouts argo/argo-rollouts argo-rollouts
argo-workflows argo/argo-workflows argo
grafana grafana/grafana monitoring
traefik traefik/traefik traefik
kyverno kyverno/kyverno kyverno
vault hashicorp/vault vault
consul hashicorp/consul consul
metrics-server metrics-server/metrics-server kube-system
harbor harbor/harbor harbor
istiod istio/istiod istio-system
cilium cilium/cilium kube-system
tigera projectcalico/tigera-operator tigera-operator
longhorn longhorn/longhorn longhorn-system
velero vmware-tanzu/velero velero
keda kedacore/keda keda
eck elastic/eck-operator elastic-system
jenkins jenkins/jenkins jenkins
gitea gitea/gitea gitea
airflow apache-airflow/airflow airflow
strimzi strimzi/strimzi-kafka-operator kafka
nats nats/nats nats
flux2 fluxcd-community/flux2 flux-system
cnpg cnpg/cloudnative-pg cnpg-system
crossplane crossplane-stable/crossplane crossplane-system
kong kong/kong kong
fluent-bit fluent/fluent-bit logging
vector vector/vector vector --set role=Agent
awslb eks/aws-load-balancer-controller kube-system --set clusterName=c
dapr dapr/dapr dapr-system
spark spark-operator/spark-operator spark
postgresql oci://registry-1.docker.io/bitnamicharts/postgresql db
redis oci://registry-1.docker.io/bitnamicharts/redis cache
wordpress oci://registry-1.docker.io/bitnamicharts/wordpress blog
rabbitmq oci://registry-1.docker.io/bitnamicharts/rabbitmq mq
mongodb oci://registry-1.docker.io/bitnamicharts/mongodb db
kafka oci://registry-1.docker.io/bitnamicharts/kafka kafka
minio oci://registry-1.docker.io/bitnamicharts/minio minio
keycloak oci://registry-1.docker.io/bitnamicharts/keycloak keycloak
'

checked=0 failed=0 unexpected=0
while read -r name chart ns flags; do
  [ -z "$name" ] && continue
  # shellcheck disable=SC2086 # flags are words
  render() { helm template "$name" "$chart" -n "$ns" --include-crds $flags >"$OUT/$name.yaml" 2>"$OUT/$name.err"; }
  if ! render && ! { sleep 3; render; }; then # one retry: chart downloads flake
    echo "render failed: $name: $(grep -m1 -i error "$OUT/$name.err")"
    failed=$((failed + 1))
    continue
  fi
  checked=$((checked + 1))
  kubectl-dangling_doctor -f "$OUT/$name.yaml" -n "$ns" >"$OUT/$name.txt" 2>"$OUT/$name.warn"
  code=$?
  if [ "$code" -ge 2 ]; then
    echo "ERROR $name: $(head -1 "$OUT/$name.warn")"
    unexpected=$((unexpected + 1))
    continue
  fi
  printf '%-16s %s\n' "$name" "$(tail -1 "$OUT/$name.txt")"
  # One line per BROKEN finding: owner and field path (table columns 2, 3).
  awk '$1 == "BROKEN" { print $2, $3 }' "$OUT/$name.txt" |
    while read -r owner path; do
      if printf '%s\n' "$KNOWN" | grep -qxF "$name $owner $path"; then
        echo "  known:      $owner $path"
      else
        echo "  UNEXPECTED: $owner $path"
      fi
    done | tee -a "$OUT/unexpected.$$"
done <<<"$charts"

n=$(grep -c UNEXPECTED "$OUT/unexpected.$$" 2>/dev/null)
unexpected=$((unexpected + ${n:-0}))
rm -f "$OUT/unexpected.$$"
echo
echo "$checked charts checked, $failed did not render, $unexpected unexpected BROKEN findings or errors"
[ "$checked" -gt 0 ] || { echo "no chart rendered: check the network"; exit 2; }
[ "$unexpected" -eq 0 ]
