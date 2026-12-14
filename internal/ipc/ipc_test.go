//go:build !windows

package ipc

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestServeAndCall(t *testing.T) {
	SocketPath = filepath.Join(t.TempDir(), "control.sock")

	ln, err := Listen()
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var received Request
	go func() {
		_ = Serve(ctx, ln, func(ctx context.Context, req Request) Response {
			received = req
			return Response{Status: Status{State: StateConnected, RxBytes: 42}}
		})
	}()

	callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer callCancel()

	resp, err := Call(callCtx, Request{Command: CommandImportConfig, Config: json.RawMessage(`{"a":1}`)})
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}

	if resp.Status.State != StateConnected || resp.Status.RxBytes != 42 {
		t.Fatalf("response = %+v", resp)
	}

	if received.Command != CommandImportConfig || string(received.Config) != `{"a":1}` {
		t.Fatalf("received = %+v", received)
	}
}

func TestCallWithoutDaemon(t *testing.T) {
	SocketPath = filepath.Join(t.TempDir(), "missing.sock")

	_, err := Call(context.Background(), Request{Command: CommandStatus})
	if err == nil {
		t.Fatal("Call() expected error when daemon is not running")
	}
}
