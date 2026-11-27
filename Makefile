# Everything runs inside a pod in the minikube VM (hack/dev-vm.sh), so Go
# modules are never downloaded to the host. Use `make local-<target>` to run
# on the host instead.

.PHONY: vm-up vm-down test integration golden build lint local-test local-build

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
	hack/dev-vm.sh run 'go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run --build-tags integration ./...'

build:        ## build bin/kubectl-dangling for linux/arm64 inside the VM
	hack/dev-vm.sh run 'mkdir -p bin && CGO_ENABLED=0 go build -trimpath -o bin/kubectl-dangling ./cmd/kubectl-dangling'

local-test:
	go test -race ./...

local-build:
	go build -trimpath -o bin/kubectl-dangling ./cmd/kubectl-dangling
