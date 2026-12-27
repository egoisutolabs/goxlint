package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"

	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

// ServerNotInitialized is the LSP error code for a request sent before
// initialize succeeds.
const ServerNotInitialized = -32002

const (
	stateInit serverState = iota
	stateRunning
	stateShutdown
)

type serverState int

// handlerFunc handles one LSP request or notification. The result is the
// JSON-RPC result payload. A notification ignores both return values.
type handlerFunc func(params json.RawMessage) (any, *jsonrpc.Error)

// Options configures linting for a Server. Dir is the working directory
// passed to lintrun. Registry is the plugin registry. ConfigPath and Tags
// match the CLI -c and --tags flags.
type Options struct {
	Registry   *config.Registry
	ConfigPath string
	Tags       []string
	Dir        string
}

// Server runs the Language Server Protocol over a JSON-RPC stream.
// Create one with NewServer, register extra methods with Handle, then call Run.
type Server struct {
	r         *jsonrpc.Reader
	w         *jsonrpc.Writer
	handlers  map[string]handlerFunc
	state     serverState
	ready     bool
	rootURI   string
	opts      Options
	documents map[string]*document

	mu sync.Mutex

	// Log receives server-side debug output. A nil Log discards it.
	Log io.Writer
}

// NewServer returns a Server that reads from r and writes to w.
// It registers the initialize, initialized, shutdown, text document, and code action handlers.
func NewServer(r io.Reader, w io.Writer, opts Options) *Server {
	s := &Server{
		r:         jsonrpc.NewReader(r),
		w:         jsonrpc.NewWriter(w),
		handlers:  make(map[string]handlerFunc),
		state:     stateInit,
		opts:      opts,
		documents: make(map[string]*document),
	}
	s.Handle("initialize", s.handleInitialize)
	s.Handle("initialized", s.handleInitialized)
	s.Handle("shutdown", s.handleShutdown)
	s.Handle("textDocument/didOpen", s.handleDidOpen)
	s.Handle("textDocument/didChange", s.handleDidChange)
	s.Handle("textDocument/didSave", s.handleDidSave)
	s.Handle("textDocument/didClose", s.handleDidClose)
	s.Handle("textDocument/codeAction", s.handleCodeAction)
	return s
}

// Handle registers h for method. A later call for the same method replaces
// the previous handler. Call Handle before Run, or from the read loop.
func (s *Server) Handle(method string, h handlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = h
}

// Run reads messages until the client sends exit or the stream ends.
// It returns nil after a clean exit or io.EOF. It returns an error when
// the client sends exit without shutdown, when a write fails, or when
// the transport itself fails. A malformed frame is logged and skipped.
func (s *Server) Run() error {
	for {
		msg, err := s.r.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			s.logf("lsp: read: %v\n", err)
			if !recoverableFrameError(err) {
				return err
			}
			continue
		}
		stop, err := s.dispatch(msg)
		if err != nil {
			return err
		}
		if stop {
			return s.exitStatus()
		}
	}
}

// Notify sends a JSON-RPC notification to the client.
// It is safe to call from any goroutine.
func (s *Server) Notify(method string, params any) error {
	msg, err := jsonrpc.NewNotification(method, params)
	if err != nil {
		return err
	}
	return s.w.Write(msg)
}

// LogMessage sends a window/logMessage notification to the client.
// It is safe to call from any goroutine. A write failure is recorded on Log.
func (s *Server) LogMessage(typ int, msg string) {
	if err := s.Notify("window/logMessage", LogMessageParams{Type: typ, Message: msg}); err != nil {
		s.logf("lsp: window/logMessage: %v\n", err)
	}
}

func (s *Server) dispatch(msg *jsonrpc.Message) (stop bool, err error) {
	if msg.ID != nil {
		return s.handleRequest(msg)
	}
	if msg.Method == "" {
		return false, nil
	}
	return s.handleNotification(msg)
}

func (s *Server) handleRequest(msg *jsonrpc.Message) (bool, error) {
	if msg.Method == "exit" {
		return true, nil
	}
	if !s.ready && msg.Method != "initialize" {
		return false, s.writeError(msg.ID, ServerNotInitialized, "server not initialized")
	}
	if s.state == stateShutdown {
		return false, s.writeError(msg.ID, jsonrpc.InvalidRequest, "server is shutting down")
	}
	h := s.handler(msg.Method)
	if h == nil {
		return false, s.writeError(msg.ID, jsonrpc.MethodNotFound, "method not found: "+msg.Method)
	}
	result, rpcErr := s.callHandler(h, msg.Params)
	if rpcErr != nil {
		return false, s.writeRPCError(msg.ID, rpcErr)
	}
	resp, err := jsonrpc.NewResponse(msg.ID, result)
	if err != nil {
		return false, s.writeError(msg.ID, jsonrpc.InternalError, err.Error())
	}
	return false, s.w.Write(resp)
}

func (s *Server) handleNotification(msg *jsonrpc.Message) (bool, error) {
	if msg.Method == "exit" {
		return true, nil
	}
	if !s.ready || s.state == stateShutdown {
		return false, nil
	}
	if strings.HasPrefix(msg.Method, "$/") {
		return false, nil
	}
	h := s.handler(msg.Method)
	if h == nil {
		return false, nil
	}
	if _, rpcErr := s.callHandler(h, msg.Params); rpcErr != nil {
		s.logf("lsp: %s: %s\n", msg.Method, rpcErr.Message)
	}
	return false, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleInitialize(params json.RawMessage) (any, *jsonrpc.Error) {
	if s.ready {
		return nil, &jsonrpc.Error{Code: jsonrpc.InvalidRequest, Message: "server already initialized"}
	}
	var p InitializeParams
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.InvalidParams, Message: err.Error()}
		}
	}
	if p.RootURI != nil {
		s.rootURI = *p.RootURI
	}
	s.ready = true
	return InitializeResult{
		Capabilities: ServerCapabilities{
			TextDocumentSync: &TextDocumentSyncOptions{
				OpenClose: true,
				Change:    SyncFull,
				Save:      &SaveOptions{IncludeText: true},
			},
			CodeActionProvider: true,
		},
		ServerInfo: &ServerInfo{Name: "goxlint", Version: ""},
	}, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleInitialized(json.RawMessage) (any, *jsonrpc.Error) {
	if s.ready && s.state != stateShutdown {
		s.state = stateRunning
	}
	return nil, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleShutdown(json.RawMessage) (any, *jsonrpc.Error) {
	s.state = stateShutdown
	return nil, nil
}

func (s *Server) handler(method string) handlerFunc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handlers[method]
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) callHandler(h handlerFunc, params json.RawMessage) (result any, rpcErr *jsonrpc.Error) {
	defer func() {
		if rec := recover(); rec != nil {
			result = nil
			rpcErr = &jsonrpc.Error{Code: jsonrpc.InternalError, Message: fmt.Sprint(rec)}
		}
	}()
	return h(params)
}

func (s *Server) writeError(id *json.RawMessage, code int, msg string) error {
	return s.w.Write(jsonrpc.NewErrorResponse(id, code, msg))
}

func (s *Server) writeRPCError(id *json.RawMessage, rpcErr *jsonrpc.Error) error {
	return s.writeError(id, rpcErr.Code, rpcErr.Message)
}

func (s *Server) exitStatus() error {
	if s.state == stateShutdown {
		return nil
	}
	return errors.New("lsp: exit without shutdown")
}

func (s *Server) logf(format string, args ...any) {
	if s.Log == nil {
		return
	}
	fmt.Fprintf(s.Log, format, args...)
}

// recoverableFrameError reports a Content-Length or JSON decode failure.
// The next Read can still succeed. A closed or broken transport cannot.
func recoverableFrameError(err error) bool {
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) || errors.Is(err, net.ErrClosed) {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Content-Length") ||
		strings.Contains(msg, "malformed header") ||
		strings.Contains(msg, "invalid JSON body") ||
		strings.Contains(msg, "truncated header") ||
		strings.Contains(msg, "truncated body")
}
