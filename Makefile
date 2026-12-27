# Build and test automation for the server, which is the whole repository: the Go
# binaries live under cmd/, and the canvas frontend is a self-contained subtree
# under frontend/.
#
# Two binaries, both statically linked:
#   bin/comfyloft-server  the service (HTTP API, workflows, the canvas's websocket)
#   bin/comfyloft-mcp    the stdio bridge AlayaCore spawns to reach the canvas tools
#
# CGO is disabled for both. That is not a micro optimisation: a cgo build would
# reintroduce a libc dependency that breaks when the host is upgraded. Nothing in
# this module needs cgo, so the constraint costs us nothing.

GO      ?= go
BIN_DIR := bin
BIN     := $(BIN_DIR)/comfyloft-server
MCP_BIN := $(BIN_DIR)/comfyloft-mcp
SERVER_PKG := ./cmd/comfyloft-server
MCP_PKG     := ./cmd/comfyloft-mcp

# The frontend is a separate npm project under frontend/. `build` stays Go-only on
# purpose, so the bundle has its own entry points: `frontend-deps` installs,
# `frontend` builds, `frontend-check` typechecks, `frontend-test` runs its tests.
# `check` covers the Go half only, and nothing here runs both halves' gates at once —
# the canvas's own gate is `npm run check`, run from frontend/.
FRONTEND_DIR   := frontend
NPM            ?= npm
FRONTEND_STAMP := $(FRONTEND_DIR)/node_modules/.package-lock.json
# Every Go package lives under cmd/, internal/ or tools/. Listing them keeps the gates
# off the vendored frontend: `./...` would walk frontend/node_modules, and a
# stray .go file in a future npm package would then break `make check`.
PKGS    := ./cmd/... ./internal/... ./tools/...
GO_DIRS := cmd internal
GOFLAGS := -trimpath
LDFLAGS := -s -w

# Force a static, dependency-free binary for every target including tests.
export CGO_ENABLED := 0

.DEFAULT_GOAL := build
.PHONY: build run test fakecomfy fakecomfy-build fakecomfy-run test-race test-v vet fmt fmt-check lint check check-full deadcode verify-static size clean tidy frontend frontend-deps frontend-check frontend-test frontend-clean help

build: ## Compile both binaries into bin/
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $(BIN) $(SERVER_PKG)
	$(GO) build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $(MCP_BIN) $(MCP_PKG)
	@echo "built $(BIN) $(MCP_BIN)"

run: ## Run the server from source, serving the built canvas bundle
	WEB_DIR=$(FRONTEND_DIR)/dist $(GO) run $(SERVER_PKG)

frontend-deps: ## Install frontend dependencies when node_modules is missing or stale
	@if [ ! -f $(FRONTEND_STAMP) ] || [ $(FRONTEND_DIR)/package-lock.json -nt $(FRONTEND_STAMP) ]; then \
		echo "installing frontend dependencies ($(FRONTEND_DIR))"; \
		cd $(FRONTEND_DIR) && $(NPM) ci || exit 1; \
	else \
		echo "frontend dependencies up to date"; \
	fi

frontend: ## Build the canvas bundle into frontend/dist
	@$(MAKE) --no-print-directory frontend-deps
	cd $(FRONTEND_DIR) && $(NPM) run build
	@test -f $(FRONTEND_DIR)/dist/index.html || { echo "ERROR: frontend build produced no dist/index.html"; exit 1; }
	@echo "built $(FRONTEND_DIR)/dist"

frontend-check: ## Typecheck the frontend sources (tsc --noEmit)
	@$(MAKE) --no-print-directory frontend-deps
	cd $(FRONTEND_DIR) && $(NPM) run typecheck

# The canvas's tests are pure functions under frontend/tests: no browser, no bundle. They are not part of
# `check`, which is the Go half's gate; this target is the Makefile's door to them, so the whole set of
# commands a change needs is readable from one file (docs/server.md, Testing).
frontend-test: ## Run the canvas's unit tests (vitest)
	@$(MAKE) --no-print-directory frontend-deps
	cd $(FRONTEND_DIR) && $(NPM) test

frontend-clean: ## Remove the frontend build output
	rm -rf $(FRONTEND_DIR)/dist

test: ## Run the test suite
	$(GO) test $(PKGS)

# A ComfyUI stand-in, so the server can be run and driven without a GPU, a Python environment or a
# model on disk. It answers the ten routes and the one socket internal/comfy uses, derives its node
# catalogue from workflows/ so the availability scan reports the real graphs as installed, and
# renders generated images and synthesised audio (see tools/fakecomfy).
FAKECOMFY_PKG := ./tools/fakecomfy
FAKECOMFY_ADDR ?= 127.0.0.1:8188

fakecomfy: ## Run a fake ComfyUI on FAKECOMFY_ADDR (default 127.0.0.1:8188)
	$(GO) run $(FAKECOMFY_PKG) -addr $(FAKECOMFY_ADDR) -verbose

fakecomfy-build: ## Build the fake ComfyUI into bin/
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS) -o $(BIN_DIR)/fakecomfy $(FAKECOMFY_PKG)
	@echo "built $(BIN_DIR)/fakecomfy"

# The whole stack without ComfyUI: the fake on :8188 and the server pointed at it on :8190.
# A fake session keeps its own bookkeeping under tmp-fakecomfy/, a prefix .gitignore already reserves for
# local test artifacts. A run against a fake ComfyUI is not work: writing it into the repository's own
# data/tasks.json and canvases/ would put it beside the real ones, and "which of these are real?" is a
# question nobody should have to answer after a test session.
FAKECOMFY_STATE := tmp-fakecomfy

fakecomfy-run: ## Run a fake ComfyUI and the server against it, with its own scratch state
	@$(MAKE) --no-print-directory fakecomfy-build
	@$(MAKE) --no-print-directory frontend-deps
	@mkdir -p $(FAKECOMFY_STATE)/data $(FAKECOMFY_STATE)/canvases
	@echo "fake session state: $(FAKECOMFY_STATE)/ — data and canvases live there, not in the repository's own"
	@COMFY_URL=http://$(FAKECOMFY_ADDR) WEB_DIR=$(FRONTEND_DIR)/dist \
		./bin/fakecomfy -addr $(FAKECOMFY_ADDR) & \
	fake=$$!; \
	trap 'kill $$fake 2>/dev/null' EXIT; \
	sleep 1; \
	DATA_DIR=$(FAKECOMFY_STATE)/data CANVAS_ROOT=$(FAKECOMFY_STATE)/canvases \
	COMFY_URL=http://$(FAKECOMFY_ADDR) WEB_DIR=$(FRONTEND_DIR)/dist \
		$(GO) run $(SERVER_PKG)

# The Go half of frontend/scripts/check-exports.cjs: an exported identifier nothing outside its own file can
# reach, and a private function nothing but its own declaration mentions. `go vet` does not look at reachability,
# and no gate here runs a linter that would, so without this a function whose last caller a refactor removed
# stays behind, still compiling and still claiming a capability.
deadcode: ## Fail if a Go identifier is reachable only from its own file (exported) or its own body (private)
	@$(GO) run ./tools/deadcode

# The race detector needs cgo, so this target re-enables it for the test binary
# only. The shipped server stays CGO_ENABLED=0 and fully static.
test-race: ## Run the test suite with the race detector (needs a C toolchain)
	CGO_ENABLED=1 $(GO) test -race $(PKGS)

test-v: ## Run the test suite verbosely
	$(GO) test -v $(PKGS)

vet: ## Run go vet
	$(GO) vet $(PKGS)

fmt: ## Format all Go sources
	gofmt -w $(GO_DIRS)

fmt-check: ## Fail if any file needs formatting
	@needs_format=$$(gofmt -l $(GO_DIRS)); \
	if [ -n "$$needs_format" ]; then \
		echo "gofmt required for:"; echo "$$needs_format"; exit 1; \
	fi

lint: fmt-check vet ## Check formatting and run vet

check: lint test deadcode ## The default gate: no C toolchain required

verify-static: build ## Assert both binaries have no dynamic dependencies
	@for binary in $(BIN) $(MCP_BIN); do \
		if ldd $$binary >/dev/null 2>&1; then \
			echo "ERROR: $$binary is dynamically linked"; ldd $$binary; exit 1; \
		fi; \
		echo "static: $$binary has no dynamic dependencies"; \
		file $$binary; \
	done

check-full: lint test-race ## The strict gate, including the race detector

size: build ## Report the binaries' size
	@ls -lh $(BIN) $(MCP_BIN)

clean: ## Remove build artifacts
	rm -rf $(BIN_DIR)

tidy: ## Prune and verify go.mod
	$(GO) mod tidy

help: ## List available targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'
