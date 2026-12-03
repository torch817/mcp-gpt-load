GO        ?= go
BIN       := dist/gpt-load-mcp
VERSION   ?= 0.1.3
LDFLAGS   := -s -w -X main.Version=$(VERSION)

.PHONY: all build test race vet fmt catalog secret-scan clean

all: fmt vet test build

build:
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/gpt-load-mcp

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

catalog: build
	./$(BIN) catalog > docs/coverage.md
	@tail -1 docs/coverage.md

secret-scan:
	bash scripts/secret-scan.sh

clean:
	rm -rf dist
