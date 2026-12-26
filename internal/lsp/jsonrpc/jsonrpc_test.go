package jsonrpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestRoundTripRequestNotificationResponse(t *testing.T) {
	id := rawID("1")
	req := &Message{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "initialize",
		Params:  json.RawMessage(`{"ok":true}`),
	}
	note, err := NewNotification("initialized", struct {
		Client string `json:"client"`
	}{Client: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := NewResponse(id, struct {
		N int `json:"n"`
	}{N: 2})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		msg  *Message
	}{
		{"request", req},
		{"notification", note},
		{"response", resp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := NewWriter(&buf).Write(tc.msg); err != nil {
				t.Fatal(err)
			}
			got, err := NewReader(&buf).Read()
			if err != nil {
				t.Fatal(err)
			}
			assertMessage(t, got, tc.msg)
		})
	}
}

func TestNumberAndStringIDs(t *testing.T) {
	for _, id := range []string{"1", `"abc"`} {
		t.Run(id, func(t *testing.T) {
			msg := &Message{JSONRPC: "2.0", ID: rawID(id), Method: "ping"}
			var buf bytes.Buffer
			if err := NewWriter(&buf).Write(msg); err != nil {
				t.Fatal(err)
			}
			got, err := NewReader(&buf).Read()
			if err != nil {
				t.Fatal(err)
			}
			if got.ID == nil || string(*got.ID) != id {
				t.Fatalf("ID = %v, want %s", got.ID, id)
			}
		})
	}
}

func TestTwoMessagesBackToBack(t *testing.T) {
	first, err := NewNotification("one", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewNotification("two", struct {
		N int `json:"n"`
	}{N: 2})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.Write(first); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(second); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&buf)
	got, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	assertMessage(t, got, first)
	got, err = r.Read()
	if err != nil {
		t.Fatal(err)
	}
	assertMessage(t, got, second)
}

func TestMissingContentLength(t *testing.T) {
	frame := "Content-Type: application/json\r\n\r\n{}"
	_, err := NewReader(strings.NewReader(frame)).Read()
	if err == nil {
		t.Fatal("expected error for missing Content-Length")
	}
	if !strings.Contains(err.Error(), "Content-Length") {
		t.Fatalf("error %q does not name Content-Length", err)
	}
}

func TestTruncatedBody(t *testing.T) {
	frame := "Content-Length: 20\r\n\r\n{\"jsonrpc\":\"2.0\"}"
	_, err := NewReader(strings.NewReader(frame)).Read()
	if err == nil {
		t.Fatal("expected error for truncated body")
	}
	if !strings.Contains(err.Error(), "truncated body") {
		t.Fatalf("error %q does not name truncated body", err)
	}
}

func TestEOFAfterLastMessage(t *testing.T) {
	msg, err := NewNotification("exit", nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(msg); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&buf)
	if _, err := r.Read(); err != nil {
		t.Fatal(err)
	}
	_, err = r.Read()
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Read after last message = %v, want io.EOF", err)
	}
}

func TestContentTypeHeaderIgnored(t *testing.T) {
	body := `{"jsonrpc":"2.0","method":"ping"}`
	frame := fmt.Sprintf("Content-Length: %d\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n%s", len(body), body)
	got, err := NewReader(strings.NewReader(frame)).Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "ping" {
		t.Fatalf("Method = %q, want ping", got.Method)
	}
}

func TestConcurrentWrite(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	const n = 50
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			msg, err := NewNotification("tick", struct {
				I int `json:"i"`
			}{I: i})
			if err != nil {
				t.Errorf("NewNotification: %v", err)
				return
			}
			if err := w.Write(msg); err != nil {
				t.Errorf("Write: %v", err)
			}
		}(i)
	}
	wg.Wait()

	r := NewReader(&buf)
	seen := make([]bool, n)
	for i := 0; i < n; i++ {
		msg, err := r.Read()
		if err != nil {
			t.Fatalf("Read frame %d: %v", i, err)
		}
		var params struct{ I int }
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			t.Fatalf("params: %v", err)
		}
		if params.I < 0 || params.I >= n || seen[params.I] {
			t.Fatalf("unexpected or duplicate index %d", params.I)
		}
		seen[params.I] = true
	}
	if _, err := r.Read(); !errors.Is(err, io.EOF) {
		t.Fatalf("Read after %d frames = %v, want io.EOF", n, err)
	}
}

func TestWriterFrameMatchesContentLength(t *testing.T) {
	msg, err := NewNotification("ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(msg); err != nil {
		t.Fatal(err)
	}
	frame := buf.String()
	header, body, ok := strings.Cut(frame, "\r\n\r\n")
	if !ok {
		t.Fatalf("missing header terminator in %q", frame)
	}
	want := fmt.Sprintf("Content-Length: %d", len(body))
	if header != want {
		t.Fatalf("header = %q, want %q", header, want)
	}
}

func TestErrorResponse(t *testing.T) {
	id := rawID(`"req"`)
	msg := NewErrorResponse(id, MethodNotFound, "no such method")
	var buf bytes.Buffer
	if err := NewWriter(&buf).Write(msg); err != nil {
		t.Fatal(err)
	}
	got, err := NewReader(&buf).Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Error == nil || got.Error.Code != MethodNotFound || got.Error.Message != "no such method" {
		t.Fatalf("Error = %+v", got.Error)
	}
	if got.ID == nil || string(*got.ID) != `"req"` {
		t.Fatalf("ID = %v, want \"req\"", got.ID)
	}
}

func TestErrorResponseNullID(t *testing.T) {
	msg := NewErrorResponse(nil, ParseError, "parse error")
	body, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"id":null`)) {
		t.Fatalf("marshaled %s, want \"id\":null", body)
	}

	note, err := NewNotification("exit", nil)
	if err != nil {
		t.Fatal(err)
	}
	noteBody, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(noteBody, []byte(`"id"`)) {
		t.Fatalf("notification marshaled %s, want id omitted", noteBody)
	}
}

func rawID(s string) *json.RawMessage {
	id := json.RawMessage(s)
	return &id
}

func assertMessage(t *testing.T, got, want *Message) {
	t.Helper()
	if got.JSONRPC != want.JSONRPC || got.Method != want.Method {
		t.Fatalf("got jsonrpc=%q method=%q, want jsonrpc=%q method=%q", got.JSONRPC, got.Method, want.JSONRPC, want.Method)
	}
	if !rawEqual(got.ID, want.ID) {
		t.Fatalf("ID = %s, want %s", rawString(got.ID), rawString(want.ID))
	}
	if !bytes.Equal(got.Params, want.Params) {
		t.Fatalf("Params = %s, want %s", got.Params, want.Params)
	}
	if !bytes.Equal(got.Result, want.Result) {
		t.Fatalf("Result = %s, want %s", got.Result, want.Result)
	}
}

func rawEqual(a, b *json.RawMessage) bool {
	if a == nil || b == nil {
		return a == b
	}
	return bytes.Equal(*a, *b)
}

func rawString(id *json.RawMessage) string {
	if id == nil {
		return "<nil>"
	}
	return string(*id)
}
