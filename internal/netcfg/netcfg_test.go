package netcfg

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func prefixes(values ...string) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		result = append(result, netip.MustParsePrefix(value))
	}
	return result
}

func TestSplitDefaultRoutes(t *testing.T) {
	got := splitDefaultRoutes(prefixes("0.0.0.0/0", "::/0", "10.66.0.5/24"))
	want := prefixes("0.0.0.0/1", "128.0.0.0/1", "::/1", "8000::/1", "10.66.0.0/24")

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("splitDefaultRoutes() = %v, want %v", got, want)
	}
}

func TestHasDefaultRoute(t *testing.T) {
	if hasDefaultRoute(prefixes("10.0.0.0/8")) {
		t.Error("split tunnel reported as default route")
	}

	if !hasDefaultRoute(prefixes("10.0.0.0/8", "0.0.0.0/0")) {
		t.Error("full tunnel not detected")
	}
}

func TestServersNeedingExclusion(t *testing.T) {
	server := netip.MustParseAddr("203.0.113.10")

	tests := []struct {
		name   string
		routes []netip.Prefix
		want   []netip.Addr
	}{
		{"split tunnel", prefixes("10.66.0.0/24"), nil},
		{"full tunnel", prefixes("10.66.0.0/24", "0.0.0.0/0"), []netip.Addr{server}},
		{"route covers server", prefixes("203.0.113.0/24"), []netip.Addr{server}},
		{"ipv6 default only", prefixes("::/0"), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := serversNeedingExclusion([]netip.Addr{server}, tt.routes)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("serversNeedingExclusion() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUndoStackRunsInReverseAndCollectsErrors(t *testing.T) {
	var order []int
	undo := &undoStack{}
	undo.push(func() error { order = append(order, 1); return nil })
	undo.push(func() error { order = append(order, 2); return errors.New("step 2 failed") })
	undo.push(func() error { order = append(order, 3); return nil })

	err := undo.run()

	if !reflect.DeepEqual(order, []int{3, 2, 1}) {
		t.Fatalf("order = %v, want [3 2 1]", order)
	}

	if err == nil || !strings.Contains(err.Error(), "step 2") {
		t.Fatalf("run() error = %v", err)
	}
}

func TestParseDarwinRouteGet(t *testing.T) {
	output := `   route to: 203.0.113.10
destination: default
       mask: default
    gateway: 192.168.1.1
  interface: en0
      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING>
`
	route, err := parseDarwinRouteGet(output)
	if err != nil {
		t.Fatalf("parseDarwinRouteGet() error = %v", err)
	}

	if route.gateway != "192.168.1.1" || route.iface != "en0" {
		t.Fatalf("route = %+v", route)
	}

	if _, err := parseDarwinRouteGet("route: not in table\n"); err == nil {
		t.Fatal("expected error for missing interface")
	}
}

func TestBuildScutilDNSScript(t *testing.T) {
	script := buildScutilDNSScript([]netip.Addr{netip.MustParseAddr("10.66.0.1"), netip.MustParseAddr("1.1.1.1")})

	for _, line := range []string{
		"d.add ServerAddresses * 10.66.0.1 1.1.1.1",
		`d.add SupplementalMatchDomains * ""`,
		"set " + dnsServiceKey,
	} {
		if !strings.Contains(script, line+"\n") {
			t.Errorf("script missing %q:\n%s", line, script)
		}
	}
}
