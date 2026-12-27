package lsp

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

func TestLifecycleInitializeShutdownExit(t *testing.T) {
	c, _ := newTestClient(t)
	result := initializeSession(t, c)
	raw := string(result)
	for _, want := range []string{`"openClose":true`, `"change":1`, `"save":{"includeText":true}`} {
		if !strings.Contains(raw, want) {
			t.Errorf("InitializeResult %s does not contain %s", raw, want)
		}
	}
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown: %+v", rpcErr)
	}
	c.notify("exit", nil)
	if err := c.waitRun(); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}

func TestRequestBeforeInitialize(t *testing.T) {
	c, _ := newTestClient(t)
	_, rpcErr := c.call("shutdown", nil)
	if rpcErr == nil || rpcErr.Code != ServerNotInitialized {
		t.Fatalf("error = %+v, want code %d", rpcErr, ServerNotInitialized)
	}
}

func TestRequestAfterShutdown(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown: %+v", rpcErr)
	}
	_, rpcErr := c.call("shutdown", nil)
	if rpcErr == nil || rpcErr.Code != jsonrpc.InvalidRequest {
		t.Fatalf("error = %+v, want code %d", rpcErr, jsonrpc.InvalidRequest)
	}
}

func TestUnknownRequest(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	_, rpcErr := c.call("textDocument/hover", nil)
	if rpcErr == nil || rpcErr.Code != jsonrpc.MethodNotFound {
		t.Fatalf("error = %+v, want code %d", rpcErr, jsonrpc.MethodNotFound)
	}
}

func TestNotificationsAfterShutdownIgnored(t *testing.T) {
	c, s := newTestClient(t)
	initializeSession(t, c)
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown: %+v", rpcErr)
	}
	var called atomic.Bool
	s.Handle("test/note", func(json.RawMessage) (any, *jsonrpc.Error) {
		called.Store(true)
		return nil, nil
	})
	c.notify("initialized", struct{}{})
	c.notify("test/note", nil)
	_, rpcErr := c.call("shutdown", nil)
	if rpcErr == nil || rpcErr.Code != jsonrpc.InvalidRequest {
		t.Fatalf("error = %+v, want code %d", rpcErr, jsonrpc.InvalidRequest)
	}
	if called.Load() {
		t.Fatal("notification handler ran after shutdown")
	}
	c.notify("exit", nil)
	if err := c.waitRun(); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}

func TestNotificationsBeforeInitializeIgnored(t *testing.T) {
	c, s := newTestClient(t)
	var called atomic.Bool
	s.Handle("test/note", func(json.RawMessage) (any, *jsonrpc.Error) {
		called.Store(true)
		return nil, nil
	})
	c.notify("initialized", struct{}{})
	c.notify("test/note", nil)
	initializeSession(t, c)
	if called.Load() {
		t.Fatal("notification handler ran before initialize")
	}
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown: %+v", rpcErr)
	}
}

func TestUnknownNotificationIgnored(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	c.notify("workspace/didChangeConfiguration", map[string]any{})
	c.notify("$/cancelRequest", map[string]int{"id": 1})
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown after ignored notifications: %+v", rpcErr)
	}
}

func TestPanickingHandler(t *testing.T) {
	c, s := newTestClient(t)
	s.Handle("test/panic", func(json.RawMessage) (any, *jsonrpc.Error) {
		panic("boom")
	})
	initializeSession(t, c)
	_, rpcErr := c.call("test/panic", nil)
	if rpcErr == nil || rpcErr.Code != jsonrpc.InternalError {
		t.Fatalf("error = %+v, want code %d", rpcErr, jsonrpc.InternalError)
	}
	if rpcErr.Message != "boom" {
		t.Fatalf("panic message = %q, want boom", rpcErr.Message)
	}
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown after panic: %+v", rpcErr)
	}
}

func TestExitWithoutShutdown(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	c.notify("exit", nil)
	if err := c.waitRun(); err == nil {
		t.Fatal("Run = nil, want error for exit without shutdown")
	}
}

func TestLogMessage(t *testing.T) {
	c, s := newTestClient(t)
	initializeSession(t, c)
	s.LogMessage(MessageInfo, "ready")
	params := c.recvNotification("window/logMessage")
	var got LogMessageParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != MessageInfo || got.Message != "ready" {
		t.Fatalf("LogMessageParams = %+v", got)
	}
}

func TestRunEOF(t *testing.T) {
	c, _ := newTestClient(t)
	if err := c.clientW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.waitRun(); err != nil {
		t.Fatalf("Run = %v, want nil on EOF", err)
	}
}

func TestMalformedFrameContinues(t *testing.T) {
	var log bytes.Buffer
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	s := NewServer(serverR, serverW, Options{})
	s.Log = &log
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	t.Cleanup(func() {
		_ = clientW.Close()
		_ = serverW.Close()
		_ = clientR.Close()
		_ = serverR.Close()
	})

	if _, err := io.WriteString(clientW, "Content-Type: application/json\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	if err := clientW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Run")
	}
	if !strings.Contains(log.String(), "Content-Length") {
		t.Fatalf("log %q does not mention the malformed frame", log.String())
	}
}

func TestRunClosedPipe(t *testing.T) {
	serverR, clientW := io.Pipe()
	clientR, serverW := io.Pipe()
	s := NewServer(serverR, serverW, Options{})
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	t.Cleanup(func() {
		_ = clientW.Close()
		_ = serverW.Close()
		_ = clientR.Close()
		_ = serverR.Close()
	})

	if err := serverR.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run = nil, want a closed-pipe error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the read pipe closed")
	}
}

func initializeSession(t *testing.T, c *testClient) json.RawMessage {
	t.Helper()
	root := "file:///tmp/proj"
	result, rpcErr := c.call("initialize", InitializeParams{
		RootURI:      &root,
		Capabilities: json.RawMessage(`{}`),
	})
	if rpcErr != nil {
		t.Fatalf("initialize: %+v", rpcErr)
	}
	c.notify("initialized", struct{}{})
	return result
}
