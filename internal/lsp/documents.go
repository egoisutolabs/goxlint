package lsp

import (
	"encoding/json"

	"github.com/egoisutolabs/goxlint/internal/engine"
	"github.com/egoisutolabs/goxlint/internal/lintrun"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

// document is one open buffer. diags holds the last engine diagnostics so a
// later code-action handler can recover the original finding from Data.
// linted is the buffer that produced diags. didChange updates text without
// linting, so code actions must ignore a document whose text no longer matches.
type document struct {
	uri     string
	path    string
	version int
	text    []byte
	linted  []byte
	diags   []engine.Diagnostic
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleDidOpen(params json.RawMessage) (any, *jsonrpc.Error) {
	var p DidOpenTextDocumentParams
	if err := json.Unmarshal(params, &p); err != nil {
		s.LogMessage(MessageError, err.Error())
		return nil, nil
	}
	path, err := URIToPath(p.TextDocument.URI)
	if err != nil {
		s.LogMessage(MessageError, err.Error())
		return nil, nil
	}
	doc := &document{
		uri:     p.TextDocument.URI,
		path:    path,
		version: p.TextDocument.Version,
		text:    []byte(p.TextDocument.Text),
	}
	s.documents[doc.uri] = doc
	s.lint(doc)
	return nil, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleDidChange(params json.RawMessage) (any, *jsonrpc.Error) {
	var p DidChangeTextDocumentParams
	if err := json.Unmarshal(params, &p); err != nil {
		s.LogMessage(MessageError, err.Error())
		return nil, nil
	}
	doc := s.documents[p.TextDocument.URI]
	if doc == nil {
		return nil, nil
	}
	doc.version = p.TextDocument.Version
	if n := len(p.ContentChanges); n > 0 {
		doc.text = []byte(p.ContentChanges[n-1].Text)
	}
	return nil, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleDidSave(params json.RawMessage) (any, *jsonrpc.Error) {
	var p DidSaveTextDocumentParams
	if err := json.Unmarshal(params, &p); err != nil {
		s.LogMessage(MessageError, err.Error())
		return nil, nil
	}
	doc := s.documents[p.TextDocument.URI]
	if doc == nil {
		path, err := URIToPath(p.TextDocument.URI)
		if err != nil {
			s.LogMessage(MessageError, err.Error())
			return nil, nil
		}
		doc = &document{uri: p.TextDocument.URI, path: path}
		s.documents[doc.uri] = doc
	}
	if p.Text != nil {
		doc.text = []byte(*p.Text)
	}
	s.lint(doc)
	return nil, nil
}

//goxlint:ignore anti-slop/no-any-returns handlerFunc returns a JSON-RPC payload that encoding/json marshals
func (s *Server) handleDidClose(params json.RawMessage) (any, *jsonrpc.Error) {
	var p DidCloseTextDocumentParams
	if err := json.Unmarshal(params, &p); err != nil {
		s.LogMessage(MessageError, err.Error())
		return nil, nil
	}
	delete(s.documents, p.TextDocument.URI)
	s.publishDiagnostics(p.TextDocument.URI, nil, []Diagnostic{})
	return nil, nil
}

func (s *Server) lint(doc *document) {
	result, err := lintrun.Lint(lintrun.Request{
		Dir:        s.opts.Dir,
		Filename:   doc.path,
		Source:     doc.text,
		ConfigPath: s.opts.ConfigPath,
		Tags:       s.opts.Tags,
		Registry:   s.opts.Registry,
	})
	if err != nil {
		s.LogMessage(MessageError, err.Error())
		doc.diags = nil
		doc.linted = append([]byte(nil), doc.text...)
		s.publishDiagnostics(doc.uri, &doc.version, []Diagnostic{})
		return
	}
	if result.Ignored {
		doc.diags = nil
		doc.linted = append([]byte(nil), doc.text...)
		s.publishDiagnostics(doc.uri, &doc.version, []Diagnostic{})
		return
	}
	for _, loadErr := range result.LoadErrors {
		s.LogMessage(MessageWarning, loadErr.Error())
	}
	doc.diags = result.Diagnostics
	doc.linted = append([]byte(nil), doc.text...)
	s.publishDiagnostics(doc.uri, &doc.version, toDiagnostics(doc.text, result.Diagnostics, result.Files, doc.path))
}

func (s *Server) publishDiagnostics(uri string, version *int, diags []Diagnostic) {
	if diags == nil {
		diags = []Diagnostic{}
	}
	if err := s.Notify("textDocument/publishDiagnostics", PublishDiagnosticsParams{
		URI:         uri,
		Version:     version,
		Diagnostics: diags,
	}); err != nil {
		s.logf("lsp: textDocument/publishDiagnostics: %v\n", err)
	}
}
