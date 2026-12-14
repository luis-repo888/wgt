package main

import (
	"net/netip"
	"reflect"
	"testing"

	"wgt/internal/config"
)

func TestDesiredLimitsUsesDefaultAndOverrides(t *testing.T) {
	ten := 10
	zero := 0
	cfg := &config.ServerConfig{
		TunnelCIDR:       netip.MustParsePrefix("10.66.0.1/24"),
		DefaultLimitMbps: 20,
		Users: []config.UserConfig{
			{ID: "default", PublicKey: "k1", Address: netip.MustParsePrefix("10.66.0.2/32")},
			{ID: "custom", PublicKey: "k2", Address: netip.MustParsePrefix("10.66.0.10/32"), LimitMbps: &ten},
			{ID: "unlimited", PublicKey: "k3", Address: netip.MustParsePrefix("10.66.0.3/32"), LimitMbps: &zero},
			{ID: "legacy"},
		},
	}

	got, err := desiredLimits(cfg)
	if err != nil {
		t.Fatalf("desiredLimits() error = %v", err)
	}

	want := []userLimit{
		{minor: 2, addr: "10.66.0.2", mbps: 20},
		{minor: 10, addr: "10.66.0.10", mbps: 10},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("desiredLimits() = %+v, want %+v", got, want)
	}
}

func TestDesiredLimitsNeedsTunnelCIDR(t *testing.T) {
	cfg := &config.ServerConfig{
		DefaultLimitMbps: 20,
		Users:            []config.UserConfig{{ID: "a", PublicKey: "k", Address: netip.MustParsePrefix("10.66.0.2/32")}},
	}

	if _, err := desiredLimits(cfg); err == nil {
		t.Fatal("desiredLimits() succeeded without tunnel_cidr")
	}
}

func TestPlanLimitCommands(t *testing.T) {
	desired := []userLimit{{minor: 0x2, addr: "10.66.0.2", mbps: 20}}
	current := []uint16{0x2, 0xa}

	creates, deletes := planLimitCommands("wg0", "dst_ip", current, desired)

	wantCreates := []string{
		"class replace dev wg0 parent 1: classid 1:2 htb rate 20mbit ceil 20mbit",
		"qdisc replace dev wg0 parent 1:2 fq_codel",
		"filter replace dev wg0 parent 1: protocol ip prio 10 handle 0x2 flower dst_ip 10.66.0.2 classid 1:2",
	}
	wantDeletes := []string{
		"filter del dev wg0 parent 1: protocol ip prio 10 handle 0xa flower",
		"class del dev wg0 classid 1:a",
	}

	if !reflect.DeepEqual(creates, wantCreates) {
		t.Fatalf("creates =\n%q\nwant\n%q", creates, wantCreates)
	}
	if !reflect.DeepEqual(deletes, wantDeletes) {
		t.Fatalf("deletes =\n%q\nwant\n%q", deletes, wantDeletes)
	}
}

func TestParseClassMinors(t *testing.T) {
	output := `class htb 1:2 root leaf 8033: prio 0 rate 20Mbit ceil 20Mbit burst 1600b cburst 1600b
class htb 1:1a root prio 0 rate 40Mbit ceil 40Mbit burst 1600b cburst 1600b
class fq_codel 8033:1 parent 8033:
class htb 2:5 root prio 0 rate 1Mbit ceil 1Mbit burst 1600b cburst 1600b
`

	got := parseClassMinors(output)
	if !reflect.DeepEqual(got, []uint16{0x2, 0x1a}) {
		t.Fatalf("parseClassMinors() = %v", got)
	}

	if empty := parseClassMinors(""); len(empty) != 0 {
		t.Fatalf("parseClassMinors(empty) = %v", empty)
	}
}

func TestIFBName(t *testing.T) {
	if got := ifbName("wg0"); got != "wg0-ifb" {
		t.Fatalf("ifbName(wg0) = %s", got)
	}

	if got := ifbName("averylongname"); got != fallbackIFBName {
		t.Fatalf("ifbName(long) = %s, want %s", got, fallbackIFBName)
	}
}
