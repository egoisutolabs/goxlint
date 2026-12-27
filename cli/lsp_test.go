package cli

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/lsp"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

const lspCLIBuffer = "package pkg\n\nvar label = \"日本語\"; var bad = 1\nvar maybe = 1\nvar typed = \"buffer\"\n"

func TestLSPDiagnosticsMatchCLIStdin(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "internal", "lsp", "testdata", "module"))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	src := "package pkg\n\nvar label = \"日本語\"; var bad = 1\nvar typed = \"buffer\"\n"
	plugin := lspEqualityPlugin()
	path := filepath.Join(dir, "pkg", "buffer.go")

	published := lintWithCLILSP(t, dir, path, src, plugin)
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

func TestLSPHelpMarksExperimental(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("goxlint -h exit %d: %s", code, &stderr)
	}
	if stdout.Len() != 0 {
		t.Fatalf("help wrote to stdout: %s", &stdout)
	}
	help := stderr.String()
	if !strings.Contains(help, "goxlint lsp") || !strings.Contains(help, "experimental") {
		t.Fatalf("main help does not mark lsp as experimental:\n%s", help)
	}

	for _, args := range [][]string{{"lsp", "-h"}, {"lsp", "--help"}} {
		stdout.Reset()
		stderr.Reset()
		if code := Run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, &stderr)
		}
		if stdout.Len() != 0 {
			t.Fatalf("%v wrote to stdout: %s", args, &stdout)
		}
		got := stderr.String()
		if !strings.Contains(got, "experimental") || !strings.Contains(got, "-C") || !strings.Contains(got, "-c") || !strings.Contains(got, "-tags") {
			t.Fatalf("%v help =\n%s", args, got)
		}
	}
}

func TestLSPFlagErrorWritesStderr(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"lsp", "-nope"}, &stdout, &stderr); code != 1 {
		t.Fatalf("want exit 1, got %d: %s", code, &stderr)
	}
	if stdout.Len() != 0 {
		t.Fatalf("flag error wrote to stdout: %s", &stdout)
	}
	if stderr.Len() == 0 {
		t.Fatal("flag error wrote nothing to stderr")
	}

	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"lsp", "extra"}, &stdout, &stderr); code != 1 {
		t.Fatalf("unexpected argument exit %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected argument wrote to stdout: %s", &stdout)
	}
	if !strings.Contains(stderr.String(), "unexpected argument") {
		t.Fatalf("missing unexpected argument error: %s", &stderr)
	}
}

func TestLSPSessionDiagnosticsAndCodeActions(t *testing.T) {
	dir := writeLSPCLIModule(t, lspCLIBuffer)
	path := filepath.Join(dir, "pkg", "buffer.go")
	c := startCLILSP(t, []string{"lsp", "-C", dir}, lspCLIPlugin())

	root := lsp.PathToURI(dir)
	initResult := c.call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	if !strings.Contains(string(initResult), `"codeActionProvider":true`) {
		t.Fatalf("initialize did not advertise code actions: %s", initResult)
	}
	c.notify("initialized", struct{}{})

	uri := lsp.PathToURI(path)
	c.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: lspCLIBuffer},
	})
	opened := c.recvPublish()
	byCode := diagnosticsByCode(t, opened.Diagnostics)
	for _, id := range []string{"test/file", "test/typed", "test/pkg", "test/suggest"} {
		if _, ok := byCode[id]; !ok {
			t.Fatalf("missing %s in %#v", id, opened.Diagnostics)
		}
	}

	fileDiag := byCode["test/file"]
	fileActions := c.codeActions(uri, []lsp.Diagnostic{fileDiag})
	safe := actionByTitle(t, fileActions, "Rename bad to good")
	if safe.Kind != lsp.CodeActionQuickFix || !safe.IsPreferred {
		t.Fatalf("safe action = %#v", safe)
	}
	_ = actionByTitle(t, fileActions, "Ignore test/file on this line")

	suggestDiag := byCode["test/suggest"]
	suggestActions := c.codeActions(uri, []lsp.Diagnostic{suggestDiag})
	suggest := actionByTitle(t, suggestActions, "Rename maybe to perhaps")
	if suggest.Kind != lsp.CodeActionQuickFix || suggest.IsPreferred {
		t.Fatalf("suggestion action = %#v", suggest)
	}

	changed := "package pkg\n\nvar label = \"日本語\"; var good = 1\nvar maybe = 1\nvar typed = \"buffer\"\n"
	c.notify("textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument:   lsp.VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{{Text: changed}},
	})
	c.notify("textDocument/didSave", lsp.DidSaveTextDocumentParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: uri},
		Text:         &changed,
	})
	saved := c.recvPublish()
	if saved.Version == nil || *saved.Version != 2 {
		t.Fatalf("save version = %v, want 2", saved.Version)
	}
	for _, d := range saved.Diagnostics {
		if d.Code == "test/file" {
			t.Fatalf("test/file still reported after didChange/didSave: %#v", saved.Diagnostics)
		}
	}

	c.call("shutdown", nil)
	c.notify("exit", nil)
	if code := c.wait(); code != 0 {
		t.Fatalf("shutdown+exit code = %d, stderr %s", code, c.stderr.String())
	}
}

func TestLSPExitWithoutShutdown(t *testing.T) {
	dir := writeLSPCLIModule(t, "package pkg\n")
	c := startCLILSP(t, []string{"lsp", "-C", dir}, lspCLIPlugin())
	root := lsp.PathToURI(dir)
	c.call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	c.notify("initialized", struct{}{})
	c.notify("exit", nil)
	if code := c.wait(); code != 1 {
		t.Fatalf("exit without shutdown code = %d, want 1; stderr %s", code, c.stderr.String())
	}
	if !strings.Contains(c.stderr.String(), "exit without shutdown") {
		t.Fatalf("stderr = %q, want exit without shutdown", c.stderr.String())
	}
}

func TestLSPConfigAndTagsFlags(t *testing.T) {
	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module test.local/lspcli\n\ngo 1.26.0\n")
	writeCLIFile(t, filepath.Join(dir, ".goxlintrc.json"), `{"rules":{"test/file":"error","test/pkg":"error"}}`)
	writeCLIFile(t, filepath.Join(dir, "pkg", "buffer.go"), "package pkg\n\nvar bad = 1\n")
	writeCLIFile(t, filepath.Join(dir, "pkg", "sibling.go"), "//go:build lspcli\n\npackage pkg\n\nconst SiblingMarker = true\n")
	off := filepath.Join(dir, "off.json")
	writeCLIFile(t, off, `{"rules":{"test/file":"off","test/pkg":"off"}}`)

	src := "package pkg\n\nvar bad = 1\n"
	path := filepath.Join(dir, "pkg", "buffer.go")
	uri := lsp.PathToURI(path)

	c := startCLILSP(t, []string{"lsp", "-C", dir, "-c", off, "-tags", "lspcli"}, lspCLIPlugin())
	root := lsp.PathToURI(dir)
	c.call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	c.notify("initialized", struct{}{})
	c.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: src},
	})
	opened := c.recvPublish()
	if len(opened.Diagnostics) != 0 {
		t.Fatalf("-c off.json published %#v, want none", opened.Diagnostics)
	}
	c.call("shutdown", nil)
	c.notify("exit", nil)
	if code := c.wait(); code != 0 {
		t.Fatalf("config-off session exit %d: %s", code, c.stderr.String())
	}

	c = startCLILSP(t, []string{"lsp", "-C", dir, "-tags", "lspcli"}, lspCLIPlugin())
	c.call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	c.notify("initialized", struct{}{})
	c.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: src},
	})
	opened = c.recvPublish()
	byCode := diagnosticsByCode(t, opened.Diagnostics)
	if _, ok := byCode["test/file"]; !ok {
		t.Fatalf("missing test/file with tags: %#v", opened.Diagnostics)
	}
	if _, ok := byCode["test/pkg"]; !ok {
		t.Fatalf("missing test/pkg with -tags lspcli: %#v", opened.Diagnostics)
	}
	c.call("shutdown", nil)
	c.notify("exit", nil)
	if code := c.wait(); code != 0 {
		t.Fatalf("tags session exit %d: %s", code, c.stderr.String())
	}
}

func mapperLineColumn(m *lsp.Mapper, pos lsp.Position) (int, int) {
	off := m.Offset(pos)
	lineStart := m.Offset(lsp.Position{Line: pos.Line, Character: 0})
	return int(pos.Line) + 1, off - lineStart + 1
}

func lintWithCLILSP(t *testing.T, dir, path, src string, plugin goxlint.Plugin) []lsp.Diagnostic {
	t.Helper()
	c := startCLILSP(t, []string{"lsp", "-C", dir}, plugin)
	root := lsp.PathToURI(dir)
	c.call("initialize", lsp.InitializeParams{RootURI: &root, Capabilities: json.RawMessage(`{}`)})
	c.notify("initialized", struct{}{})
	uri := lsp.PathToURI(path)
	c.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: src},
	})
	published := c.recvPublish()
	c.call("shutdown", nil)
	c.notify("exit", nil)
	if code := c.wait(); code != 0 {
		t.Fatalf("lsp exit %d: %s", code, c.stderr.String())
	}
	return published.Diagnostics
}

type cliLSPClient struct {
	t       *testing.T
	w       *jsonrpc.Writer
	r       *jsonrpc.Reader
	stdinW  *os.File
	stdoutR *io.PipeReader
	stderr  bytes.Buffer
	done    chan int
	nextID  int
	exited  bool
}

func startCLILSP(t *testing.T, args []string, plugins ...goxlint.Plugin) *cliLSPClient {
	t.Helper()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW := io.Pipe()
	oldStdin := os.Stdin
	os.Stdin = stdinR
	c := &cliLSPClient{
		t:       t,
		w:       jsonrpc.NewWriter(stdinW),
		r:       jsonrpc.NewReader(stdoutR),
		stdinW:  stdinW,
		stdoutR: stdoutR,
		done:    make(chan int, 1),
	}
	go func() {
		code := Run(args, stdoutW, &c.stderr, plugins...)
		_ = stdoutW.Close()
		c.done <- code
	}()
	t.Cleanup(func() {
		_ = stdinW.Close()
		_ = stdinR.Close()
		_ = stdoutR.Close()
		if !c.exited {
			select {
			case <-c.done:
			case <-time.After(c.timeout()):
				t.Error("timed out waiting for cli.Run during cleanup")
			}
		}
		os.Stdin = oldStdin
	})
	return c
}

func (c *cliLSPClient) call(method string, params any) json.RawMessage {
	c.t.Helper()
	c.nextID++
	rawID := json.RawMessage(strconv.Itoa(c.nextID))
	msg := &jsonrpc.Message{JSONRPC: "2.0", ID: &rawID, Method: method}
	if params != nil {
		body, err := json.Marshal(params)
		if err != nil {
			c.t.Fatal(err)
		}
		msg.Params = body
	}
	if err := c.w.Write(msg); err != nil {
		c.t.Fatal(err)
	}
	deadline := time.Now().Add(c.timeout())
	for {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s", method)
		}
		got, err := c.r.Read()
		if err != nil {
			c.t.Fatal(err)
		}
		if got.ID != nil && string(*got.ID) == string(rawID) {
			if got.Error != nil {
				c.t.Fatalf("%s: %+v", method, got.Error)
			}
			return got.Result
		}
	}
}

func (c *cliLSPClient) notify(method string, params any) {
	c.t.Helper()
	msg, err := jsonrpc.NewNotification(method, params)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.w.Write(msg); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cliLSPClient) recvPublish() lsp.PublishDiagnosticsParams {
	c.t.Helper()
	deadline := time.Now().Add(c.timeout())
	for {
		if time.Now().After(deadline) {
			c.t.Fatal("timed out waiting for publishDiagnostics")
		}
		got, err := c.r.Read()
		if err != nil {
			c.t.Fatal(err)
		}
		if got.Method != "textDocument/publishDiagnostics" {
			continue
		}
		var pub lsp.PublishDiagnosticsParams
		if err := json.Unmarshal(got.Params, &pub); err != nil {
			c.t.Fatal(err)
		}
		return pub
	}
}

func (c *cliLSPClient) codeActions(uri string, diags []lsp.Diagnostic) []lsp.CodeAction {
	c.t.Helper()
	raw := c.call("textDocument/codeAction", lsp.CodeActionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: uri},
		Context:      lsp.CodeActionContext{Diagnostics: diags},
	})
	var actions []lsp.CodeAction
	if err := json.Unmarshal(raw, &actions); err != nil {
		c.t.Fatal(err)
	}
	return actions
}

func (c *cliLSPClient) wait() int {
	c.t.Helper()
	_ = c.stdinW.Close()
	select {
	case code := <-c.done:
		c.exited = true
		return code
	case <-time.After(c.timeout()):
		c.t.Fatal("timed out waiting for cli.Run")
		return -1
	}
}

func (c *cliLSPClient) timeout() time.Duration {
	if deadline, ok := c.t.Deadline(); ok {
		if d := time.Until(deadline); d > 0 {
			return d
		}
		return time.Millisecond
	}
	return 15 * time.Second
}

func diagnosticsByCode(t *testing.T, diags []lsp.Diagnostic) map[string]lsp.Diagnostic {
	t.Helper()
	out := map[string]lsp.Diagnostic{}
	for _, d := range diags {
		out[d.Code] = d
	}
	return out
}

func actionByTitle(t *testing.T, actions []lsp.CodeAction, title string) lsp.CodeAction {
	t.Helper()
	for _, action := range actions {
		if action.Title == title {
			return action
		}
	}
	t.Fatalf("missing %q in %#v", title, actions)
	return lsp.CodeAction{}
}

func writeLSPCLIModule(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module test.local/lspcli\n\ngo 1.26.0\n")
	writeCLIFile(t, filepath.Join(dir, ".goxlintrc.json"), `{
  "rules": {
    "test/file": "error",
    "test/typed": "error",
    "test/pkg": "error",
    "test/suggest": "error"
  }
}
`)
	writeCLIFile(t, filepath.Join(dir, "pkg", "buffer.go"), src)
	writeCLIFile(t, filepath.Join(dir, "pkg", "sibling.go"), "package pkg\n\nconst SiblingMarker = true\n")
	return dir
}

func writeCLIFile(t *testing.T, name, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(source), 0o644); err != nil {
		t.Fatal(err)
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

func lspCLIPlugin() goxlint.Plugin {
	plugin := lspEqualityPlugin()
	plugin.Rules[0].Meta.Fixable = goxlint.FixSafe
	plugin.Rules[0].Create = func(ctx *goxlint.Context) goxlint.Visitor {
		return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
			if id.Name == "bad" {
				ctx.Report(goxlint.Diagnostic{
					Node:    id,
					Message: "rename bad",
					Fix: &goxlint.Fix{
						Kind:    goxlint.FixSafe,
						Message: "Rename bad to good",
						Edits:   []goxlint.Edit{goxlint.ReplaceNode(id, "good")},
					},
				})
			}
		}))
	}
	plugin.Rules = append(plugin.Rules, &goxlint.Rule{
		Meta: goxlint.Meta{Name: "suggest", Category: goxlint.Correctness, Fixable: goxlint.FixSuggestion},
		Create: func(ctx *goxlint.Context) goxlint.Visitor {
			return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
				if id.Name == "maybe" {
					ctx.Report(goxlint.Diagnostic{
						Node:    id,
						Message: "rename maybe",
						Fix: &goxlint.Fix{
							Kind:    goxlint.FixSuggestion,
							Message: "Rename maybe to perhaps",
							Edits:   []goxlint.Edit{goxlint.ReplaceNode(id, "perhaps")},
						},
					})
				}
			}))
		},
	})
	return plugin
}
