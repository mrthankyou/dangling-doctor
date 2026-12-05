# Everything runs inside a pod in the minikube VM (hack/dev-vm.sh), so Go
# modules are never downloaded to the host. Use `make local-<target>` to run
# on the host instead.

.PHONY: vm-up vm-down test integration golden build lint charts local-test local-build

# Keep in step with the lint job in .github/workflows/ci.yaml.
GOLANGCI_LINT_VERSION := v2.15.0

vm-up:        ## create the builder pod in minikube
	hack/dev-vm.sh up

vm-down:      ## delete the builder pod, its cache and its RBAC
	hack/dev-vm.sh down

test:         ## unit, golden and race tests
	hack/dev-vm.sh run 'go vet ./... && go test -race -count=1 ./...'

integration:  ## end-to-end test against the minikube cluster itself
	hack/dev-vm.sh run 'DANGLING_CLUSTER=current go test -tags integration -count=1 -v ./test/integration'

golden:       ## rewrite test/golden/*/expected.* after an intended output change
	hack/dev-vm.sh run 'go test ./internal/cli -run TestGolden -update' && hack/dev-vm.sh pull test/golden

lint:         ## golangci-lint, including the integration test
	hack/dev-vm.sh run 'go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run --build-tags integration ./...'

charts:       ## render ~45 public Helm charts in the VM and check each; fails on unexpected BROKEN findings
	hack/dev-vm.sh run 'CGO_ENABLED=0 go build -o /cache/bin/kubectl-dangling_doctor ./cmd/kubectl-dangling_doctor && bash hack/chart-corpus.sh'

build:        ## build bin/kubectl-dangling_doctor for linux/arm64 inside the VM
	hack/dev-vm.sh run 'mkdir -p bin && CGO_ENABLED=0 go build -trimpath -o bin/kubectl-dangling_doctor ./cmd/kubectl-dangling_doctor'

local-test:
	go test -race ./...

local-build:
	go build -trimpath -o bin/kubectl-dangling_doctor ./cmd/kubectl-dangling_doctor
