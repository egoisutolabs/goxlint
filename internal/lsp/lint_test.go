package lsp

import (
	"encoding/json"
	"go/ast"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
)

const lintBuffer = "package pkg\n\nvar label = \"日本語\"; var bad = 1\nvar typed = \"buffer\"\n"

func TestDidOpenPublishesRuleDiagnostics(t *testing.T) {
	dir := lintModule(t)
	c, _ := newLintClient(t, dir)
	initializeSession(t, c)

	path := filepath.Join(dir, "pkg", "buffer.go")
	uri := PathToURI(path)
	c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
		TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
	})
	got := recvPublish(t, c)
	if got.URI != uri {
		t.Fatalf("URI = %q, want %q", got.URI, uri)
	}
	if got.Version == nil || *got.Version != 1 {
		t.Fatalf("Version = %v, want 1", got.Version)
	}
	if got.Diagnostics == nil {
		t.Fatal("Diagnostics is nil, want a JSON array")
	}

	byCode := map[string]Diagnostic{}
	for i, d := range got.Diagnostics {
		if d.Source != "goxlint" {
			t.Errorf("%s Source = %q, want goxlint", d.Code, d.Source)
		}
		var index int
		if err := json.Unmarshal(d.Data, &index); err != nil {
			t.Errorf("%s Data = %s: %v", d.Code, d.Data, err)
		} else if index != i {
			t.Errorf("%s Data = %d, want %d", d.Code, index, i)
		}
		byCode[d.Code] = d
	}
	for _, id := range []string{"test/file", "test/typed", "test/pkg"} {
		if _, ok := byCode[id]; !ok {
			t.Fatalf("missing %s in %#v", id, got.Diagnostics)
		}
	}

	file := byCode["test/file"]
	if file.Range.Start != (Position{Line: 2, Character: 23}) {
		t.Errorf("test/file start = %+v, want line 2 character 23 after 日本語", file.Range.Start)
	}
	typed := byCode["test/typed"]
	if typed.Range.Start != (Position{Line: 3, Character: 4}) {
		t.Errorf("test/typed start = %+v, want line 3 character 4", typed.Range.Start)
	}
	pkg := byCode["test/pkg"]
	if pkg.Range.Start != (Position{Line: 0, Character: 8}) {
		t.Errorf("test/pkg start = %+v, want line 0 character 8", pkg.Range.Start)
	}
	if len(pkg.RelatedInformation) != 1 {
		t.Fatalf("test/pkg related = %#v, want one location", pkg.RelatedInformation)
	}
	related := pkg.RelatedInformation[0]
	wantURI := PathToURI(filepath.Join(dir, "pkg", "sibling.go"))
	if related.Location.URI != wantURI {
		t.Errorf("related URI = %q, want %q", related.Location.URI, wantURI)
	}
	if related.Location.Range.Start != (Position{Line: 2, Character: 6}) {
		t.Errorf("related start = %+v, want line 2 character 6", related.Location.Range.Start)
	}
	if related.Message != "sibling marker" {
		t.Errorf("related message = %q", related.Message)
	}
}

func TestDidChangeSavePublishesNewVersion(t *testing.T) {
	dir := lintModule(t)
	c, _ := newLintClient(t, dir)
	initializeSession(t, c)

	path := filepath.Join(dir, "pkg", "buffer.go")
	uri := PathToURI(path)
	c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
		TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
	})
	opened := recvPublish(t, c)
	if len(opened.Diagnostics) < 3 {
		t.Fatalf("open published %d diagnostics, want at least 3", len(opened.Diagnostics))
	}

	changed := "package pkg\n\nvar label = \"日本語\"; var good = 1\nvar typed = \"buffer\"\n"
	c.notify("textDocument/didChange", DidChangeTextDocumentParams{
		TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{Text: changed}},
	})
	c.notify("textDocument/didSave", DidSaveTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Text:         &changed,
	})
	saved := recvPublish(t, c)
	if saved.Version == nil || *saved.Version != 2 {
		t.Fatalf("Version = %v, want 2", saved.Version)
	}
	if len(saved.Diagnostics) >= len(opened.Diagnostics) {
		t.Fatalf("save published %d diagnostics, want fewer than %d", len(saved.Diagnostics), len(opened.Diagnostics))
	}
	for _, d := range saved.Diagnostics {
		if d.Code == "test/file" {
			t.Fatalf("test/file still reported after the buffer dropped bad: %#v", saved.Diagnostics)
		}
	}
}

func TestDidChangeEmptyTextThenSaveWithoutText(t *testing.T) {
	dir := lintModule(t)
	c, _ := newLintClient(t, dir)
	initializeSession(t, c)

	path := filepath.Join(dir, "pkg", "buffer.go")
	uri := PathToURI(path)
	c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
		TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
	})
	opened := recvPublish(t, c)
	if len(opened.Diagnostics) == 0 {
		t.Fatal("open published no diagnostics")
	}

	c.notify("textDocument/didChange", DidChangeTextDocumentParams{
		TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{Text: ""}},
	})
	c.notify("textDocument/didSave", DidSaveTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
	})
	saved := recvPublish(t, c)
	if saved.Version == nil || *saved.Version != 2 {
		t.Fatalf("Version = %v, want 2", saved.Version)
	}
	for _, d := range saved.Diagnostics {
		if d.Code == "test/file" || d.Code == "test/typed" || d.Code == "test/pkg" {
			t.Fatalf("save after clearing the buffer still reported %#v", saved.Diagnostics)
		}
	}
}

func TestDidClosePublishesEmptyDiagnostics(t *testing.T) {
	dir := lintModule(t)
	c, _ := newLintClient(t, dir)
	initializeSession(t, c)

	path := filepath.Join(dir, "pkg", "buffer.go")
	uri := PathToURI(path)
	c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
		TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
	})
	_ = recvPublish(t, c)
	c.notify("textDocument/didClose", DidCloseTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
	})
	raw := c.recvNotification("textDocument/publishDiagnostics")
	if !json.Valid(raw) {
		t.Fatalf("invalid JSON: %s", raw)
	}
	var got PublishDiagnosticsParams
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Diagnostics == nil {
		t.Fatal("close published null diagnostics, want []")
	}
	if len(got.Diagnostics) != 0 {
		t.Fatalf("close published %#v, want empty", got.Diagnostics)
	}
	if string(raw) == "" || !containsJSONEmptyDiagnostics(raw) {
		t.Fatalf("close payload %s does not marshal diagnostics as []", raw)
	}
}

func TestLintErrorsKeepServerRunning(t *testing.T) {
	t.Run("missing directory", func(t *testing.T) {
		dir := lintModule(t)
		missing := filepath.Join(t.TempDir(), "missing")
		c, _ := newTestClientOpts(t, Options{
			Registry:   config.NewRegistry(lintPlugin()),
			ConfigPath: filepath.Join(dir, ".goxlintrc.json"),
			Dir:        missing,
		})
		initializeSession(t, c)
		uri := PathToURI(filepath.Join(missing, "pkg", "buffer.go"))
		c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
			TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
		})
		assertLogAndEmptyDiagnostics(t, c, uri)
		if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
			t.Fatalf("shutdown after load error: %+v", rpcErr)
		}
	})
	t.Run("invalid config", func(t *testing.T) {
		dir := t.TempDir()
		writeLintFile(t, filepath.Join(dir, "go.mod"), "module test.local/badcfg\n\ngo 1.26.0\n")
		writeLintFile(t, filepath.Join(dir, ".goxlintrc.json"), "{not json")
		writeLintFile(t, filepath.Join(dir, "pkg", "buffer.go"), "package pkg\n")
		c, _ := newTestClientOpts(t, Options{
			Registry: config.NewRegistry(lintPlugin()),
			Dir:      dir,
		})
		initializeSession(t, c)
		uri := PathToURI(filepath.Join(dir, "pkg", "buffer.go"))
		c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
			TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lintBuffer},
		})
		assertLogAndEmptyDiagnostics(t, c, uri)
		if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
			t.Fatalf("shutdown after config error: %+v", rpcErr)
		}
	})
}

func TestDidOpenDecodeError(t *testing.T) {
	dir := lintModule(t)
	c, _ := newLintClient(t, dir)
	initializeSession(t, c)
	c.notify("textDocument/didOpen", "not-an-object")
	params := c.recvNotification("window/logMessage")
	var got LogMessageParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != MessageError || got.Message == "" {
		t.Fatalf("LogMessageParams = %+v", got)
	}
	if _, rpcErr := c.call("shutdown", nil); rpcErr != nil {
		t.Fatalf("shutdown after decode error: %+v", rpcErr)
	}
}

func newLintClient(t *testing.T, dir string) (*testClient, *Server) {
	t.Helper()
	return newTestClientOpts(t, Options{
		Registry: config.NewRegistry(lintPlugin()),
		Dir:      dir,
	})
}

func recvPublish(t *testing.T, c *testClient) PublishDiagnosticsParams {
	t.Helper()
	raw := c.recvNotification("textDocument/publishDiagnostics")
	var got PublishDiagnosticsParams
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func assertLogAndEmptyDiagnostics(t *testing.T, c *testClient, uri string) {
	t.Helper()
	logRaw := c.recvNotification("window/logMessage")
	var logMsg LogMessageParams
	if err := json.Unmarshal(logRaw, &logMsg); err != nil {
		t.Fatal(err)
	}
	if logMsg.Message == "" {
		t.Fatal("empty window/logMessage")
	}
	got := recvPublish(t, c)
	if got.URI != uri {
		t.Fatalf("URI = %q, want %q", got.URI, uri)
	}
	if got.Diagnostics == nil || len(got.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v, want empty list", got.Diagnostics)
	}
}

func containsJSONEmptyDiagnostics(raw json.RawMessage) bool {
	var payload struct {
		Diagnostics json.RawMessage `json:"diagnostics"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	return string(payload.Diagnostics) == "[]"
}

func lintModule(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "module"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeLintFile(t *testing.T, name, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lintPlugin() goxlint.Plugin {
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
				var marker *ast.Ident
				var buffer *goxlint.Context
				for _, file := range pkg.Files {
					ast.Inspect(file.File, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "SiblingMarker" {
							marker = id
						}
						return true
					})
					if filepath.Base(file.Filename) == "buffer.go" {
						buffer = file
					}
				}
				if marker == nil || buffer == nil {
					return
				}
				buffer.Report(goxlint.Diagnostic{
					Node:    buffer.File.Name,
					Message: "saw sibling",
					Related: []goxlint.Related{{Node: marker, Message: "sibling marker"}},
				})
			},
		},
	}}
}
