package cli

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/lsp"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

func TestLSPDiagnosticsMatchCLIStdin(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "internal", "lsp", "testdata", "module"))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	src := "package pkg\n\nvar label = \"日本語\"; var bad = 1\nvar typed = \"buffer\"\n"
	plugin := lspEqualityPlugin()
	path := filepath.Join(dir, "pkg", "buffer.go")

	published := lintWithLSP(t, dir, path, src, plugin)
	var stdout, stderr bytes.Buffer
	code := run([]string{"--stdin-filename", path, "--format=json"}, strings.NewReader(src), &stdout, &stderr, plugin)
	if code != 1 {
		t.Fatalf("cli exit %d: %s; %s", code, &stdout, &stderr)
	}
	var cliDiags []struct {
		Rule    string
		Message string
		Line    int
		Column  int
	}
	if err := json.Unmarshal(stdout.Bytes(), &cliDiags); err != nil {
		t.Fatal(err)
	}
	if len(cliDiags) != len(published) {
		t.Fatalf("cli %d diagnostics, lsp %d: %s vs %#v", len(cliDiags), len(published), &stdout, published)
	}

	mapper := lsp.NewMapper([]byte(src))
	for i, cliDiag := range cliDiags {
		lspDiag := published[i]
		if lspDiag.Code != cliDiag.Rule {
			t.Errorf("diag %d code = %q, cli rule %q", i, lspDiag.Code, cliDiag.Rule)
		}
		if lspDiag.Message != cliDiag.Message {
			t.Errorf("diag %d message = %q, cli %q", i, lspDiag.Message, cliDiag.Message)
		}
		line, col := mapperLineColumn(mapper, lspDiag.Range.Start)
		if line != cliDiag.Line || col != cliDiag.Column {
			t.Errorf("diag %d position = %d:%d, cli %d:%d", i, line, col, cliDiag.Line, cliDiag.Column)
		}
	}
}

func mapperLineColumn(m *lsp.Mapper, pos lsp.Position) (int, int) {
	off := m.Offset(pos)
	lineStart := m.Offset(lsp.Position{Line: pos.Line, Character: 0})
	return int(pos.Line) + 1, off - lineStart + 1
}

func lintWithLSP(t *testing.T, dir, path, src string, plugin goxlint.Plugin) []lsp.Diagnostic {
	t.Helper()
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	s := lsp.NewServer(serverR, serverW, lsp.Options{
		Registry: config.NewRegistry(plugin),
		Dir:      dir,
	})
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	t.Cleanup(func() {
		_ = clientW.Close()
		_ = serverW.Close()
		_ = clientR.Close()
		_ = serverR.Close()
		<-done
	})

	w := jsonrpc.NewWriter(clientW)
	r := jsonrpc.NewReader(clientR)
	id := 1
	call := func(method string, params any) json.RawMessage {
		t.Helper()
		rawID := json.RawMessage(strconv.Itoa(id))
		id++
		msg := &jsonrpc.Message{JSONRPC: "2.0", ID: &rawID, Method: method}
		if params != nil {
			body, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			msg.Params = body
		}
		if err := w.Write(msg); err != nil {
			t.Fatal(err)
		}
		for {
			got, err := r.Read()
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != nil && string(*got.ID) == string(rawID) {
				if got.Error != nil {
					t.Fatalf("%s: %+v", method, got.Error)
				}
				return got.Result
			}
		}
	}
	notify := func(method string, params any) {
		t.Helper()
		msg, err := jsonrpc.NewNotification(method, params)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Write(msg); err != nil {
			t.Fatal(err)
		}
	}

	root := lsp.PathToURI(dir)
	call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	notify("initialized", struct{}{})
	uri := lsp.PathToURI(path)
	notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: src},
	})
	for {
		got, err := r.Read()
		if err != nil {
			t.Fatal(err)
		}
		if got.Method != "textDocument/publishDiagnostics" {
			continue
		}
		var pub lsp.PublishDiagnosticsParams
		if err := json.Unmarshal(got.Params, &pub); err != nil {
			t.Fatal(err)
		}
		call("shutdown", nil)
		notify("exit", nil)
		return pub.Diagnostics
	}
}

func lspEqualityPlugin() goxlint.Plugin {
	return goxlint.Plugin{Name: "test", Rules: []*goxlint.Rule{
		{
			Meta: goxlint.Meta{Name: "file", Category: goxlint.Correctness},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
				return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
					if id.Name == "bad" {
						ctx.Report(goxlint.Diagnostic{Node: id, Message: "rename bad"})
					}
				}))
			},
		},
		{
			Meta: goxlint.Meta{Name: "typed", Category: goxlint.Correctness, NeedsTypes: true},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
				return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
					if id.Name == "typed" && ctx.TypesInfo != nil && ctx.TypesInfo.TypeOf(id).String() == "string" {
						ctx.Report(goxlint.Diagnostic{Node: id, Message: "typed buffer"})
					}
				}))
			},
		},
		{
			Meta: goxlint.Meta{Name: "pkg", Category: goxlint.Correctness, NeedsTypes: true},
			AnalyzePackage: func(pkg *goxlint.PackageContext) {
				found := false
				for _, file := range pkg.Files {
					ast.Inspect(file.File, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "SiblingMarker" {
							found = true
						}
						return true
					})
				}
				if !found {
					return
				}
				for _, file := range pkg.Files {
					if filepath.Base(file.Filename) == "buffer.go" {
						file.Report(goxlint.Diagnostic{Node: file.File.Name, Message: "saw sibling"})
					}
				}
			},
		},
	}}
}
