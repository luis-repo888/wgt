package main

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"wgt/internal/config"
)

func TestBuildTopRowsComputesRates(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	session := []SessionStats{{Remote: "203.0.113.5", Started: now.Add(-90 * time.Second)}}

	prev := []UserStats{{ID: "alice", TxBytes: 0, RxBytes: 0, Sessions: session}}
	cur := []UserStats{
		{ID: "alice", TxBytes: 2_500_000, RxBytes: 125_000, Sessions: session},
		{ID: "bob", TxBytes: 100},
	}

	rows := buildTopRows(prev, cur, nil, time.Second, now)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want only the online user", len(rows))
	}

	row := rows[0]
	if row.downBps != 20e6 || row.upBps != 1e6 || row.connected != 90*time.Second {
		t.Fatalf("row = %+v, want 20 Mbit/s down, 1 Mbit/s up, 90s connected", row)
	}
}

func TestBuildTopRowsHandlesCounterReset(t *testing.T) {
	now := time.Now()
	session := []SessionStats{{Remote: "x", Started: now}}
	prev := []UserStats{{ID: "alice", TxBytes: 1000, Sessions: session}}
	cur := []UserStats{{ID: "alice", TxBytes: 10, Sessions: session}}

	rows := buildTopRows(prev, cur, nil, time.Second, now)
	if rows[0].downBps != 0 {
		t.Fatalf("downBps = %v, want 0 after counter reset", rows[0].downBps)
	}
}

func TestRenderTop(t *testing.T) {
	now := time.Now()
	cur := []UserStats{{
		ID:      "alice",
		TxBytes: 1 << 20,
		Sessions: []SessionStats{
			{Remote: "203.0.113.5", Started: now.Add(-time.Minute)},
			{Remote: "203.0.113.6", Started: now},
		},
	}}

	addresses := map[string]string{"alice": "10.66.0.2"}
	out := renderTop(nil, cur, addresses, time.Second, now)
	for _, want := range []string{"online users: 1", "ADDRESS", "alice", "10.66.0.2", "203.0.113.5 (+1)", "1m0s", "1.0 MiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
}

func TestBuildTopRowsMarksUnknownAddress(t *testing.T) {
	now := time.Now()
	session := []SessionStats{{Remote: "x", Started: now}}
	cur := []UserStats{
		{ID: "alice", Sessions: session},
		{ID: "ghost", Sessions: session},
	}

	rows := buildTopRows(nil, cur, map[string]string{"alice": "10.66.0.2"}, time.Second, now)
	got := map[string]string{}
	for _, row := range rows {
		got[row.id] = row.address
	}

	if got["alice"] != "10.66.0.2" || got["ghost"] != unknownAddress {
		t.Fatalf("addresses = %v, want alice=10.66.0.2 and ghost=%s", got, unknownAddress)
	}
}

func TestUserAddressesDropsPrefixLength(t *testing.T) {
	cfg := &config.ServerConfig{Users: []config.UserConfig{
		{ID: "alice", Address: netip.MustParsePrefix("10.66.0.2/32")},
		{ID: "noaddr"},
	}}

	addresses := userAddresses(cfg)
	if addresses["alice"] != "10.66.0.2" {
		t.Errorf("alice = %q, want 10.66.0.2", addresses["alice"])
	}
	if _, found := addresses["noaddr"]; found {
		t.Errorf("user without address should be absent, got %q", addresses["noaddr"])
	}
}

func TestFormatRate(t *testing.T) {
	cases := map[float64]string{
		0:      "0 bit/s",
		1500:   "1.5 kbit/s",
		20e6:   "20.0 Mbit/s",
		1.25e9: "1.2 Gbit/s",
	}

	for input, want := range cases {
		if got := formatRate(input); got != want {
			t.Errorf("formatRate(%v) = %q, want %q", input, got, want)
		}
	}
}
