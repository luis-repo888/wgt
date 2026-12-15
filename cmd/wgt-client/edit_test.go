package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wgt/internal/config"
	"wgt/internal/ipc"
)

func TestApplyServerEdits(t *testing.T) {
	cfg, err := config.ParseClient(testClientConfig("sg.example.com"))
	if err != nil {
		t.Fatal(err)
	}

	edits := ipc.ServerEdits{AllowedIPs: []string{" 10.66.0.9/24 ", "", "192.168.1.5"}}
	if err := applyServerEdits(cfg, edits); err != nil {
		t.Fatalf("applyServerEdits() error = %v", err)
	}

	summary := ipc.ServerSummary{}
	summarizeServer(&summary, cfg)
	if !reflect.DeepEqual(summary.AllowedIPs, []string{"10.66.0.0/24", "192.168.1.5/32"}) {
		t.Fatalf("allowed_ips = %v, want masked prefix and /32 for bare address", summary.AllowedIPs)
	}
}

func TestApplyServerEditsRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name  string
		edits ipc.ServerEdits
	}{
		{"bad prefix length", ipc.ServerEdits{AllowedIPs: []string{"10.66.0.0/33"}}},
		{"not an address", ipc.ServerEdits{AllowedIPs: []string{"vpn.example.com"}}},
		{"no route", ipc.ServerEdits{AllowedIPs: []string{" "}}},
	}

	for _, test := range tests {
		cfg, err := config.ParseClient(testClientConfig("sg.example.com"))
		if err != nil {
			t.Fatal(err)
		}

		if err := applyServerEdits(cfg, test.edits); err == nil {
			t.Errorf("%s: applyServerEdits() error = nil, want error", test.name)
		}
	}
}

func TestDaemonUpdateServerRenames(t *testing.T) {
	d := newDaemon(t.TempDir())
	for _, name := range []string{"sg", "jp"} {
		if _, err := d.store.save(name, testClientConfig(name+".example.com")); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.store.setLastServer("sg"); err != nil {
		t.Fatal(err)
	}
	d.wantServer = "sg"

	edits := &ipc.ServerEdits{Name: "singapore", AllowedIPs: []string{"0.0.0.0/0"}}
	if err := d.updateServer(context.Background(), "sg", edits); err != nil {
		t.Fatalf("updateServer() error = %v", err)
	}

	if _, err := d.store.load("sg"); !errors.Is(err, errServerNotFound) {
		t.Fatalf("old name still loadable: %v", err)
	}

	if d.store.lastServer() != "singapore" || d.wantServer != "singapore" {
		t.Fatalf("last server = %q, want server = %q; both should follow the rename", d.store.lastServer(), d.wantServer)
	}

	servers, err := d.store.list()
	if err != nil {
		t.Fatal(err)
	}

	want := testSummary("singapore", "sg.example.com")
	want.AllowedIPs = []string{"0.0.0.0/0"}
	if len(servers) != 2 || !reflect.DeepEqual(servers[1], want) {
		t.Fatalf("list() = %+v, want edited server %+v", servers, want)
	}
}

func TestDaemonUpdateServerRejectsTakenName(t *testing.T) {
	d := newDaemon(t.TempDir())
	for _, name := range []string{"sg", "jp"} {
		if _, err := d.store.save(name, testClientConfig(name+".example.com")); err != nil {
			t.Fatal(err)
		}
	}

	edits := &ipc.ServerEdits{Name: "jp", AllowedIPs: []string{"0.0.0.0/0"}}
	if err := d.updateServer(context.Background(), "sg", edits); !errors.Is(err, errServerExists) {
		t.Fatalf("updateServer() error = %v, want errServerExists", err)
	}

	cfg, err := d.store.load("sg")
	if err != nil || cfg.Peer.AllowedIPs[0].String() != "10.66.0.0/24" {
		t.Fatalf("sg should be unchanged after a failed rename: %v, %v", cfg, err)
	}
}
