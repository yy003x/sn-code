VERSION ?= 0.2.0-dev
# sn-code 是编程 Agent，sn-llm 是直接模型调用；两者共用同一 Provider 层，一起构建、安装和发布。
BINARIES := sn-code sn-llm

.PHONY: build test check fmt install catalog release

build:
	for bin in $(BINARIES); do \
		go build -trimpath -ldflags '-X github.com/yy003x/sn-code/internal/infrastructure/buildinfo.Version=$(VERSION)' -o build/$$bin ./cmd/$$bin || exit 1; \
	done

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
