package config

import (
	"net/netip"
	"strings"
	"testing"
)

const validClientJSON = `{
  "interface": {
    "private_key": "aGVsbG8taGVsbG8taGVsbG8taGVsbG8taGVsbG8tISE=",
    "addresses": ["10.66.0.2/32"],
    "dns": ["10.66.0.1"]
  },
  "peer": {
    "public_key": "d29ybGQtd29ybGQtd29ybGQtd29ybGQtd29ybGQtISE=",
    "preshared_key": "cHNrLXBzay1wc2stcHNrLXBzay1wc2stcHNrLXBzayE=",
    "allowed_ips": ["0.0.0.0/0", "10.66.0.0/24"],
    "persistent_keepalive_seconds": 25
  },
  "transport": {
    "url": "wss://vpn.example.com/ws-abc",
    "cert_pin_sha256": "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
    "user_id": "alice",
    "user_secret": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTEyMzQ="
  }
}`

func TestParseClientAppliesDefaults(t *testing.T) {
	cfg, err := ParseClient([]byte(validClientJSON))
	if err != nil {
		t.Fatalf("ParseClient() error = %v", err)
	}

	if cfg.Interface.MTU != DefaultMTU {
		t.Fatalf("MTU = %d, want %d", cfg.Interface.MTU, DefaultMTU)
	}
}

func TestParseClientRejectsInvalid(t *testing.T) {
	cases := []struct {
		name    string
		old     string
		new     string
		wantErr string
	}{
		{"unknown field", `"dns"`, `"dnss"`, "unknown field"},
		{"bad scheme", "wss://", "https://", "scheme"},
		{"bad pin", `"00112233`, `"zz112233`, "cert_pin_sha256"},
		{"bad user id", `"alice"`, `"al.ice"`, "user_id"},
		{"short key", `"aGVsbG8taGVsbG8taGVsbG8taGVsbG8taGVsbG8tISE="`, `"aGVsbG8="`, "private_key"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(validClientJSON, tc.old, tc.new, 1)
			_, err := ParseClient([]byte(raw))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ParseClient() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestPlainWebSocketDoesNotNeedPin(t *testing.T) {
	raw := strings.Replace(validClientJSON, "wss://vpn.example.com", "ws://127.0.0.1:8080", 1)
	raw = strings.Replace(raw, "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff", "", 1)

	if _, err := ParseClient([]byte(raw)); err != nil {
		t.Fatalf("ParseClient() error = %v", err)
	}
}

func TestUAPI(t *testing.T) {
	cfg, err := ParseClient([]byte(validClientJSON))
	if err != nil {
		t.Fatalf("ParseClient() error = %v", err)
	}

	uapi, err := cfg.UAPI()
	if err != nil {
		t.Fatalf("UAPI() error = %v", err)
	}

	wantLines := []string{
		"private_key=68656c6c6f2d68656c6c6f2d68656c6c6f2d68656c6c6f2d68656c6c6f2d2121",
		"replace_peers=true",
		"public_key=776f726c642d776f726c642d776f726c642d776f726c642d776f726c642d2121",
		"endpoint=" + UAPIEndpoint,
		"persistent_keepalive_interval=25",
		"allowed_ip=0.0.0.0/0",
		"allowed_ip=10.66.0.0/24",
	}

	for _, line := range wantLines {
		if !strings.Contains(uapi, line+"\n") {
			t.Errorf("UAPI() missing line %q\n%s", line, uapi)
		}
	}

	// replace_peers 必须在 public_key 之前，否则会把刚加的 peer 删掉。
	if strings.Index(uapi, "replace_peers") > strings.Index(uapi, "public_key") {
		t.Errorf("replace_peers must come before public_key")
	}
}

func TestServerValidateRequiresLoopback(t *testing.T) {
	cfg := ServerConfig{
		ListenAddr:         "0.0.0.0:8080",
		Path:               "/ws",
		WireGuardAddr:      "127.0.0.1:51820",
		TokenWindowSeconds: DefaultTokenWindowSeconds,
	}

	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("Validate() error = %v, want loopback error", err)
	}

	cfg.ListenAddr = "127.0.0.1:8080"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestDecodeCertPinAcceptsColonFormat(t *testing.T) {
	colon := "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"
	if _, err := DecodeCertPin(colon); err != nil {
		t.Fatalf("DecodeCertPin() error = %v", err)
	}
}

const testUserSecret = "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTEyMzQ="

func newTestServerConfig(users ...UserConfig) ServerConfig {
	return ServerConfig{
		ListenAddr:         "127.0.0.1:18080",
		Path:               "/ws",
		WireGuardAddr:      "127.0.0.1:51820",
		TokenWindowSeconds: DefaultTokenWindowSeconds,
		TunnelCIDR:         netip.MustParsePrefix("10.66.0.1/24"),
		Users:              users,
	}
}

func TestServerValidateUsers(t *testing.T) {
	negative := -1
	cases := map[string][]UserConfig{
		"duplicate address": {
			{ID: "a", Secret: testUserSecret, Address: netip.MustParsePrefix("10.66.0.2/32")},
			{ID: "b", Secret: testUserSecret, Address: netip.MustParsePrefix("10.66.0.2/32")},
		},
		"outside tunnel": {
			{ID: "a", Secret: testUserSecret, Address: netip.MustParsePrefix("10.99.0.2/32")},
		},
		"server address": {
			{ID: "a", Secret: testUserSecret, Address: netip.MustParsePrefix("10.66.0.1/32")},
		},
		"not a host address": {
			{ID: "a", Secret: testUserSecret, Address: netip.MustParsePrefix("10.66.0.0/24")},
		},
		"negative limit": {
			{ID: "a", Secret: testUserSecret, LimitMbps: &negative},
		},
		"bad public key": {
			{ID: "a", Secret: testUserSecret, PublicKey: "not-base64!"},
		},
	}

	for name, users := range cases {
		cfg := newTestServerConfig(users...)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() succeeded, want error", name)
		}
	}

	ok := newTestServerConfig(
		UserConfig{ID: "a", Secret: testUserSecret, Address: netip.MustParsePrefix("10.66.0.2/32")},
		UserConfig{ID: "legacy", Secret: testUserSecret},
	)
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestEffectiveLimitMbps(t *testing.T) {
	zero := 0
	five := 5

	if got := (UserConfig{}).EffectiveLimitMbps(20); got != 20 {
		t.Errorf("default = %d, want 20", got)
	}
	if got := (UserConfig{LimitMbps: &zero}).EffectiveLimitMbps(20); got != 0 {
		t.Errorf("explicit unlimited = %d, want 0", got)
	}
	if got := (UserConfig{LimitMbps: &five}).EffectiveLimitMbps(20); got != 5 {
		t.Errorf("override = %d, want 5", got)
	}
}

func TestValidServerName(t *testing.T) {
	for _, name := range []string{"sg", "vpn.example.com", "jp-1", "Tokyo_2"} {
		if !ValidServerName(name) {
			t.Errorf("ValidServerName(%q) = false", name)
		}
	}

	for _, name := range []string{"", ".hidden", "../etc", "a/b", "has space", strings.Repeat("x", 65)} {
		if ValidServerName(name) {
			t.Errorf("ValidServerName(%q) = true", name)
		}
	}
}
