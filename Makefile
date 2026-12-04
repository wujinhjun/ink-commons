GO ?= go
NPM ?= npm
GORELEASER ?= goreleaser
GOLANGCI_LINT ?= golangci-lint
REVISION ?= $(shell git rev-parse --verify HEAD 2>/dev/null || printf development)
VERSION ?= development
INK_PACKAGE := $(shell sed -n 's/^module //p' go.mod)/internal/ink

.PHONY: build build-web web-deps web-typecheck web-build release-snapshot test test-race vet lint sqlc-check clean
build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "-X $(INK_PACKAGE).BuildRevision=$(REVISION) -X $(INK_PACKAGE).BuildVersion=$(VERSION)" -o bin/ink ./cmd/ink
	CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "-X main.buildRevision=$(REVISION) -X main.buildVersion=$(VERSION)" -o bin/ink-adapter-ccconnect ./cmd/ink-adapter-ccconnect
	CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "-X main.buildRevision=$(REVISION) -X main.buildVersion=$(VERSION)" -o bin/ink-adapter-webhook ./cmd/ink-adapter-webhook

web-deps:
	$(NPM) --prefix web ci --no-audit --no-fund

web-typecheck:
	$(NPM) --prefix web run typecheck

web-build: web-deps
	$(MAKE) web-typecheck
	$(NPM) --prefix web run build

build-web: web-build
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -tags embed_web -trimpath -buildvcs=false -ldflags "-X main.buildRevision=$(REVISION) -X main.buildVersion=$(VERSION)" -o bin/ink-web ./cmd/ink-web

release-snapshot: web-build
	$(GORELEASER) release --snapshot --clean

test:
	$(GO) test ./...

test-race:
	$(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...

lint:
	$(GOLANGCI_LINT) run

sqlc-check:
	./scripts/generate-sqlc.sh
	@status=$$(git status --porcelain --untracked-files=all -- internal/ink/statedb internal/execution/ledger/ledgerdb) && \
		if [ -n "$$status" ]; then printf '%s\n' "$$status"; exit 1; fi

clean:
	rm -rf bin dist web/dist
