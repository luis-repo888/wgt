# 构建与打包入口。服务端只有 Linux；客户端为 Linux / Windows / macOS Intel。
# macOS GUI 用 Wails 的 purego 后端，不需要 CGO，可以在 Linux 上交叉编译；
# 正式发布建议在 Mac 上用默认的 cgo 后端构建并签名（见 packaging/darwin/build-pkg.sh）。

# 不传 VERSION 时按 git tag 计算（规则见 packaging/version.sh），正式发版时显式传入。
# 用 := 只算一次，避免每次引用都重新调用 git。
ifndef VERSION
VERSION := $(shell packaging/version.sh)
endif
ifeq ($(VERSION),)
$(error cannot determine VERSION, run packaging/version.sh to see why)
endif

BIN     := bin
DIST    := dist
LDFLAGS := -s -w -X main.version=$(VERSION)

WINTUN_VERSION := 0.14.1
WINTUN_SHA256  := 07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51
WINTUN_DLL     := $(BIN)/windows-amd64/wintun.dll

.PHONY: build build-linux build-windows build-darwin build-gui-test \
	package package-linux package-windows fmt lint test e2e clean

build: build-linux build-windows build-darwin

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(BIN)/linux-amd64/ ./cmd/wgt-server ./cmd/wgt-client

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(BIN)/windows-amd64/ ./cmd/wgt-client
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS) -H=windowsgui" \
		-o $(BIN)/windows-amd64/ ./cmd/wgt-gui

build-darwin:
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(BIN)/darwin-amd64/ ./cmd/wgt-client
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -tags purego -ldflags "$(LDFLAGS)" \
		-o $(BIN)/darwin-amd64/ ./cmd/wgt-gui

# Linux 下的 GUI 只用于界面测试（Xvfb 截图），不发布。
build-gui-test:
	CGO_ENABLED=0 go build -tags guitest,purego,gtk3 -ldflags "$(LDFLAGS)" -o $(BIN)/linux-amd64/wgt-gui-test ./cmd/wgt-gui

package: package-linux package-windows

package-linux: build-linux
	mkdir -p $(DIST)
	VERSION=$(VERSION) nfpm package -f packaging/linux/nfpm-client.yaml -p deb -t $(DIST)/
	VERSION=$(VERSION) nfpm package -f packaging/linux/nfpm-client.yaml -p rpm -t $(DIST)/
	VERSION=$(VERSION) nfpm package -f packaging/linux/nfpm-server.yaml -p deb -t $(DIST)/
	VERSION=$(VERSION) nfpm package -f packaging/linux/nfpm-server.yaml -p rpm -t $(DIST)/

# wintun.dll 由 WireGuard 官方签名发布，下载后校验 SHA-256 再打进安装包。
$(WINTUN_DLL):
	mkdir -p $(BIN)/windows-amd64
	packaging/windows/fetch-wintun.sh $(WINTUN_VERSION) $(WINTUN_SHA256) $@

package-windows: build-windows $(WINTUN_DLL)
	mkdir -p $(DIST)
	makensis -V2 -WX -DVERSION=$(VERSION) -DBIN_DIR=../../$(BIN)/windows-amd64 \
		-DOUT_FILE=../../$(DIST)/wgt-client-$(VERSION)-windows-x64-setup.exe packaging/windows/installer.nsi

fmt:
	gofmt -l -w .

lint:
	golangci-lint run ./...
	GOOS=windows golangci-lint run ./...
	CGO_ENABLED=0 GOOS=darwin golangci-lint run --build-tags purego ./...

test:
	go test -race ./...

# 端到端测试需要 root，会创建两个网络命名空间。
e2e: build-linux
	./test/e2e/run_e2e.py

clean:
	rm -rf $(BIN) $(DIST)
