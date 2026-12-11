BINARY := netload
BUILD_DIR := bin

.PHONY: all build test run-demo clean install

all: build

build:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BINARY) ./cmd/netload

test:
	CGO_ENABLED=1 go test -v -race ./...

run-demo: build
	./$(BUILD_DIR)/$(BINARY) --demo --db ./netload-demo.db --listen 127.0.0.1:8080

install: build
	install -Dm755 $(BUILD_DIR)/$(BINARY) /usr/local/bin/$(BINARY)
	setcap cap_net_raw,cap_net_admin=eip /usr/local/bin/$(BINARY)
	install -Dm644 deploy/netload.service /etc/systemd/system/netload.service
	@echo "Installed /usr/local/bin/$(BINARY) with CAP_NET_RAW + CAP_NET_ADMIN."

clean:
	rm -rf $(BUILD_DIR) netload-demo.db netload-demo.db-wal netload-demo.db-shm
