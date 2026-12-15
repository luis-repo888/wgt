//go:build windows || darwin || guitest

package main

import (
	"errors"
	"strings"
	"testing"

	"wgt/internal/ipc"
)

func TestAboutCredits(t *testing.T) {
	texts := textsFor(LanguageChinese)
	cases := []struct {
		name        string
		status      ipc.Status
		statusErr   error
		want        []string
		notExpected string
	}{
		{name: "daemon unavailable", statusErr: errors.New("not running"), want: []string{texts.daemonUnavailable}},
		{name: "same version", status: ipc.Status{Version: "0.1.2"}, want: []string{"0.1.2"}, notExpected: texts.versionMismatch},
		{name: "version mismatch", status: ipc.Status{Version: "0.1.1"}, want: []string{"0.1.1", texts.versionMismatch}},
		{name: "old daemon without version", status: ipc.Status{}, want: []string{unknownDaemonVersion}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := aboutCredits(texts, "0.1.2", tc.status, tc.statusErr)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("credits %q does not contain %q", got, want)
				}
			}
			if tc.notExpected != "" && strings.Contains(got, tc.notExpected) {
				t.Errorf("credits %q should not contain %q", got, tc.notExpected)
			}
		})
	}
}
