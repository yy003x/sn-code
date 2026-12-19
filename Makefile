VERSION ?= 0.2.0-dev

.PHONY: build test check fmt install catalog release

build:
	go build -trimpath -ldflags '-X github.com/yy003x/sn-code/internal/infrastructure/buildinfo.Version=$(VERSION)' -o build/sn-code ./cmd/sn-code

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

release:
	VERSION='$(VERSION)' sh scripts/release.sh

catalog:
	test -n "$(PI_MODEL_DATA)"
	go run ./cmd/catalog --source '$(PI_MODEL_DATA)'
