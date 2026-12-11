BINARY    := netload
BUILD_DIR := bin
DIST_DIR  := dist
VERSION   ?= 2.0.0
COMMIT    := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILDDATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS   := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILDDATE)

.PHONY: all build test run-demo package deb tarball clean install

all: build

build:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=1 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) ./cmd/netload

test:
	CGO_ENABLED=1 go test -v -race ./...

run-demo: build
	./$(BUILD_DIR)/$(BINARY) --demo --db ./netload-demo.db --listen 127.0.0.1:8080

package:
	VERSION=$(VERSION) ./packaging/build-packages.sh all

deb:
	VERSION=$(VERSION) ./packaging/build-packages.sh deb

tarball:
	VERSION=$(VERSION) ./packaging/build-packages.sh tarball

install: build
	install -Dm755 $(BUILD_DIR)/$(BINARY) /usr/local/bin/$(BINARY)
	setcap cap_net_raw,cap_net_admin=eip /usr/local/bin/$(BINARY)
	install -Dm644 deploy/netload.service /etc/systemd/system/netload.service
	@echo "Installed /usr/local/bin/$(BINARY) with CAP_NET_RAW + CAP_NET_ADMIN."

clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR) netload-demo.db netload-demo.db-wal netload-demo.db-shm
