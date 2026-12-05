#!/usr/bin/env bash
# Build and test inside a pod in the minikube VM instead of on the host.
#
#   hack/dev-vm.sh up                 create the builder pod
#   hack/dev-vm.sh run '<command>'    copy the source into the pod and run a shell command there
#   hack/dev-vm.sh pull <path>...     copy files or directories from the pod back to the host
#   hack/dev-vm.sh dangling [args]    build dangling-doctor in the pod and run it there with args;
#                                     stdin is passed through, so `-f -` works
#   hack/dev-vm.sh down               delete the builder pod, its cache and its RBAC
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CTX="${DANGLING_DEV_CONTEXT:-minikube}"
K=(kubectl --context "$CTX" -n dangling-dev)

sync_src() {
  "${K[@]}" exec builder -- sh -c 'find /src -mindepth 1 -maxdepth 1 -exec rm -rf {} +'
  COPYFILE_DISABLE=1 tar -C "$ROOT" --exclude .git --exclude ./bin --exclude ./dist -cf - . |
    "${K[@]}" exec -i builder -- tar -C /src -xf - 2>/dev/null
}

case "${1:-}" in
  up)
    kubectl --context "$CTX" apply -f "$ROOT/hack/dev-vm.yaml"
    "${K[@]}" wait --for=condition=Ready pod/builder --timeout=600s
    ;;
  run)
    shift
    sync_src
    "${K[@]}" exec builder -- sh -c "cd /src && $*"
    ;;
  dangling)
    shift
    sync_src
    "${K[@]}" exec builder -- sh -c 'cd /src && go build -o /cache/bin/kubectl-dangling_doctor ./cmd/kubectl-dangling_doctor'
    # No shell in between: arguments reach the binary exactly as given.
    if [ -t 0 ]; then
      exec "${K[@]}" exec builder -- /cache/bin/kubectl-dangling_doctor "$@"
    fi
    exec "${K[@]}" exec -i builder -- /cache/bin/kubectl-dangling_doctor "$@"
    ;;
  pull)
    shift
    "${K[@]}" exec builder -- tar -C /src -cf - "$@" | tar -C "$ROOT" -xf -
    ;;
  down)
    kubectl --context "$CTX" delete -f "$ROOT/hack/dev-vm.yaml" --ignore-not-found
    ;;
  *)
    sed -n '2,11p' "$0"; exit 2 ;;
esac
