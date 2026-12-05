# Testing dangling-doctor by hand on minikube

This guide takes about 10 minutes. You deploy a small app with four deliberate mistakes, watch the tool find them, replay Reddit's Pi Day upgrade, fix everything and get a clean run.

The tool is built and run **inside a pod in the minikube VM** (`hack/dev-vm.sh`), so no Go toolchain or modules touch your Mac. That pod has cluster-admin on minikube, so the tool sees the whole cluster.

All commands run from the repository root.

## 0. Start

```sh
minikube start
make vm-up                      # creates namespace dangling-dev with the builder pod (first time: ~1 min)
hack/dev-vm.sh dangling version # builds and prints: dangling-doctor dev
```

`hack/dev-vm.sh dangling <args>` copies the source into the pod, builds it, and runs `kubectl-dangling_doctor <args>` there. The exit code is passed through. When it is not 0, kubectl also prints `command terminated with exit code N` on stderr; that line comes from `kubectl exec`, not from the tool.

## 1. A clean cluster is clean

```sh
hack/dev-vm.sh dangling
```

Expected: `No dangling references found.`, exit code 0 (`echo $?`). minikube's own system objects should produce no findings. If they do, that's a false positive, so please note it.

## 2. Deploy the broken demo

```sh
kubectl apply -f examples/demo/00-namespace.yaml -f examples/demo/20-calico-bgppeer-crd.yaml
kubectl wait --for=condition=Established crd/bgppeers.crd.projectcalico.org
kubectl apply -f examples/demo/10-app.yaml -f examples/demo/30-bgppeer.yaml
```

kubectl accepts all of it. Now:

```sh
hack/dev-vm.sh dangling
echo "exit code: $?"
```

Expected (exit code 1):

```
SEVERITY  KIND/NAMESPACE/NAME                     FIELD PATH                                                  REFERENCE                                  REASON
BROKEN    BGPPeer/dangling-demo-route-reflectors  spec.peerSelector                                           Node: has(node-role.kubernetes.io/master)  selector matches no nodes; label node-role.kubernetes.io/master was removed in Kubernetes 1.24, use node-role.kubernetes.io/control-plane [calico-bgppeer-peer-selector]
BROKEN    Deployment/dangling-demo/shop           spec.template.spec.containers[0].envFrom[0].secretRef.name  Secret/shop-db-credentials                 Secret "shop-db-credentials" not found in namespace dangling-demo [secret-ref]
BROKEN    Ingress/dangling-demo/shop              spec.rules[0].http.paths[0].backend.service                 Service/shop:8080                          Service "shop" has no port 8080 (it has 80/http) [ingress-backend]
BROKEN    Service/dangling-demo/shop              spec.selector                                               Pod: app=shpo                              selector matches no pods in namespace dangling-demo [service-selector]

4 broken, 0 risky, 0 info.
```

Check that:
- the PodDisruptionBudget (which is correct) is **not** listed;
- there is **one** secret-ref finding on the Deployment, not one per Pod or ReplicaSet.

Try the other output formats and the namespace filter:

```sh
hack/dev-vm.sh dangling -n dangling-demo          # BGPPeer disappears: it is cluster-scoped
hack/dev-vm.sh dangling -o json | head -30
hack/dev-vm.sh dangling -o sarif | head -30
```

## 3. Replay the Pi Day upgrade

On a 1.23 cluster the control-plane node still carried the `master` label. Put it on the minikube node to recreate that state:

```sh
kubectl label node minikube node-role.kubernetes.io/master=
hack/dev-vm.sh dangling | grep BGPPeer            # nothing: the selector works today
hack/dev-vm.sh dangling --current-version 1.23 --target-version 1.24 | grep BGPPeer
```

Expected:

```
BROKEN    BGPPeer/dangling-demo-route-reflectors  spec.peerSelector  Node: has(node-role.kubernetes.io/master)  matches 1 node today but none after upgrading to 1.24: label node-role.kubernetes.io/master is removed in Kubernetes 1.24, use node-role.kubernetes.io/control-plane [upgrade-label-removed]
```

`--current-version` is needed only because minikube really runs a newer version. On a real cluster it comes from the API server. Without it you get a warning that 1.24 is not newer than the current version.

Remove the label again:

```sh
kubectl label node minikube node-role.kubernetes.io/master-
```

## 4. Offline mode (what CI runs)

No cluster access: manifests come in on stdin.

```sh
cat examples/demo/10-app.yaml | hack/dev-vm.sh dangling -f -
```

Expected: the same three app findings. `--assume-external Secret` makes the Secret finding go away, as you would want when Secrets come from a vault:

```sh
cat examples/demo/10-app.yaml | hack/dev-vm.sh dangling -f - --assume-external Secret
```

The Reddit configuration is caught offline too, without any Nodes:

```sh
cat examples/demo/30-bgppeer.yaml | hack/dev-vm.sh dangling -f - --target-version 1.24
```

Expected: `BROKEN ... upgrade-label-removed`.

The golden test cases are also good offline inputs:

```sh
hack/dev-vm.sh dangling -f test/golden/broken-app/input
hack/dev-vm.sh dangling -f test/golden/reddit-pi-day/input --target-version 1.24
hack/dev-vm.sh dangling -f test/golden/cilium/input
```

## 5. Snapshot

```sh
hack/dev-vm.sh dangling snapshot > /tmp/snap.json
grep -c demo-only /tmp/snap.json          # 0 after step 6: Secret values are never stored
```

A snapshot lets offline checks resolve against the real cluster's objects. Inside the pod, the repository is at `/src`, so to use a snapshot there, put it in the repo first:

```sh
cp /tmp/snap.json ./snap.json
cat examples/demo/10-app.yaml | hack/dev-vm.sh dangling -f - --snapshot snap.json
rm snap.json
```

## 6. Fix everything

```sh
kubectl apply -f examples/demo/fixed/fixes.yaml
hack/dev-vm.sh dangling
echo "exit code: $?"
```

Expected: `No dangling references found.`, exit code 0.

## 7. Suppressions

Break the Service again, then silence it:

```sh
kubectl -n dangling-demo patch service shop -p '{"spec":{"selector":{"app":"nope"}}}'
hack/dev-vm.sh dangling -n dangling-demo                       # BROKEN service-selector
kubectl -n dangling-demo annotate service shop dangling.io/ignore=service-selector
hack/dev-vm.sh dangling -n dangling-demo                       # "1 suppressed", exit 0
hack/dev-vm.sh dangling -n dangling-demo --show-suppressed     # BROKEN (suppressed)
```

## 8. Minimal permissions

Run as a service account that has only the shipped read-only ClusterRole:

```sh
kubectl apply -f deploy/clusterrole.yaml
kubectl -n kube-system create serviceaccount dangling-doctor
hack/dev-vm.sh dangling --as system:serviceaccount:kube-system:dangling-doctor
```

Expected: the same findings as before and no `cannot list` warnings. Now take Secrets away and see the tool degrade gracefully instead of failing:

```sh
kubectl get clusterrole dangling-doctor-reader -o json \
  | jq '.rules[0].resources -= ["secrets"]' | kubectl apply -f -
hack/dev-vm.sh dangling --as system:serviceaccount:kube-system:dangling-doctor -n dangling-demo
```

Expected: a `cannot list secrets` warning. Any Secret references are reported as INFO "not checked" rather than BROKEN.

## 9. Automated tests

```sh
make test          # unit, golden and race tests (~1 min)
make integration   # end-to-end against minikube itself (~10 s)
```

The integration test creates and removes its own namespaces, CRD, RBAC and a temporary node label.

## 10. Clean up

```sh
kubectl delete -f examples/demo/30-bgppeer.yaml -f examples/demo/00-namespace.yaml
kubectl delete -f examples/demo/20-calico-bgppeer-crd.yaml
kubectl delete -f deploy/clusterrole.yaml
kubectl -n kube-system delete serviceaccount dangling-doctor
make vm-down       # removes the builder pod, its module cache and its cluster-admin binding
```

## Optional: run the binary on your Mac as a kubectl plugin

This compiles the dependencies into a binary that then runs **on your host**. Skip it if you want third-party code to stay inside the VM.

```sh
hack/dev-vm.sh run 'CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o bin/kubectl-dangling_doctor ./cmd/kubectl-dangling_doctor'
hack/dev-vm.sh pull bin/kubectl-dangling_doctor
export PATH="$PWD/bin:$PATH"
kubectl dangling-doctor --context minikube
```
