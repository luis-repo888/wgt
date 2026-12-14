//go:build guitest && !windows && !darwin

package main

import (
	"slices"
	"testing"
)

func TestParseLocaleEnv(t *testing.T) {
	cases := map[string][]string{
		"zh_CN.UTF-8": {"zh_CN"},
		"zh_CN:en_US": {"zh_CN", "en_US"},
		"C.UTF-8":     nil,
		"POSIX":       nil,
		"":            nil,
	}

	for value, want := range cases {
		if got := parseLocaleEnv(value); !slices.Equal(got, want) {
			t.Fatalf("parseLocaleEnv(%q) = %v, want %v", value, got, want)
		}
	}
}
