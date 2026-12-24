VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: test race build-all

test:
	go vet ./...
	go test ./...

# The race detector needs a C compiler on Linux and Windows.
race:
	CGO_ENABLED=1 go test -race ./...

build-all:
	@set -e; for os in windows darwin linux; do for arch in amd64 arm64; do \
		ext=; [ $$os = windows ] && ext=.exe; \
		echo "dist/pacer-$$os-$$arch$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o dist/pacer-$$os-$$arch$$ext ./cmd/pacer; \
	done; done
