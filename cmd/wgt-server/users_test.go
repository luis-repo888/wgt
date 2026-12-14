package main

import (
	"net/netip"
	"strings"
	"testing"

	"wgt/internal/config"
)

func TestAllocateAddressSkipsServerAndUsed(t *testing.T) {
	tunnel := netip.MustParsePrefix("10.66.0.1/24")
	used := []netip.Addr{netip.MustParseAddr("10.66.0.2"), netip.MustParseAddr("10.66.0.3")}

	got, err := allocateAddress(tunnel, used)
	if err != nil {
		t.Fatalf("allocateAddress() error = %v", err)
	}

	if got != netip.MustParsePrefix("10.66.0.4/32") {
		t.Fatalf("allocateAddress() = %s, want 10.66.0.4/32", got)
	}
}

func TestAllocateAddressReportsFullNetwork(t *testing.T) {
	// /30 只有 .1 和 .2 两个主机地址，.1 是服务端，.2 已用。
	tunnel := netip.MustParsePrefix("10.66.0.1/30")
	used := []netip.Addr{netip.MustParseAddr("10.66.0.2")}

	if _, err := allocateAddress(tunnel, used); err == nil {
		t.Fatal("allocateAddress() succeeded on a full network")
	}
}

func TestParseLimitArg(t *testing.T) {
	limit, err := parseLimitArg("default")
	if err != nil || limit != nil {
		t.Fatalf("parseLimitArg(default) = %v, %v; want nil, nil", limit, err)
	}

	limit, err = parseLimitArg("20")
	if err != nil || limit == nil || *limit != 20 {
		t.Fatalf("parseLimitArg(20) = %v, %v", limit, err)
	}

	for _, bad := range []string{"-1", "fast", ""} {
		if _, err := parseLimitArg(bad); err == nil {
			t.Errorf("parseLimitArg(%q) succeeded", bad)
		}
	}
}

func TestFormatUserListShowsLimitsAndOnline(t *testing.T) {
	twenty := 20
	zero := 0
	cfg := &config.ServerConfig{
		DefaultLimitMbps: 50,
		Users: []config.UserConfig{
			{ID: "bob", Address: netip.MustParsePrefix("10.66.0.3/32"), LimitMbps: &twenty},
			{ID: "alice", Address: netip.MustParsePrefix("10.66.0.2/32")},
			{ID: "carol", Address: netip.MustParsePrefix("10.66.0.4/32"), LimitMbps: &zero},
		},
	}
	stats := map[string]UserStats{
		"alice": {ID: "alice", TxBytes: 2048, RxBytes: 10, Sessions: []SessionStats{{Remote: "203.0.113.5"}}},
	}

	out := formatUserList(cfg, stats, true)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines:\n%s", len(lines), out)
	}

	// 按 ID 排序：alice、bob、carol。
	checks := []struct {
		line string
		want []string
	}{
		{lines[1], []string{"alice", "10.66.0.2", "50 Mbit/s (default)", "1", "2.0 KiB"}},
		{lines[2], []string{"bob", "20 Mbit/s", "0"}},
		{lines[3], []string{"carol", "unlimited"}},
	}
	for _, check := range checks {
		for _, want := range check.want {
			if !strings.Contains(check.line, want) {
				t.Errorf("line %q does not contain %q", check.line, want)
			}
		}
	}
}

func TestFormatUserListWithoutStats(t *testing.T) {
	cfg := &config.ServerConfig{Users: []config.UserConfig{{ID: "alice"}}}

	out := formatUserList(cfg, nil, false)
	if !strings.Contains(out, "?") {
		t.Fatalf("expected '?' placeholders when stats are unavailable:\n%s", out)
	}
}
