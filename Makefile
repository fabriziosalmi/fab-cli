BINARY := fab
BUILD_DIR := bin
# The last tag, and how many commits came after it. Without tags: dev.
VERSION ?= $(shell git describe --tags 2>/dev/null || echo dev)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X github.com/fabriziosalmi/fab-cli/internal/version.Version=$(VERSION) -X github.com/fabriziosalmi/fab-cli/internal/version.Commit=$(COMMIT)

.PHONY: build eval test-recipes test test-race test-e2e vet clean install

build:
	@mkdir -p $(BUILD_DIR)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) ./cmd/fab

test:
	go test -v ./...

test-race:
	go test -race -count=1 ./...

test-e2e: build
	FAB_E2E_BIN=$(CURDIR)/$(BUILD_DIR)/$(BINARY) go test -tags=e2e -v -count=1 ./e2e/...

vet:
	go vet ./...

clean:
	rm -rf $(BUILD_DIR) coverage.out

install: build
	@mkdir -p $(HOME)/.local/bin
	install -m 0755 $(BUILD_DIR)/$(BINARY) $(HOME)/.local/bin/$(BINARY)
	@case ":$$PATH:" in *":$(HOME)/.local/bin:"*) ;; *) echo "$(HOME)/.local/bin is not on your PATH: add it, or call $(HOME)/.local/bin/$(BINARY)" ;; esac

# Measure the search on questions written by people who never saw the knowledge base:
# the question sets of https://github.com/fabriziosalmi/fabgpt-faq, cloned beside this repository.
FAQ ?= ../fabgpt-faq
eval:
	FAB_EVAL_FAQ=$(FAQ) go test ./internal/knowledge -run RetrievalEval -v -count=1

# Run every core recipe against the tools installed here (uses the network: example.com).
test-recipes: build
	FAB_REAL_TOOLS=1 PATH="$(CURDIR)/$(BUILD_DIR):$$PATH" go test -tags e2e ./e2e -run RecipesSpeak -v -count=1
