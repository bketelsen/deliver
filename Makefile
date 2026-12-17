NODE_MAJOR := $(shell node -p "process.versions.node.split('.')[0]" 2>/dev/null)
RUNNER := pipeline/node_modules/.bin/acp-runner

.PHONY: setup build fmt template lint test verify check ci sandbox

## setup: install acp-runner and the two ACP adapters, if the lock file is newer than they are
setup:
	@if [ ! pipeline/node_modules/.package-lock.json -nt pipeline/package-lock.json ]; then \
		npm ci --prefix pipeline --no-audit --no-fund && touch pipeline/node_modules/.package-lock.json; \
	fi

## build: build bin/deliver, which finds pipeline/ next to bin/
build: setup
	go build -o bin/deliver ./cmd/deliver

fmt:
	gofmt -w cmd internal

template:
	@if ! command -v node >/dev/null 2>&1; then echo "FAIL: make verify requires Node.js 22 or later and make; run: mise install"; exit 1; fi
	@if [ "$(NODE_MAJOR)" = "" ] || [ "$(NODE_MAJOR)" -lt 22 ]; then echo "FAIL: make verify requires Node.js 22 or later and make (found: $$(node --version 2>/dev/null || echo missing)); run: mise install"; exit 1; fi
	node scripts/check-template.mjs
	node --test test/*.test.mjs

lint: setup
	golangci-lint run
	shellcheck -S warning -x -P pipeline/scripts pipeline/scripts/*.sh
	$(RUNNER) lint pipeline/deliver.yaml pipeline/triage.yaml

## test: run the real pipeline with fake agents and a fake gh; no tokens, about 5 minutes
test: setup
	go test ./...

verify: template lint build test

check: verify

ci: verify
	@if [ -n "$(BASE)" ]; then node scripts/check-corrections.mjs --base "$(BASE)"; fi

## sandbox: test that the real Codex reviewer cannot leave its sandbox; needs a Codex login, uses tokens
sandbox: setup
	pipeline/scripts/test-sandbox.sh

# Hooks of installed add-ons (see addons/).
-include changelog.mk
