package lsp

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDiagnosticJSON(t *testing.T) {
	want := `{
		"range": {
			"start": {"line": 1, "character": 2},
			"end": {"line": 1, "character": 8}
		},
		"severity": 1,
		"code": "demo/rule",
		"source": "goxlint",
		"message": "undefined: x",
		"relatedInformation": [
			{
				"location": {
					"uri": "file:///tmp/a.go",
					"range": {
						"start": {"line": 0, "character": 0},
						"end": {"line": 0, "character": 4}
					}
				},
				"message": "declared here"
			}
		],
		"data": {"fix": true}
	}`
	diag := Diagnostic{
		Range: Range{
			Start: Position{Line: 1, Character: 2},
			End:   Position{Line: 1, Character: 8},
		},
		Severity: SeverityError,
		Code:     "demo/rule",
		Source:   "goxlint",
		Message:  "undefined: x",
		RelatedInformation: []DiagnosticRelatedInformation{{
			Location: Location{
				URI: "file:///tmp/a.go",
				Range: Range{
					Start: Position{Line: 0, Character: 0},
					End:   Position{Line: 0, Character: 4},
				},
			},
			Message: "declared here",
		}},
		Data: json.RawMessage(`{"fix": true}`),
	}
	assertRoundTripJSON(t, diag, want)

	minimal := Diagnostic{
		Range: Range{
			Start: Position{Line: 0, Character: 0},
			End:   Position{Line: 0, Character: 1},
		},
		Message: "problem",
	}
	assertRoundTripJSON(t, minimal, `{
		"range": {
			"start": {"line": 0, "character": 0},
			"end": {"line": 0, "character": 1}
		},
		"message": "problem"
	}`)
}

func TestCodeActionJSON(t *testing.T) {
	want := `{
		"title": "Replace x with y",
		"kind": "quickfix",
		"diagnostics": [
			{
				"range": {
					"start": {"line": 2, "character": 0},
					"end": {"line": 2, "character": 1}
				},
				"message": "undefined: x"
			}
		],
		"isPreferred": true,
		"edit": {
			"changes": {
				"file:///tmp/a.go": [
					{
						"range": {
							"start": {"line": 2, "character": 0},
							"end": {"line": 2, "character": 1}
						},
						"newText": "y"
					}
				]
			}
		}
	}`
	action := CodeAction{
		Title: "Replace x with y",
		Kind:  CodeActionQuickFix,
		Diagnostics: []Diagnostic{{
			Range: Range{
				Start: Position{Line: 2, Character: 0},
				End:   Position{Line: 2, Character: 1},
			},
			Message: "undefined: x",
		}},
		IsPreferred: true,
		Edit: &WorkspaceEdit{
			Changes: map[string][]TextEdit{
				"file:///tmp/a.go": {{
					Range: Range{
						Start: Position{Line: 2, Character: 0},
						End:   Position{Line: 2, Character: 1},
					},
					NewText: "y",
				}},
			},
		},
	}
	assertRoundTripJSON(t, action, want)

	assertRoundTripJSON(t, CodeAction{Title: "Ignore"}, `{"title": "Ignore"}`)
}

func TestInitializeAndDocumentJSON(t *testing.T) {
	root := "file:///tmp/proj"
	pid := 42
	assertRoundTripJSON(t, InitializeParams{
		ProcessID:    &pid,
		RootURI:      &root,
		Capabilities: json.RawMessage(`{}`),
	}, `{
		"processId": 42,
		"rootUri": "file:///tmp/proj",
		"capabilities": {}
	}`)

	assertRoundTripJSON(t, InitializeResult{
		Capabilities: ServerCapabilities{
			TextDocumentSync: &TextDocumentSyncOptions{
				OpenClose: true,
				Change:    SyncFull,
				Save:      &SaveOptions{IncludeText: true},
			},
			CodeActionProvider: true,
		},
		ServerInfo: &ServerInfo{Name: "goxlint", Version: "0.0.0"},
	}, `{
		"capabilities": {
			"textDocumentSync": {
				"openClose": true,
				"change": 1,
				"save": {"includeText": true}
			},
			"codeActionProvider": true
		},
		"serverInfo": {"name": "goxlint", "version": "0.0.0"}
	}`)

	text := "package p\n"
	assertRoundTripJSON(t, DidSaveTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: "file:///tmp/a.go"},
		Text:         &text,
	}, `{
		"textDocument": {"uri": "file:///tmp/a.go"},
		"text": "package p\n"
	}`)

	assertRoundTripJSON(t, DidChangeTextDocumentParams{
		TextDocument: VersionedTextDocumentIdentifier{URI: "file:///tmp/a.go", Version: 2},
		ContentChanges: []TextDocumentContentChangeEvent{{
			Text: "package p\n",
		}},
	}, `{
		"textDocument": {"uri": "file:///tmp/a.go", "version": 2},
		"contentChanges": [{"text": "package p\n"}]
	}`)

	assertRoundTripJSON(t, PublishDiagnosticsParams{
		URI:         "file:///tmp/a.go",
		Diagnostics: []Diagnostic{},
	}, `{
		"uri": "file:///tmp/a.go",
		"diagnostics": []
	}`)

	assertRoundTripJSON(t, LogMessageParams{Type: MessageInfo, Message: "ready"}, `{
		"type": 3,
		"message": "ready"
	}`)
}

func assertRoundTripJSON[T any](t *testing.T, value T, want string) {
	t.Helper()
	got, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, got, []byte(want))

	var decoded T
	if err := json.Unmarshal([]byte(want), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, value) {
		t.Errorf("Unmarshal = %#v, want %#v", decoded, value)
	}

	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, again, []byte(want))
}

func assertJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	var g, w json.RawMessage
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got JSON: %v", err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want JSON: %v", err)
	}
	var gv, wv any
	if err := json.Unmarshal(g, &gv); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w, &wv); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gv, wv) {
		t.Errorf("JSON mismatch\ngot  %s\nwant %s", got, want)
	}
}
