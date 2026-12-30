.PHONY: build-ctl deploy server-setup server-migrate server-layout pull
.PHONY: run stop restart build build-prod build-linux-amd64 build-linux-arm64 build-darwin-arm64 build-all-platforms test coverage coverage-html clean clean-db migrate-up migrate-down migrate-status migrate-create assets dev sqlc templ commit-prepare commit-do code-quality security-audit commit-prepare-local commit-do-local code-quality-local security-audit-local install-hooks install-git-guard install-test-gate check-no-absolute-paths

# Build variables
BINARY_NAME=ocms
BUILD_DIR=bin
GO=go
GOFLAGS=-v
MAIN_DIR=./cmd/ocms

# Version info from git
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME ?= $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')

# Linker flags for version injection
LDFLAGS_VERSION=-X main.appVersion=$(VERSION) -X main.appGitCommit=$(GIT_COMMIT) -X main.appBuildTime=$(BUILD_TIME)

# Database migrations. MIGRATIONS_DIR is where migrate-create writes; the
# other migrate targets run `ocms migrate`, on DB_PATH when it is given
# (`make migrate-up DB_PATH=other.db`) and otherwise on the database the server
# opens: OCMS_DB_PATH from the environment, .env or the file OCMS_ENV_FILE
# names. `:=` keeps a DB_PATH exported in the shell from choosing it.
MIGRATIONS_DIR := internal/store/migrations
DB_PATH :=

# Build assets (SCSS to CSS)
assets:
	./scripts/build-assets.sh

# A calling hook can export a different repository, even with make -C.
# Require this checkout before changing any configuration or shared hook.
hook_checkout = set -eu; git_vars=$$(git rev-parse --local-env-vars); unset $$git_vars; test -e .git

install-hooks:
	@$(hook_checkout); git config --local core.hooksPath .githooks
	@echo "Configured git hooks path: .githooks"

# Install the DSH git-approval gate (hooks.json + guard script + global rule)
install-git-guard:
	./scripts/install-git-guard.sh

# The global pre-push wrapper chains to this shared hook. Invoke the hook
# in the pushing worktree, even if the installing worktree has disappeared.
install-test-gate:
	@$(hook_checkout); \
	test -x .githooks/pre-push; \
	common=$$(git rev-parse --git-common-dir); \
	hooks_dir="$$common/hooks"; \
	mkdir -p "$$hooks_dir"; \
	tmp=$$(mktemp "$$hooks_dir/pre-push.XXXXXXXX"); \
	trap 'rm -f "$$tmp"' EXIT; \
	printf '%s\n' '#!/bin/sh' 'exec ./.githooks/pre-push "$$@"' > "$$tmp"; \
	chmod 755 "$$tmp"; \
	mv -f "$$tmp" "$$hooks_dir/pre-push"; \
	echo "Installed $$hooks_dir/pre-push"

# Scan tracked files for local absolute path leaks
check-no-absolute-paths:
	./scripts/check-no-absolute-paths.sh --all

# Server with asset build. Select OCMS_ENV=development explicitly for local runs.
dev: assets
	go run $(MAIN_DIR)

# Server without asset build, using the same environment selection as dev.
run:
	go run $(MAIN_DIR)

# Stop development server
stop:
	@lsof -ti:8080 -sTCP:LISTEN | xargs -r kill -9 2>/dev/null || true
	@echo "Server stopped"

# Restart development server
restart: stop dev

# Build the application
build:
	@echo "Building $(BINARY_NAME) $(VERSION)..."
	@mkdir -p $(BUILD_DIR)
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS_VERSION)" -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_DIR)

.PHONY: build-dev-authenticator

# Local agent authenticator; the seed stays in the macOS login Keychain.
build-dev-authenticator:
	@mkdir -p $(BUILD_DIR)
	$(GO) build -o $(BUILD_DIR)/ocms-dev-auth ./cmd/ocms-dev-auth

# Build with optimizations (smaller binary)
build-prod:
	@echo "Building $(BINARY_NAME) $(VERSION) for production..."
	@mkdir -p $(BUILD_DIR)
	$(GO) build -ldflags="-s -w $(LDFLAGS_VERSION)" -trimpath -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_DIR)

# Build for Linux AMD64
build-linux-amd64:
	@echo "Building $(BINARY_NAME) $(VERSION) for Linux AMD64..."
	@mkdir -p "$(BUILD_DIR)"
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -ldflags="-s -w $(LDFLAGS_VERSION)" -trimpath -o "$(BUILD_DIR)/$(BINARY_NAME)-linux-amd64" $(MAIN_DIR)

# Build for Linux ARM64
build-linux-arm64:
	@echo "Building $(BINARY_NAME) $(VERSION) for Linux ARM64..."
	@mkdir -p "$(BUILD_DIR)"
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -ldflags="-s -w $(LDFLAGS_VERSION)" -trimpath -o "$(BUILD_DIR)/$(BINARY_NAME)-linux-arm64" $(MAIN_DIR)

# Build for macOS ARM64 (Apple Silicon)
build-darwin-arm64:
	@echo "Building $(BINARY_NAME) $(VERSION) for macOS ARM64..."
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -ldflags="-s -w $(LDFLAGS_VERSION)" -trimpath -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-arm64 $(MAIN_DIR)

# Build for all platforms
build-all-platforms: build-linux-amd64 build-linux-arm64 build-darwin-arm64
	@echo "All platform builds complete!"
	@ls -lh $(BUILD_DIR)/$(BINARY_NAME)-*

# Run tests
test:
	./scripts/with-go-packages.sh go test -v

# Test coverage summary
coverage:
	./scripts/with-go-packages.sh go test -cover

# Test coverage HTML report
coverage-html:
	./scripts/with-go-packages.sh go test -coverprofile=coverage.out
	go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"
	@command -v open >/dev/null 2>&1 && open coverage.html || command -v xdg-open >/dev/null 2>&1 && xdg-open coverage.html || true

# Clean build artifacts
clean:
	rm -rf bin/ coverage.out coverage.html

# Clean DB
clean-db:
	rm -rf data/*.db

# Run through `ocms migrate`: the goose CLI does not know the Go migrations.
migrate-up:
	go run ./cmd/ocms migrate $(if $(DB_PATH),-db "$(DB_PATH)") up

migrate-down:
	go run ./cmd/ocms migrate $(if $(DB_PATH),-db "$(DB_PATH)") down

migrate-status:
	go run ./cmd/ocms migrate $(if $(DB_PATH),-db "$(DB_PATH)") status

migrate-create:
	@read -p "Migration name: " name; \
	goose -dir $(MIGRATIONS_DIR) create $$name sql

# Generate SQLC code and fix unhandled errors
sqlc:
	sqlc generate
	@sed -i.bak 's/defer rows\.Close()/defer func() { _ = rows.Close() }()/g' internal/store/*.sql.go
	@rm -f internal/store/*.sql.go.bak
	@echo "SQLC generated and warnings fixed"

# Generate templ Go code from .templ files
templ:
	templ generate
	@echo "Templ files generated"

# ocmsctl, the deployment tool (cmd/ocmsctl; see scripts/deploy/README.md):
# one build for this machine and one for the server.
SERVER_ARCH ?= amd64

build-ctl:
	@mkdir -p "$(BUILD_DIR)"
	$(GO) build -trimpath -o "$(BUILD_DIR)/ocmsctl" ./cmd/ocmsctl
	CGO_ENABLED=0 GOOS=linux GOARCH=$(SERVER_ARCH) $(GO) build -ldflags="-s -w" -trimpath -o "$(BUILD_DIR)/ocmsctl-linux-$(SERVER_ARCH)" ./cmd/ocmsctl

# Build, upload, install and restart the sites behind a health check.
# SITES=--shared-sites names every site on the shared file; with RELEASE,
# MODULES_FROM="../site-repo ..." adds those checkouts' committed modules.
# Themes go per site, from that site's checkout (DEPLOY_OPTS=--themes-only),
# or with the binary for a site alone on the shared file (--themes).
# RELEASE=local deploys this checkout's working tree as it is (any branch,
# uncommitted changes included). Only --themes-only runs without RELEASE: a
# misspelt RELEASE must not put a local build on the server.
# Usage: make deploy HOST=root@server.example.com SITES="site1 site2" RELEASE=vX.Y.Z|local [MODULES_FROM=DIR...]
deploy_local_binary = --binary "$(BUILD_DIR)/$(BINARY_NAME)-linux-$(SERVER_ARCH)"
deploy_needs_release = deploy: set RELEASE=vX.Y.Z to deploy that core release, or RELEASE=local to deploy this checkout's working tree as it is
deploy: build-ctl
	"$(BUILD_DIR)/ocmsctl" deploy $(HOST) $(SITES) --arch $(SERVER_ARCH) \
		$(if $(filter local,$(strip $(RELEASE))),$(deploy_local_binary),$(if $(strip $(RELEASE)),--release "$(RELEASE)" $(foreach dir,$(MODULES_FROM),--modules-from "$(dir)"),$(if $(filter --themes-only,$(DEPLOY_OPTS)),$(deploy_local_binary),$(error $(deploy_needs_release))))) $(DEPLOY_OPTS)

# Install or update ocmsctl on a server and prepare it (unit, cron, logrotate).
# It refuses to replace a newer ocmsctl unless SETUP_OPTS=--allow-downgrade.
# Usage: make server-setup HOST=root@server.example.com [SETUP_OPTS="--tool-only --allow-downgrade"]
server-setup: build-ctl
	"$(BUILD_DIR)/ocmsctl" bootstrap $(HOST) --arch $(SERVER_ARCH) --ctl "$(BUILD_DIR)/ocmsctl-linux-$(SERVER_ARCH)" $(SETUP_OPTS)

# Move a server the shell scripts set up onto ocmsctl; the adoption restarts
# nothing. LAYOUT=separate|shared then moves it to that layout (see
# server-layout); its restarts need MIGRATE_OPTS=--restart.
# Usage: make server-migrate HOST=root@server.example.com [LAYOUT=… [PIN="site…"] [SHARED_FROM=site]] [MIGRATE_OPTS="--plan --require-module site:module"]
server-migrate: build-ctl
	"$(BUILD_DIR)/ocmsctl" migrate $(HOST) --arch $(SERVER_ARCH) --ctl "$(BUILD_DIR)/ocmsctl-linux-$(SERVER_ARCH)" \
		$(if $(strip $(LAYOUT)),--layout $(LAYOUT)) $(foreach site,$(PIN),--pin $(site)) $(if $(strip $(SHARED_FROM)),--shared-from $(SHARED_FROM)) $(MIGRATE_OPTS)

# Move a migrated server to a layout: separate (every site its own track) or
# shared (every site but the PIN ones on one shared file, the executable
# SHARED_FROM runs if named). Restarts need LAYOUT_OPTS=--restart.
# Usage: make server-layout HOST=root@server.example.com LAYOUT=separate|shared [PIN="site…"] [SHARED_FROM=site] [LAYOUT_OPTS="--plan|--restart"]
server-layout: build-ctl
	"$(BUILD_DIR)/ocmsctl" layout $(HOST) $(LAYOUT) --arch $(SERVER_ARCH) --ctl "$(BUILD_DIR)/ocmsctl-linux-$(SERVER_ARCH)" \
		$(foreach site,$(PIN),--pin $(site)) $(if $(strip $(SHARED_FROM)),--shared-from $(SHARED_FROM)) $(LAYOUT_OPTS)

# Copy a scrubbed production snapshot into this checkout.
# Usage: make pull HOST=root@server.example.com SITE=site1 [PULL_OPTS=--no-logs]
pull: build-ctl
	"$(BUILD_DIR)/ocmsctl" pull $(HOST) $(SITE) $(PULL_OPTS)

# Prepare and execute commit workflow (Codex/Claude-compatible)
commit-prepare:
	./scripts/codex-commands commit-prepare

commit-do:
	./scripts/codex-commands commit-do

code-quality:
	./scripts/codex-commands code-quality

security-audit:
	./scripts/codex-commands security-audit

commit-prepare-local:
	./scripts/codex-commands commit-prepare-local

commit-do-local:
	./scripts/codex-commands commit-do-local

code-quality-local:
	./scripts/codex-commands code-quality-local

security-audit-local:
	./scripts/codex-commands security-audit-local
