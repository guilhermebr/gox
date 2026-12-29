# gox is a multi-module repository: the root module plus one module per
# feature package and one for examples. Every target below iterates over all
# of them so `make ci` is the single command CI and contributors run.

MODULES := $(shell find . -name go.mod -not -path './.git/*' -exec dirname {} \; | sort)
LINT_CONFIG := $(CURDIR)/.golangci.yml
GOLANGCI_LINT ?= golangci-lint

define foreach_module
	@for m in $(MODULES); do echo "==> $$m"; (cd $$m && $(1)) || exit 1; done
endef

.PHONY: all build test test-integration lint fmt fmt-check vet tidy tidy-check vulncheck check-deps check-lint-rules generate generate-check llm llm-check check-recipes check-published bench ci help

TEMPL_VERSION := $(shell grep -E 'github.com/a-h/templ ' web/go.mod | awk '{print $$2}')
TEMPL := go run github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)

all: ci

## build: compile and link every package in every module (writes no binaries)
# -o /dev/null discards the binaries. An output directory fails on the library
# modules, and without -o a module whose only package is a command gets a
# binary in its directory.
build:
	$(call foreach_module,go build -o /dev/null ./...)

## test: run tests with the race detector in every module
test:
	$(call foreach_module,go test ./... -race -count=1)

## test-integration: run tests tagged `integration` (needs DATABASE_URL: a throwaway database the tests own)
test-integration:
	$(call foreach_module,go test ./... -race -count=1 -tags integration)

## bench: run the HTTP, SSE and rate limiter benchmarks (BENCH, COUNT and BENCHTIME narrow or lengthen the run)
# Not part of ci: timings from a shared runner are noise. docs/benchmarks.md
# says how to compare two versions.
BENCH ?= .
COUNT ?= 10
BENCHTIME ?= 1s
bench:
	@go version
	@go test -run '^$$' -bench '$(BENCH)' -benchmem -benchtime $(BENCHTIME) -count $(COUNT) -timeout 0 . ./pkg/sse ./pkg/ratelimit

## lint: run golangci-lint with the shared config in every module
lint:
	$(call foreach_module,$(GOLANGCI_LINT) run --config $(LINT_CONFIG) ./...)

## fmt: format every module (gofumpt + goimports via golangci-lint)
fmt:
	$(call foreach_module,$(GOLANGCI_LINT) fmt --config $(LINT_CONFIG) ./...)

## fmt-check: fail if any file needs formatting
fmt-check:
	$(call foreach_module,$(GOLANGCI_LINT) fmt --config $(LINT_CONFIG) --diff ./...)

## vet: run go vet in every module
vet:
	$(call foreach_module,go vet ./...)

## tidy: run go mod tidy in every module
tidy:
	$(call foreach_module,GOWORK=off go mod tidy)

## tidy-check: fail if any go.mod or go.sum is not tidy
tidy-check: tidy
	@git diff --exit-code -- '*go.mod' '*go.sum' || (echo "go.mod or go.sum is not tidy: run make tidy" && exit 1)

## vulncheck: run govulncheck in every module
vulncheck:
	$(call foreach_module,govulncheck ./...)

## generate: regenerate templ code (the templ CLI version is pinned to web/go.mod)
generate:
	@cd examples && $(TEMPL) generate -path ./web
	@$(TEMPL) generate -path ./cmd/gox/internal/scaffold/_template/web

## generate-check: fail if generated templ code is stale
generate-check: generate
	@git diff --exit-code -- '*_templ.go' || (echo "generated templ code is stale: run make generate" && exit 1)

## llm: regenerate llm.txt from source (docs/llm fragments + go/doc)
llm:
	@go run ./cmd/gox docs

## llm-check: fail if llm.txt is stale
llm-check:
	@go run ./cmd/gox docs -check

## check-recipes: every recipe's Go block must build
check-recipes:
	@scripts/check-recipes.sh

## check-deps: prove the import-as-opt-in rule on the example binaries and that the standalone packages stay free of the framework
# STANDALONE_PACKAGES are the packages supported without gox.New
# (docs/decisions/0020-standalone-packages.md). A package added to that list
# gets a line here in the same change.
STANDALONE_PACKAGES := pkg/buildinfo pkg/errors pkg/health pkg/httpx pkg/lifecycle pkg/log pkg/ratelimit postgres/pgmigrate postgres/pgpool
check-deps:
	@scripts/check-deps.sh examples/minimal absent github.com/jackc/pgx/v5 github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5 github.com/a-h/templ
	@scripts/check-deps.sh examples/http absent github.com/jackc/pgx/v5 github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5 github.com/a-h/templ
	@scripts/check-deps.sh examples/sse absent github.com/jackc/pgx/v5 github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5 github.com/a-h/templ
	@scripts/check-deps.sh examples/postgres present github.com/jackc/pgx/v5
	@scripts/check-deps.sh examples/postgres absent github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5 github.com/a-h/templ
	@scripts/check-deps.sh examples/web present github.com/a-h/templ
	@scripts/check-deps.sh examples/web absent github.com/jackc/pgx/v5 github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5
	@scripts/check-deps.sh examples/standalone absent go.opentelemetry.io github.com/ardanlabs/conf github.com/prometheus google.golang.org/grpc github.com/jackc/pgx/v5 github.com/supabase-community/supabase-go github.com/workos/workos-go/v10 go.temporal.io/sdk github.com/aws/aws-sdk-go-v2 github.com/mailgun/mailgun-go/v5 github.com/resend/resend-go/v4 github.com/stripe/stripe-go/v82 github.com/posthog/posthog-go github.com/pb33f/libopenapi github.com/riverqueue/river github.com/golang-jwt/jwt/v5 github.com/a-h/templ
	@scripts/check-deps.sh examples/standalone no-import github.com/guilhermebr/gox go.opentelemetry.io/...
	@for p in $(STANDALONE_PACKAGES); do scripts/check-deps.sh $$p no-import github.com/guilhermebr/gox go.opentelemetry.io/... || exit 1; done
	@if scripts/check-deps.sh examples/minimal no-import github.com/guilhermebr/gox >/dev/null 2>&1; then echo "FAIL: no-import did not notice that examples/minimal imports the root package" >&2; exit 1; else echo "ok: no-import fires on a package that imports the root"; fi

## check-lint-rules: prove the depguard dependency rules fire on a planted violation
check-lint-rules:
	@scripts/check-lint-rules.sh

## check-published: build the released versions from the module proxy, outside this checkout (needs network and the tags)
# Not part of ci: it checks what is already released, not the working tree.
check-published:
	@go run ./scripts/check-published

## ci: the full check suite
ci: fmt-check vet lint build test generate-check llm-check check-recipes check-deps check-lint-rules tidy-check

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | column -t -s ':'
