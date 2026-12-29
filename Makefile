.DEFAULT_GOAL := help

# Versions of the tools that CI runs. modernize and goimports follow the
# golang.org/x/tools version that gokui is built with.
TOOLS_VERSION := v0.52.0
GOVULNCHECK_VERSION := v1.6.0
GOCREDITS_VERSION := v1.1.0
TARGET_SYSTEMS := darwin linux windows

.PHONY: help
help: ## Show the available targets.
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "} {printf "  %-16s %s\n", $$1, $$2}'

.PHONY: test
test: ## Run all tests. BAMBU_TEST_REAL_STUDIO=1 adds those that run Bambu Studio.
	go test ./... -shuffle on -race

.PHONY: lint
lint: ## Run go vet analyzers and modernize through gokui.
	gokui lint

.PHONY: lint-ci
lint-ci: ## The checks of gokui fmt and lint without gokui, for every target system.
	@src=$$(git ls-files -co --exclude-standard '*.go') && \
		files=$$(go run golang.org/x/tools/cmd/goimports@$(TOOLS_VERSION) -l $$src && gofmt -l $$src) || exit 1; \
		if [ -n "$$files" ]; then echo "not formatted:"; echo "$$files"; exit 1; fi
	GOBIN=$(CURDIR)/bin go install golang.org/x/tools/go/analysis/passes/modernize/cmd/modernize@$(TOOLS_VERSION)
	@for os in $(TARGET_SYSTEMS); do \
		echo "vet and modernize: $$os"; \
		GOOS=$$os CGO_ENABLED=0 go vet ./... || exit 1; \
		GOOS=$$os CGO_ENABLED=0 bin/modernize ./... || exit 1; \
	done

.PHONY: tidy-check
tidy-check: ## Fail when go.mod or go.sum is not tidy.
	go mod tidy -diff

.PHONY: vuln
vuln: ## Scan for known vulnerabilities, for every target system.
	GOBIN=$(CURDIR)/bin go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	@for os in $(TARGET_SYSTEMS); do \
		echo "govulncheck: $$os"; \
		GOOS=$$os CGO_ENABLED=0 bin/govulncheck ./... || exit 1; \
	done

.PHONY: fmt
fmt: ## Format the code with gokui (gofmt and goimports).
	gokui fmt

.PHONY: build
build: ## Build the bambu-mcp binary into ./bin.
	go build -o bin/bambu-mcp ./cmd/bambu-mcp

.PHONY: snapshot
snapshot: ## Build every release target into ./dist without publishing (needs goreleaser).
	goreleaser check
	goreleaser release --snapshot --clean --skip=publish

.PHONY: credits
credits: ## Collect the licences of everything in the binaries into CREDITS.
	go run github.com/Songmu/gocredits/cmd/gocredits@$(GOCREDITS_VERSION) -w .
