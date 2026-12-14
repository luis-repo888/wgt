package netcfg

import "testing"

func TestParseLinuxRouteGet(t *testing.T) {
	withGateway := `[{"dst":"203.0.113.10","gateway":"192.168.1.1","dev":"eth0","prefsrc":"192.168.1.20","flags":[],"uid":0,"cache":[]}]`
	route, err := parseLinuxRouteGet([]byte(withGateway))
	if err != nil {
		t.Fatalf("parseLinuxRouteGet() error = %v", err)
	}

	if route.Gateway != "192.168.1.1" || route.Dev != "eth0" {
		t.Fatalf("route = %+v", route)
	}

	onLink := `[{"dst":"192.0.2.1","dev":"veth0","prefsrc":"192.0.2.2","flags":[],"uid":0,"cache":[]}]`
	route, err = parseLinuxRouteGet([]byte(onLink))
	if err != nil || route.Gateway != "" || route.Dev != "veth0" {
		t.Fatalf("on-link route = %+v, err = %v", route, err)
	}

	if _, err := parseLinuxRouteGet([]byte(`[]`)); err == nil {
		t.Fatal("expected error for empty output")
	}
}
