package lsp

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPathToURIEncodesSpaceAndHash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a b#c.go")
	uri := PathToURI(path)
	if !strings.HasPrefix(uri, "file://") {
		t.Fatalf("PathToURI(%q) = %q, want a file URI", path, uri)
	}
	if !strings.Contains(uri, "%20") || !strings.Contains(uri, "%23") {
		t.Errorf("PathToURI(%q) = %q, want encoded space and #", path, uri)
	}
	if strings.Contains(uri, " ") || strings.Contains(uri, "#") {
		t.Errorf("PathToURI(%q) = %q, still contains a space or #", path, uri)
	}
}

func TestURIRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dir with space", "a#b.go")
	uri := PathToURI(path)
	got, err := URIToPath(uri)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.ToSlash(got) != filepath.ToSlash(path) {
		t.Errorf("round trip of %q via %q = %q", path, uri, got)
	}
}

func TestPathToURIResolvesRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	uri := PathToURI("main.go")
	got, err := URIToPath(uri)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.ToSlash(got) != filepath.ToSlash(want) {
		t.Errorf("PathToURI(%q) via %q = %q, want %q", "main.go", uri, got, want)
	}
	if strings.HasSuffix(uri, "://main.go") || strings.HasSuffix(uri, ":///main.go") {
		t.Errorf("PathToURI(%q) = %q, want a URI under the working directory", "main.go", uri)
	}
}

func TestURIToPathRejectsNonFileScheme(t *testing.T) {
	if _, err := URIToPath("https://example.com/a.go"); err == nil {
		t.Fatal("URIToPath accepted a non-file scheme")
	}
	if _, err := URIToPath("untitled:Untitled-1"); err == nil {
		t.Fatal("URIToPath accepted an untitled URI")
	}
}

func TestURIToPathWindowsDrive(t *testing.T) {
	got, err := URIToPath("file:///C:/src/a%20b.go")
	if err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash(got)
	if runtime.GOOS == "windows" {
		if slash != "C:/src/a b.go" {
			t.Errorf("URIToPath = %q, want C:/src/a b.go", slash)
		}
		return
	}
	if slash != "/C:/src/a b.go" {
		t.Errorf("URIToPath = %q, want /C:/src/a b.go", slash)
	}
}

func TestPathToURIWindowsDrive(t *testing.T) {
	if runtime.GOOS != "windows" {
		uri := PathToURI("/tmp/a.go")
		if uri != "file:///tmp/a.go" {
			t.Errorf("PathToURI = %q, want file:///tmp/a.go", uri)
		}
		for _, path := range []string{`C:\src\a b.go`, "C:/src/a b.go"} {
			uri := PathToURI(path)
			if uri != "file:///C:/src/a%20b.go" {
				t.Errorf("PathToURI(%q) = %q, want file:///C:/src/a%%20b.go", path, uri)
			}
		}
		uri = PathToURI(`\\server\share\a.go`)
		if uri != "file://server/share/a.go" {
			t.Errorf("PathToURI UNC = %q, want file://server/share/a.go", uri)
		}
		return
	}
	uri := PathToURI(`C:\src\a b.go`)
	if uri != "file:///C:/src/a%20b.go" {
		t.Errorf("PathToURI = %q, want file:///C:/src/a%%20b.go", uri)
	}
}
