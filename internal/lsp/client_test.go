package lsp

import (
	"encoding/json"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

// testClient drives a Server over in-process pipes. Later tests reuse it.
type testClient struct {
	t *testing.T

	w        *jsonrpc.Writer
	clientW  *io.PipeWriter
	serverW  *io.PipeWriter
	incoming chan *jsonrpc.Message
	readErr  chan error
	pending  []*jsonrpc.Message
	nextID   int

	runDone    chan struct{}
	readerDone chan struct{}
	runErr     error

	closeOnce sync.Once
}

func newTestClient(t *testing.T) (*testClient, *Server) {
	t.Helper()
	return newTestClientOpts(t, Options{})
}

func newTestClientOpts(t *testing.T, opts Options) (*testClient, *Server) {
	t.Helper()
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	s := NewServer(serverR, serverW, opts)
	c := &testClient{
		t:          t,
		w:          jsonrpc.NewWriter(clientW),
		clientW:    clientW,
		serverW:    serverW,
		incoming:   make(chan *jsonrpc.Message, 16),
		readErr:    make(chan error, 1),
		runDone:    make(chan struct{}),
		readerDone: make(chan struct{}),
	}
	go func() {
		c.runErr = s.Run()
		close(c.runDone)
	}()
	r := jsonrpc.NewReader(clientR)
	go func() {
		defer close(c.readerDone)
		for {
			msg, err := r.Read()
			if err != nil {
				c.readErr <- err
				return
			}
			c.incoming <- msg
		}
	}()
	t.Cleanup(c.close)
	return c, s
}

func (c *testClient) call(method string, params any) (json.RawMessage, *jsonrpc.Error) {
	c.t.Helper()
	c.nextID++
	id := json.RawMessage(strconv.Itoa(c.nextID))
	msg := &jsonrpc.Message{JSONRPC: "2.0", ID: &id, Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			c.t.Fatal(err)
		}
		msg.Params = raw
	}
	if err := c.w.Write(msg); err != nil {
		c.t.Fatal(err)
	}
	for {
		got := c.waitMsg()
		if got.Method != "" && got.ID == nil {
			c.pending = append(c.pending, got)
			continue
		}
		if got.ID == nil || string(*got.ID) != string(id) {
			c.t.Fatalf("response id = %v, want %s", got.ID, id)
		}
		if got.Error != nil {
			return nil, got.Error
		}
		return got.Result, nil
	}
}

func (c *testClient) notify(method string, params any) {
	c.t.Helper()
	msg, err := jsonrpc.NewNotification(method, params)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.w.Write(msg); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testClient) recvNotification(method string) json.RawMessage {
	c.t.Helper()
	for i, msg := range c.pending {
		if msg.Method == method && msg.ID == nil {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return msg.Params
		}
	}
	for {
		got := c.waitMsg()
		if got.Method == method && got.ID == nil {
			return got.Params
		}
		c.pending = append(c.pending, got)
	}
}

func (c *testClient) waitRun() error {
	c.t.Helper()
	timer := time.NewTimer(c.timeout())
	defer timer.Stop()
	select {
	case <-c.runDone:
		return c.runErr
	case <-timer.C:
		c.t.Fatal("timed out waiting for Run to return")
		return nil
	}
}

func (c *testClient) close() {
	c.closeOnce.Do(func() {
		_ = c.clientW.Close()
		timer := time.NewTimer(c.timeout())
		defer timer.Stop()
		select {
		case <-c.runDone:
		case <-timer.C:
			c.t.Error("timed out waiting for Run during close")
		}
		_ = c.serverW.Close()
		readerTimer := time.NewTimer(c.timeout())
		defer readerTimer.Stop()
		select {
		case <-c.readerDone:
		case <-readerTimer.C:
			c.t.Error("timed out waiting for the client reader during close")
		}
	})
}

func (c *testClient) waitMsg() *jsonrpc.Message {
	c.t.Helper()
	timer := time.NewTimer(c.timeout())
	defer timer.Stop()
	select {
	case msg := <-c.incoming:
		return msg
	case err := <-c.readErr:
		c.t.Fatalf("read: %v", err)
		return nil
	case <-timer.C:
		c.t.Fatal("timed out waiting for a message")
		return nil
	}
}

func (c *testClient) timeout() time.Duration {
	if deadline, ok := c.t.Deadline(); ok {
		if d := time.Until(deadline); d > 0 {
			return d
		}
		return time.Millisecond
	}
	return 10 * time.Second
}
