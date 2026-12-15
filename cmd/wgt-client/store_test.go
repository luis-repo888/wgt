package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wgt/internal/ipc"
)

// testClientConfig 返回一份合法的客户端配置，host 是 URL 里的域名。
func testClientConfig(host string) []byte {
	return []byte(`{
  "interface": {
    "private_key": "aGVsbG8taGVsbG8taGVsbG8taGVsbG8taGVsbG8tISE=",
    "addresses": ["10.66.0.2/32"]
  },
  "peer": {
    "public_key": "d29ybGQtd29ybGQtd29ybGQtd29ybGQtd29ybGQtISE=",
    "allowed_ips": ["10.66.0.0/24"]
  },
  "transport": {
    "url": "wss://` + host + `/ws-abc",
    "cert_pin_sha256": "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
    "user_id": "alice",
    "user_secret": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTEyMzQ="
  }
}`)
}

// testSummary 是 testClientConfig 保存为 name 后在列表里的样子。
func testSummary(name string, host string) ipc.ServerSummary {
	return ipc.ServerSummary{
		Name:       name,
		ServerURL:  "wss://" + host + "/ws-abc",
		Addresses:  []string{"10.66.0.2/32"},
		AllowedIPs: []string{"10.66.0.0/24"},
	}
}

func TestStoreSaveListLoad(t *testing.T) {
	store := newServerStore(t.TempDir())

	name, err := store.save("", testClientConfig("sg.example.com"))
	if err != nil || name != "sg.example.com" {
		t.Fatalf("save() = %q, %v; want domain as name", name, err)
	}

	if _, err := store.save("jp", testClientConfig("jp.example.com")); err != nil {
		t.Fatalf("save(jp) error = %v", err)
	}

	servers, err := store.list()
	if err != nil {
		t.Fatalf("list() error = %v", err)
	}

	want := []ipc.ServerSummary{
		testSummary("jp", "jp.example.com"),
		testSummary("sg.example.com", "sg.example.com"),
	}
	if !reflect.DeepEqual(servers, want) {
		t.Fatalf("list() = %+v, want %+v", servers, want)
	}

	cfg, err := store.load("jp")
	if err != nil || cfg.Transport.URL != "wss://jp.example.com/ws-abc" {
		t.Fatalf("load(jp) = %v, %v", cfg, err)
	}
}

func TestStoreRejectsBadNamesAndConfigs(t *testing.T) {
	store := newServerStore(t.TempDir())

	for _, name := range []string{"../escape", "a/b", ".hidden"} {
		if _, err := store.save(name, testClientConfig("x.example.com")); err == nil {
			t.Errorf("save(%q) succeeded", name)
		}
	}

	if _, err := store.save("bad", []byte(`{"interface":{}}`)); err == nil {
		t.Error("save() accepted an invalid config")
	}

	if _, err := store.load("missing"); !errors.Is(err, errServerNotFound) {
		t.Errorf("load(missing) error = %v, want errServerNotFound", err)
	}
}

func TestStoreListsBrokenConfigs(t *testing.T) {
	dir := t.TempDir()
	store := newServerStore(dir)

	serversDir := filepath.Join(dir, serversDirName)
	if err := os.MkdirAll(serversDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serversDir, "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	servers, err := store.list()
	if err != nil {
		t.Fatalf("list() error = %v", err)
	}

	if len(servers) != 1 || servers[0].Name != "broken" || servers[0].Error == "" {
		t.Fatalf("list() = %+v, want broken entry with error", servers)
	}
}

func TestStoreLastServer(t *testing.T) {
	store := newServerStore(t.TempDir())

	if _, err := store.save("sg", testClientConfig("sg.example.com")); err != nil {
		t.Fatal(err)
	}

	// 只有一台且没有记录时默认用这一台。
	if got := store.lastServer(); got != "sg" {
		t.Fatalf("lastServer() = %q, want sg", got)
	}

	if _, err := store.save("jp", testClientConfig("jp.example.com")); err != nil {
		t.Fatal(err)
	}
	if got := store.lastServer(); got != "" {
		t.Fatalf("lastServer() = %q, want empty with two servers and no record", got)
	}

	if err := store.setLastServer("jp"); err != nil {
		t.Fatal(err)
	}
	if got := store.lastServer(); got != "jp" {
		t.Fatalf("lastServer() = %q, want jp", got)
	}

	if err := store.remove("jp"); err != nil {
		t.Fatalf("remove() error = %v", err)
	}
	if got := store.lastServer(); got != "sg" {
		t.Fatalf("lastServer() after removing jp = %q, want sg", got)
	}

	if err := store.remove("jp"); !errors.Is(err, errServerNotFound) {
		t.Fatalf("remove(jp) again error = %v, want errServerNotFound", err)
	}
}

func TestStoreMigrateLegacy(t *testing.T) {
	dir := t.TempDir()
	store := newServerStore(dir)

	legacyPath := filepath.Join(dir, legacyConfigName)
	if err := os.WriteFile(legacyPath, testClientConfig("vpn.example.com"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.migrateLegacy(); err != nil {
		t.Fatalf("migrateLegacy() error = %v", err)
	}

	if _, err := store.load("vpn.example.com"); err != nil {
		t.Fatalf("migrated server not loadable: %v", err)
	}

	if store.lastServer() != "vpn.example.com" {
		t.Fatalf("lastServer() = %q", store.lastServer())
	}

	if fileExists(legacyPath) || !fileExists(legacyPath+legacyBackupSuffix) {
		t.Fatal("legacy config should be renamed to a backup")
	}

	// 再次启动时没有旧配置，什么都不做。
	if err := store.migrateLegacy(); err != nil {
		t.Fatalf("second migrateLegacy() error = %v", err)
	}
}

func TestDaemonStatusListsServers(t *testing.T) {
	d := newDaemon(t.TempDir())

	resp := d.handle(context.Background(), ipc.Request{
		Command: ipc.CommandImportConfig,
		Server:  "sg",
		Config:  testClientConfig("sg.example.com"),
	})
	if resp.Error != "" {
		t.Fatalf("import error = %s", resp.Error)
	}

	status := resp.Status
	if !status.HasConfig || status.Server != "sg" || len(status.Servers) != 1 {
		t.Fatalf("status = %+v, want one server sg selected", status)
	}

	if status.ServerURL != "wss://sg.example.com/ws-abc" || len(status.Addresses) != 1 {
		t.Fatalf("status should show the default server's details: %+v", status)
	}

	resp = d.handle(context.Background(), ipc.Request{Command: ipc.CommandRemoveServer, Server: "sg"})
	if resp.Error != "" || resp.Status.HasConfig {
		t.Fatalf("after remove: %+v", resp)
	}
}

func TestDaemonConnectNeedsKnownServer(t *testing.T) {
	d := newDaemon(t.TempDir())

	if err := d.connect(context.Background(), ""); !errors.Is(err, errNoConfig) {
		t.Fatalf("connect() with no servers error = %v, want errNoConfig", err)
	}

	for _, host := range []string{"sg.example.com", "jp.example.com"} {
		if _, err := d.store.save("", testClientConfig(host)); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.connect(context.Background(), ""); !errors.Is(err, errNoServerSelected) {
		t.Fatalf("connect() with two servers error = %v, want errNoServerSelected", err)
	}

	err := d.connect(context.Background(), "missing")
	if !errors.Is(err, errServerNotFound) || d.wantConnected {
		t.Fatalf("connect(missing) error = %v, wantConnected = %v", err, d.wantConnected)
	}
}

func TestFormatServerList(t *testing.T) {
	status := ipc.Status{
		Server: "sg",
		Servers: []ipc.ServerSummary{
			{Name: "jp", Error: "bad pin"},
			{Name: "sg", ServerURL: "wss://sg.example.com/ws"},
		},
	}

	lines := strings.Split(strings.TrimSpace(formatServerList(status)), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines", len(lines))
	}

	if !strings.Contains(lines[1], "invalid config: bad pin") || strings.HasPrefix(lines[1], "*") {
		t.Errorf("jp line = %q", lines[1])
	}

	if !strings.HasPrefix(lines[2], "*") || !strings.Contains(lines[2], "wss://sg.example.com/ws") {
		t.Errorf("sg line = %q", lines[2])
	}

	if !strings.Contains(formatServerList(ipc.Status{}), "no servers") {
		t.Error("empty list should explain how to import")
	}
}
