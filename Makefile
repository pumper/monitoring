# Module path is configured in exactly one place: go.mod (rename with `make rename-module MODULE_NEW=...`).
MODULE      := $(shell go list -m)
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS     := -s -w -X $(MODULE)/internal/agent.Version=$(VERSION) -X $(MODULE)/internal/buildinfo.Version=$(VERSION)
PROM_IMAGE  ?= prom/prometheus:v3.5.0
BINS        := monitoring-agent ingestion processor sip-kpi monitoring-report
GOLANGCI    ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.6.2

.PHONY: all build test race vet fmt lint promtool compose-config ci check-pbx dist accuracy throughput acceptance integration images rename-module

all: build

build:
	@mkdir -p bin
	@for b in $(BINS); do CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b || exit 1; done

vet:
	go vet ./...

fmt:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

test:
	go test ./...

race:
	go test -race -count=1 ./...

lint:
	$(GOLANGCI) run ./...

# Prometheus rule/config validation through the pinned prometheus image.
promtool:
	docker run --rm -v $(CURDIR)/deployments/server/prometheus:/etc/prometheus:ro --entrypoint promtool $(PROM_IMAGE) check config /etc/prometheus/prometheus.yml
	docker run --rm -v $(CURDIR)/deployments/server/prometheus:/p:ro --entrypoint promtool $(PROM_IMAGE) check rules /p/rules/recording.yml /p/rules/alerts.yml
	docker run --rm -v $(CURDIR)/deployments/server/prometheus:/p:ro -w /p/tests --entrypoint promtool $(PROM_IMAGE) test rules /p/tests/rules_test.yml

compose-config:
	cd deployments/server && docker compose --env-file ../../.env.example config -q

# Integration tests that need docker (postgres, nats, homer).
integration:
	MONITORING_INTEGRATION=1 go test -count=1 ./tests/integration/... ./deployments/server/grafana/...

accuracy:
	MONITORING_INTEGRATION=1 go test -count=1 -v ./tests/accuracy/...

throughput:
	MONITORING_INTEGRATION=1 go test -count=1 -run 'TestA4' -v ./tests/acceptance/...

# A1 (server unavailable), A4, A5 in-process; A3 runs only when A3_* points at a
# running compose stack (docs/runbooks/acceptance-automated.md).
acceptance:
	MONITORING_INTEGRATION=1 go test -count=1 -v -timeout 60m ./tests/acceptance/...

check-pbx:
	scripts/check-pbx-untouched.sh check

ci: fmt vet build race promtool compose-config

dist: build
	scripts/package-agent.sh $(VERSION)

images:
	docker build -f deployments/server/Dockerfile --build-arg VERSION=$(VERSION) -t monitoring/server:$(VERSION) .

rename-module:
	@test -n "$(MODULE_NEW)" || (echo "usage: make rename-module MODULE_NEW=example.com/x/monitoring"; exit 1)
	go mod edit -module $(MODULE_NEW)
	grep -rl '$(MODULE)' --include='*.go' . | xargs sed -i 's#$(MODULE)#$(MODULE_NEW)#g'
