//go:build windows || darwin || guitest

package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"wgt/internal/ipc"
)

const testSecret = "0123456789abcdef01234567"

func TestRedactSecrets(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "status json",
			input: `"server_url": "wss://vpn.example.com/` + testSecret + `",`,
			want:  `"server_url": "wss://vpn.example.com/<secret-path>",`,
		},
		{
			name:  "dial error with port and query",
			input: `error="Get https://vpn.example.com:8443/` + testSecret + `?x=1: EOF"`,
			want:  `error="Get https://vpn.example.com:8443/<secret-path> EOF"`,
		},
		{
			name:  "url without path is kept",
			input: "server=wss://vpn.example.com done",
			want:  "server=wss://vpn.example.com done",
		},
		{
			name:  "file paths are kept",
			input: "path=/etc/wgt/client.json interface=utun6",
			want:  "path=/etc/wgt/client.json interface=utun6",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(redactSecrets([]byte(tt.input))); got != tt.want {
				t.Errorf("redactSecrets() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDiagnosticsFileName(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 4, 5, 0, time.Local)

	if got := diagnosticsFileName(now); got != "wgt-diagnostics-20261214-150405.zip" {
		t.Errorf("diagnosticsFileName() = %q", got)
	}
}

func TestFormatStatus(t *testing.T) {
	ok := string(formatStatus("0.2.0", ipc.Status{State: ipc.StateConnected, Version: "0.1.0"}, nil))
	for _, want := range []string{"gui version: 0.2.0", `"state": "connected"`, `"version": "0.1.0"`} {
		if !strings.Contains(ok, want) {
			t.Errorf("status text missing %q:\n%s", want, ok)
		}
	}

	failed := string(formatStatus("0.2.0", ipc.Status{}, errors.New("daemon down")))
	if !strings.Contains(failed, "status error: daemon down") {
		t.Errorf("status text missing error:\n%s", failed)
	}
}

func TestWriteDiagnosticsZipRedactsEveryFile(t *testing.T) {
	files := []diagnosticFile{
		{name: "status.txt", content: []byte("wss://vpn.example.com/" + testSecret)},
		{name: "logs/wgt-client.log", content: []byte("dial https://vpn.example.com/" + testSecret + " failed")},
	}

	var buffer bytes.Buffer
	if err := writeDiagnosticsZip(&buffer, files, time.Now()); err != nil {
		t.Fatalf("writeDiagnosticsZip() error = %v", err)
	}

	archive, err := zip.NewReader(bytes.NewReader(buffer.Bytes()), int64(buffer.Len()))
	if err != nil {
		t.Fatalf("read zip: %v", err)
	}

	if len(archive.File) != len(files) {
		t.Fatalf("zip has %d files, want %d", len(archive.File), len(files))
	}

	for _, entry := range archive.File {
		content := readZipEntry(t, entry)
		if strings.Contains(content, testSecret) {
			t.Errorf("%s still contains the secret path: %q", entry.Name, content)
		}
	}
}

func readZipEntry(t *testing.T, entry *zip.File) string {
	t.Helper()

	reader, err := entry.Open()
	if err != nil {
		t.Fatalf("open %s: %v", entry.Name, err)
	}
	defer reader.Close()

	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %s: %v", entry.Name, err)
	}

	return string(content)
}
