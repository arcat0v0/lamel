.PHONY: build test test-unit test-integration vet clean

build:
	go build -o bin/lamel ./cmd/lamel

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
