package lsp

import (
	"encoding/json"
	"go/ast"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/egoisutolabs/goxlint"
	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/lsp/jsonrpc"
)

const (
	codeActionSafeBuffer = "package pkg\n\nvar label = \"日本語\"; var bad = 1\n"
	codeActionFixBuffer  = "package pkg\n\nvar bad = 1\nvar maybe = 1\nvar risky = 1\n"
	codeActionIndent     = "package pkg\n\nvar (\n\tbad = 1\n)\n"
)

func TestInitializeAdvertisesCodeActionProvider(t *testing.T) {
	c, _ := newTestClient(t)
	result := initializeSession(t, c)
	if !strings.Contains(string(result), `"codeActionProvider":true`) {
		t.Fatalf("InitializeResult %s does not advertise codeActionProvider", result)
	}
}

func TestCodeActionSafeFixUTF16(t *testing.T) {
	_, uri, c := openCodeActionDoc(t, codeActionSafeBuffer)
	diags := recvPublish(t, c)
	diag := diagnosticByCode(t, diags.Diagnostics, "test/safe")
	if diag.Range.Start != (Position{Line: 2, Character: 23}) {
		t.Fatalf("diagnostic start = %+v, want line 2 character 23 after 日本語", diag.Range.Start)
	}

	actions := callCodeActions(t, c, uri, diags.Diagnostics, nil)
	fix := actionByTitle(t, actions, "Rename bad to good")
	if fix.Kind != CodeActionQuickFix {
		t.Errorf("Kind = %q, want %q", fix.Kind, CodeActionQuickFix)
	}
	if !fix.IsPreferred {
		t.Error("safe fix IsPreferred = false, want true")
	}
	if fix.Edit == nil {
		t.Fatal("safe fix has no edit")
	}
	edits := fix.Edit.Changes[uri]
	if len(edits) != 1 {
		t.Fatalf("edits = %#v, want one replacement", edits)
	}
	want := TextEdit{
		Range: Range{
			Start: Position{Line: 2, Character: 23},
			End:   Position{Line: 2, Character: 26},
		},
		NewText: "good",
	}
	if edits[0] != want {
		t.Errorf("edit = %+v, want %+v", edits[0], want)
	}
}

func TestCodeActionSuggestionAndDangerous(t *testing.T) {
	_, uri, c := openCodeActionDoc(t, codeActionFixBuffer)
	diags := recvPublish(t, c)

	suggestDiag := diagnosticByCode(t, diags.Diagnostics, "test/suggest")
	suggestActions := callCodeActions(t, c, uri, []Diagnostic{suggestDiag}, nil)
	suggest := actionByTitle(t, suggestActions, "Rename maybe to perhaps")
	if suggest.Kind != CodeActionQuickFix {
		t.Errorf("suggestion Kind = %q, want %q", suggest.Kind, CodeActionQuickFix)
	}
	if suggest.IsPreferred {
		t.Error("suggestion fix IsPreferred = true, want false")
	}

	dangerDiag := diagnosticByCode(t, diags.Diagnostics, "test/danger")
	dangerActions := callCodeActions(t, c, uri, []Diagnostic{dangerDiag}, nil)
	for _, action := range dangerActions {
		if action.Title == "Rename risky to safe" {
			t.Fatalf("dangerous fix was offered: %#v", dangerActions)
		}
		if action.Edit != nil {
			for _, edits := range action.Edit.Changes {
				for _, edit := range edits {
					if edit.NewText == "safe" {
						t.Fatalf("dangerous edit was offered: %#v", dangerActions)
					}
				}
			}
		}
	}
	_ = actionByTitle(t, dangerActions, "Ignore test/danger on this line")
}

func TestCodeActionIgnoreSuppressesDiagnostic(t *testing.T) {
	_, uri, c := openCodeActionDoc(t, codeActionIndent)
	diags := recvPublish(t, c)
	diag := diagnosticByCode(t, diags.Diagnostics, "test/safe")
	actions := callCodeActions(t, c, uri, []Diagnostic{diag}, nil)
	ignore := actionByTitle(t, actions, "Ignore test/safe on this line")
	if ignore.Kind != CodeActionQuickFix {
		t.Errorf("Kind = %q, want %q", ignore.Kind, CodeActionQuickFix)
	}
	if ignore.IsPreferred {
		t.Error("ignore action IsPreferred = true, want false")
	}
	if ignore.Edit == nil {
		t.Fatal("ignore action has no edit")
	}
	edits := ignore.Edit.Changes[uri]
	if len(edits) != 1 {
		t.Fatalf("edits = %#v, want one insertion", edits)
	}
	if edits[0].NewText != "\t//goxlint:ignore test/safe ignored from the editor\n" {
		t.Fatalf("ignore text = %q", edits[0].NewText)
	}
	if edits[0].Range.Start != (Position{Line: 3, Character: 0}) || edits[0].Range.End != (Position{Line: 3, Character: 0}) {
		t.Fatalf("ignore range = %+v, want insertion at the start of the indented line", edits[0].Range)
	}

	changed := applyTextEdits(codeActionIndent, edits)
	if !strings.Contains(changed, "\t//goxlint:ignore test/safe ignored from the editor\n\tbad = 1\n") {
		t.Fatalf("applied buffer =\n%s", changed)
	}
	c.notify("textDocument/didChange", DidChangeTextDocumentParams{
		TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{Text: changed}},
	})
	c.notify("textDocument/didSave", DidSaveTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Text:         &changed,
	})
	saved := recvPublish(t, c)
	for _, d := range saved.Diagnostics {
		if d.Code == "test/safe" {
			t.Fatalf("test/safe still reported after ignore: %#v", saved.Diagnostics)
		}
	}
}

func TestCodeActionFiltersAndMissingDocuments(t *testing.T) {
	_, uri, c := openCodeActionDoc(t, codeActionSafeBuffer)
	diags := recvPublish(t, c)

	onlyOther := callCodeActions(t, c, uri, diags.Diagnostics, []string{"source.organizeImports"})
	if onlyOther == nil || len(onlyOther) != 0 {
		t.Fatalf("Only source.organizeImports = %#v, want empty list", onlyOther)
	}

	onlyQuick := callCodeActions(t, c, uri, diags.Diagnostics, []string{CodeActionQuickFix})
	if len(onlyQuick) == 0 {
		t.Fatal("Only quickfix returned no actions")
	}

	unknown := callCodeActions(t, c, "file:///no/such/buffer.go", diags.Diagnostics, nil)
	if unknown == nil || len(unknown) != 0 {
		t.Fatalf("unknown URI = %#v, want empty list", unknown)
	}

	badIndex := diags.Diagnostics[0]
	badIndex.Data = json.RawMessage("99")
	if got := callCodeActions(t, c, uri, []Diagnostic{badIndex}, nil); len(got) != 0 {
		t.Fatalf("out-of-range Data = %#v, want empty list", got)
	}

	badData := diags.Diagnostics[0]
	badData.Data = json.RawMessage(`"nope"`)
	if got := callCodeActions(t, c, uri, []Diagnostic{badData}, nil); len(got) != 0 {
		t.Fatalf("invalid Data = %#v, want empty list", got)
	}

	mismatch := diags.Diagnostics[0]
	mismatch.Code = "test/other"
	if got := callCodeActions(t, c, uri, []Diagnostic{mismatch}, nil); len(got) != 0 {
		t.Fatalf("mismatched Code = %#v, want empty list", got)
	}
}

func TestCodeActionSkipsStaleBuffer(t *testing.T) {
	_, uri, c := openCodeActionDoc(t, codeActionSafeBuffer)
	diags := recvPublish(t, c)
	changed := "package pkg\n\nvar label = \"日本語\"; var bad = 2\n"
	c.notify("textDocument/didChange", DidChangeTextDocumentParams{
		TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{Text: changed}},
	})
	if got := callCodeActions(t, c, uri, diags.Diagnostics, nil); len(got) != 0 {
		t.Fatalf("stale buffer actions = %#v, want empty list", got)
	}
}

func TestCodeActionIgnoreMergesExistingDirective(t *testing.T) {
	src := "package pkg\n\n//goxlint:ignore test/suggest Keep the old name.\nvar bad, maybe = 1, 1\n"
	_, uri, c := openCodeActionDoc(t, src)
	diags := recvPublish(t, c)
	diag := diagnosticByCode(t, diags.Diagnostics, "test/safe")
	actions := callCodeActions(t, c, uri, []Diagnostic{diag}, nil)
	ignore := actionByTitle(t, actions, "Ignore test/safe on this line")
	if ignore.Edit == nil {
		t.Fatal("ignore action has no edit")
	}
	edits := ignore.Edit.Changes[uri]
	if len(edits) != 1 || edits[0].NewText != "test/suggest,test/safe" {
		t.Fatalf("merge edit = %#v, want test/suggest,test/safe", edits)
	}
	changed := applyTextEdits(src, edits)
	if !strings.Contains(changed, "//goxlint:ignore test/suggest,test/safe Keep the old name.\nvar bad, maybe = 1, 1\n") {
		t.Fatalf("applied buffer =\n%s", changed)
	}
	c.notify("textDocument/didChange", DidChangeTextDocumentParams{
		TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{Text: changed}},
	})
	c.notify("textDocument/didSave", DidSaveTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Text:         &changed,
	})
	saved := recvPublish(t, c)
	for _, d := range saved.Diagnostics {
		if d.Code == "test/safe" || d.Code == "test/suggest" {
			t.Fatalf("merged ignore left %#v", saved.Diagnostics)
		}
	}
}

func TestCodeActionSkipsUnusedSuppressionIgnore(t *testing.T) {
	src := "package pkg\n\n//goxlint:ignore test/safe unused target\nvar good = 1\n"
	_, uri, c := openCodeActionDoc(t, src)
	diags := recvPublish(t, c)
	diag := diagnosticByCode(t, diags.Diagnostics, "goxlint/unused-suppression")
	actions := callCodeActions(t, c, uri, []Diagnostic{diag}, nil)
	for _, action := range actions {
		if strings.HasPrefix(action.Title, "Ignore ") {
			t.Fatalf("unused-suppression ignore action = %#v", actions)
		}
	}
}

func TestCodeActionInvalidParams(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	_, rpcErr := c.call("textDocument/codeAction", "not-an-object")
	if rpcErr == nil || rpcErr.Code != jsonrpc.InvalidParams {
		t.Fatalf("error = %+v, want code %d", rpcErr, jsonrpc.InvalidParams)
	}
}

func TestCodeActionEmptyResultMarshalsArray(t *testing.T) {
	c, _ := newTestClient(t)
	initializeSession(t, c)
	raw, rpcErr := c.call("textDocument/codeAction", CodeActionParams{
		TextDocument: TextDocumentIdentifier{URI: "file:///missing.go"},
	})
	if rpcErr != nil {
		t.Fatalf("codeAction: %+v", rpcErr)
	}
	if string(raw) != "[]" {
		t.Fatalf("result = %s, want []", raw)
	}
}

func openCodeActionDoc(t *testing.T, src string) (string, string, *testClient) {
	t.Helper()
	dir := t.TempDir()
	writeLintFile(t, filepath.Join(dir, "go.mod"), "module test.local/codeaction\n\ngo 1.26.0\n")
	writeLintFile(t, filepath.Join(dir, ".goxlintrc.json"), `{
  "rules": {
    "test/safe": "error",
    "test/suggest": "error",
    "test/danger": "error"
  }
}
`)
	path := filepath.Join(dir, "pkg", "buffer.go")
	writeLintFile(t, path, src)
	c, _ := newTestClientOpts(t, Options{
		Registry: config.NewRegistry(codeActionPlugin()),
		Dir:      dir,
	})
	initializeSession(t, c)
	uri := PathToURI(path)
	c.notify("textDocument/didOpen", DidOpenTextDocumentParams{
		TextDocument: TextDocumentItem{URI: uri, LanguageID: "go", Version: 1, Text: src},
	})
	return dir, uri, c
}

func callCodeActions(t *testing.T, c *testClient, uri string, diags []Diagnostic, only []string) []CodeAction {
	t.Helper()
	raw, rpcErr := c.call("textDocument/codeAction", CodeActionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Context:      CodeActionContext{Diagnostics: diags, Only: only},
	})
	if rpcErr != nil {
		t.Fatalf("codeAction: %+v", rpcErr)
	}
	if string(raw) == "null" {
		t.Fatal("codeAction returned null, want []")
	}
	var actions []CodeAction
	if err := json.Unmarshal(raw, &actions); err != nil {
		t.Fatal(err)
	}
	if actions == nil {
		t.Fatal("codeAction unmarshaled to nil, want empty slice")
	}
	return actions
}

func diagnosticByCode(t *testing.T, diags []Diagnostic, code string) Diagnostic {
	t.Helper()
	for _, d := range diags {
		if d.Code == code {
			return d
		}
	}
	t.Fatalf("missing %s in %#v", code, diags)
	return Diagnostic{}
}

func actionByTitle(t *testing.T, actions []CodeAction, title string) CodeAction {
	t.Helper()
	for _, action := range actions {
		if action.Title == title {
			return action
		}
	}
	t.Fatalf("missing %q in %#v", title, actions)
	return CodeAction{}
}

func applyTextEdits(src string, edits []TextEdit) string {
	mapper := NewMapper([]byte(src))
	type span struct {
		start, end int
		text       string
	}
	spans := make([]span, 0, len(edits))
	for _, edit := range edits {
		spans = append(spans, span{
			start: mapper.Offset(edit.Range.Start),
			end:   mapper.Offset(edit.Range.End),
			text:  edit.NewText,
		})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	out := src
	for _, s := range spans {
		out = out[:s.start] + s.text + out[s.end:]
	}
	return out
}

func codeActionPlugin() goxlint.Plugin {
	return goxlint.Plugin{Name: "test", Rules: []*goxlint.Rule{
		{
			Meta: goxlint.Meta{Name: "safe", Category: goxlint.Correctness, Fixable: goxlint.FixSafe},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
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
			},
		},
		{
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
		},
		{
			Meta: goxlint.Meta{Name: "danger", Category: goxlint.Correctness, Fixable: goxlint.FixDangerous},
			Create: func(ctx *goxlint.Context) goxlint.Visitor {
				return goxlint.Visit(goxlint.On(func(id *ast.Ident) {
					if id.Name == "risky" {
						ctx.Report(goxlint.Diagnostic{
							Node:    id,
							Message: "rename risky",
							Fix: &goxlint.Fix{
								Kind:    goxlint.FixDangerous,
								Message: "Rename risky to safe",
								Edits:   []goxlint.Edit{goxlint.ReplaceNode(id, "safe")},
							},
						})
					}
				}))
			},
		},
	}}
}
