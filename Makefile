VERSION ?= 0.1.0

.PHONY: build test check fmt install catalog

build:
	go build -trimpath -ldflags '-X github.com/yy003x/hycode/internal/cli.Version=$(VERSION)' -o build/hycode ./cmd/hycode

test:
	go test ./...

check:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...
	go test -race ./...

fmt:
	gofmt -w cmd internal

install: build
	sh scripts/install.sh

catalog:
	test -n "$(PI_MODEL_DATA)"
	go run ./cmd/catalog --source '$(PI_MODEL_DATA)'
