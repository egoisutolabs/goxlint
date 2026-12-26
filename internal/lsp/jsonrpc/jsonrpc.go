// Package jsonrpc reads and writes JSON-RPC 2.0 messages framed with
// Content-Length headers over a byte stream.
package jsonrpc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const jsonrpcVersion = "2.0"

// Standard JSON-RPC 2.0 error codes.
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
)

// Message is one JSON-RPC 2.0 request, notification, or response.
// ID is raw JSON so that both numbers and strings round-trip.
type Message struct {
	JSONRPC string           `json:"jsonrpc,omitempty"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *Error           `json:"error,omitempty"`
}

// Error is a JSON-RPC 2.0 error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Reader reads framed JSON-RPC 2.0 messages from a stream.
type Reader struct {
	r *bufio.Reader
}

// NewReader returns a Reader that reads framed messages from r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReader(r)}
}

// Read returns the next message. It returns io.EOF when the stream ends
// between messages. A malformed header or body returns an error that names
// the problem.
func (r *Reader) Read() (*Message, error) {
	n, err := r.contentLength()
	if err != nil {
		return nil, err
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r.r, body); err != nil {
		return nil, fmt.Errorf("truncated body: %w", err)
	}
	var msg Message
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	return &msg, nil
}

// contentLength reads headers up to the blank line and returns Content-Length.
// Content-Type and other unknown headers are ignored.
func (r *Reader) contentLength() (int, error) {
	length := -1
	sawHeader := false
	for {
		line, err := r.r.ReadString('\n')
		if err != nil {
			return 0, headerReadError(err, line, sawHeader)
		}
		sawHeader = true
		name, value, blank, err := splitHeader(line)
		if err != nil {
			return 0, err
		}
		if blank {
			break
		}
		if strings.EqualFold(name, "Content-Length") {
			n, err := parseContentLength(value)
			if err != nil {
				return 0, err
			}
			length = n
		}
	}
	if length < 0 {
		return 0, errors.New("missing Content-Length")
	}
	return length, nil
}

func headerReadError(err error, line string, sawHeader bool) error {
	if errors.Is(err, io.EOF) && line == "" && !sawHeader {
		return io.EOF
	}
	if line == "" {
		return fmt.Errorf("truncated header: %w", err)
	}
	return fmt.Errorf("truncated header: incomplete line")
}

func splitHeader(line string) (name, value string, blank bool, err error) {
	if !strings.HasSuffix(line, "\r\n") {
		return "", "", false, errors.New("malformed header: missing CRLF")
	}
	line = line[:len(line)-2]
	if line == "" {
		return "", "", true, nil
	}
	name, value, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", false, fmt.Errorf("malformed header %q", line)
	}
	return strings.TrimSpace(name), strings.TrimSpace(value), false, nil
}

func parseContentLength(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("malformed Content-Length %q", value)
	}
	return n, nil
}

// Writer writes framed JSON-RPC 2.0 messages to a stream.
// Concurrent Write calls do not interleave.
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

// NewWriter returns a Writer that writes framed messages to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Write marshals m and writes one Content-Length frame in a single Write call.
func (w *Writer) Write(m *Message) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal message: %w", err)
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	frame := append([]byte(header), body...)
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.w.Write(frame)
	return err
}

// NewNotification returns a JSON-RPC 2.0 notification with the given method
// and params. A nil params value omits the params field.
func NewNotification(method string, params any) (*Message, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal params: %w", err)
	}
	msg := &Message{JSONRPC: jsonrpcVersion, Method: method}
	if string(raw) != "null" {
		msg.Params = raw
	}
	return msg, nil
}

// NewResponse returns a JSON-RPC 2.0 success response. A nil result is
// encoded as JSON null so the response stays valid.
func NewResponse(id *json.RawMessage, result any) (*Message, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("marshal result: %w", err)
	}
	return &Message{JSONRPC: jsonrpcVersion, ID: id, Result: raw}, nil
}

// NewErrorResponse returns a JSON-RPC 2.0 error response.
// A nil id is encoded as JSON null, as required when the request ID is unknown.
func NewErrorResponse(id *json.RawMessage, code int, msg string) *Message {
	if id == nil {
		raw := json.RawMessage("null")
		id = &raw
	}
	return &Message{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Error:   &Error{Code: code, Message: msg},
	}
}
