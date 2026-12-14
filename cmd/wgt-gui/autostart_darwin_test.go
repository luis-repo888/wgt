//go:build darwin

package main

import (
	"os"
	"strings"
	"testing"
)

func TestLaunchAgentLoginItem(t *testing.T) {
	item := &launchAgentLoginItem{home: t.TempDir(), executable: "/Applications/wgt & co.app/Contents/MacOS/wgt-gui"}

	enabled, err := item.isEnabled()
	if err != nil || enabled {
		t.Fatalf("enabled = %v, err = %v", enabled, err)
	}

	if err := item.enable(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(item.plistPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>com.wgt.gui</string>", "wgt &amp; co.app", "<string>-autostart</string>"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("plist missing %q:\n%s", want, raw)
		}
	}

	if err := item.disable(); err != nil {
		t.Fatal(err)
	}
	if err := item.disable(); err != nil {
		t.Fatalf("disable twice: %v", err)
	}
	enabled, err = item.isEnabled()
	if err != nil || enabled {
		t.Fatalf("after disable enabled = %v, err = %v", enabled, err)
	}
}

func TestParseAppleLanguages(t *testing.T) {
	got := parseAppleLanguages("(\n    \"zh-Hans-CN\",\n    \"en-CN\"\n)\n")
	if len(got) != 2 || got[0] != "zh-Hans-CN" || got[1] != "en-CN" {
		t.Fatalf("got %v", got)
	}
}
