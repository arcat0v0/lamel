VERSION ?= dev
COMMIT ?=
DATE ?=
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: build test test-unit test-integration vet clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lamel ./cmd/lamel

test:
	go test -race ./...

test-unit:
	go test -race ./internal/...

test-integration:
	go test -race ./test/integration/...

vet:
	go vet ./...

clean:
	rm -rf bin dist coverage.out
