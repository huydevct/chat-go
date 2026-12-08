# chat-go — common tasks. `make help` lists them.
SHELL := bash
NODES ?= http://127.0.0.1:8100,http://127.0.0.1:8101
IMAGE ?= chat-go:dev
USERS ?=
RATE ?= 5
# Settings the load tests need on the server side (fast password hashing,
# no per-connection send cap, no auth throttle, a bigger DB pool).
LOAD_ENV := BCRYPT_ROUNDS=4 WS_SEND_RATE=1000 WS_SEND_BURST=1000 AUTH_THROTTLE_PER_MINUTE=1000000 DB_MAX_CONNECTIONS=40

.PHONY: help up down observability env migrate stack stack-load stop test e2e lint vuln \
	loadtest-connections loadtest-throughput loadtest-biggroup chaos-gateway docker k8s-render k8s-validate

help: ## List targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-22s %s\n", $$1, $$2}'

up: ## Start Postgres, Valkey, Redpanda (compose)
	docker compose up -d --wait postgres valkey redpanda

observability: ## Start Prometheus (:9095), Grafana (:3005), Tempo
	docker compose --profile observability up -d

down: ## Stop compose services
	docker compose --profile observability down

env: ## Create .env with a fresh APP_KEY (once)
	@test -f .env || (cp .env.example .env && go run . key:generate)

migrate: ## Run database migrations
	go run . migrate --force

stack: up ## Two gateway nodes + relay + fanout + worker (scripts/devstack.sh)
	scripts/devstack.sh start

stack-load: up ## The stack, configured for load tests
	scripts/devstack.sh stop
	$(LOAD_ENV) scripts/devstack.sh start

stop: ## Stop the stack
	scripts/devstack.sh stop

test: ## Unit + feature tests (needs Postgres from `make up`)
	go test -race ./...

e2e: ## End-to-end tests against the running stack (make stack)
	CHAT_E2E_NODES=$(NODES) go test -tags e2e -count=1 -v ./tests/e2e/

lint: ## gofmt + go vet
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "$$out"; exit 1; fi
	go vet ./...
	go vet -tags e2e ./tests/e2e/

vuln: ## govulncheck
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

loadtest-connections: ## Open USERS (10000) connections, report RAM per connection
	go run ./cmd/loadtest connections -nodes $(NODES) -users $(or $(USERS),10000) -hold 30s -concurrency 200

loadtest-throughput: ## USERS/2 (400/2) senders at RATE msg/s each: msg/s and e2e latency
	go run ./cmd/loadtest throughput -nodes $(NODES) -users $(or $(USERS),400) -rate $(RATE) -for 30s -concurrency 100

loadtest-biggroup: ## One message to a group of USERS (5000) members
	go run ./cmd/loadtest biggroup -nodes $(NODES) -users $(or $(USERS),5000) -concurrency 200

chaos-gateway: ## SIGKILL gateway gw-b mid-load, assert 0 acknowledged messages lost
	go run ./cmd/loadtest chaos -nodes $(NODES) -users $(or $(USERS),1000) -rate 2 -for 30s -kill-after 12s \
		-kill-cmd 'scripts/devstack.sh kill gw-b' -concurrency 100
	$(LOAD_ENV) scripts/devstack.sh start

docker: ## Build the image
	docker build -t $(IMAGE) .

k8s-render: ## Render the k3s and production overlays
	kubectl kustomize deploy/k8s/overlays/k3s
	kubectl kustomize deploy/k8s/overlays/production

k8s-validate: ## Validate rendered manifests with kubeconform
	mkdir -p bin
	kubectl kustomize deploy/k8s/overlays/k3s > bin/k3s.yaml
	kubectl kustomize deploy/k8s/overlays/production > bin/prod.yaml
	docker run --rm -v $(CURDIR)/bin:/w ghcr.io/yannh/kubeconform:latest -strict -summary -ignore-missing-schemas /w/k3s.yaml /w/prod.yaml
