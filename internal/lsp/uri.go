package lsp

import (
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// URIToPath converts a file URI to a filesystem path. Other schemes are rejected.
func URIToPath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(u.Scheme, "file") {
		return "", fmt.Errorf("URI %q is not a file URI", uri)
	}
	escaped := u.EscapedPath()
	if u.Host != "" && u.Host != "localhost" {
		escaped = "//" + u.Host + escaped
	}
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		path = trimDriveSlash(path)
	}
	return filepath.FromSlash(path), nil
}

// PathToURI converts a filesystem path to a file URI. Relative paths are
// resolved against the working directory. Windows drive-letter and UNC paths
// stay absolute on every operating system.
func PathToURI(path string) string {
	if !isAbsURIPath(path) {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	slash := uriSlash(path)
	u := url.URL{Scheme: "file"}
	if strings.HasPrefix(slash, "//") {
		u.Host, u.Path, _ = strings.Cut(slash[2:], "/")
		u.Path = "/" + u.Path
	} else {
		if !strings.HasPrefix(slash, "/") {
			slash = "/" + slash
		}
		u.Path = slash
	}
	return u.String()
}

func isAbsURIPath(path string) bool {
	return filepath.IsAbs(path) || isWindowsDrivePath(path) || isUNCPath(path)
}

func isWindowsDrivePath(path string) bool {
	return len(path) >= 3 && unicode.IsLetter(rune(path[0])) && path[1] == ':' && (path[2] == '/' || path[2] == '\\')
}

func isUNCPath(path string) bool {
	return strings.HasPrefix(path, "//") || strings.HasPrefix(path, `\\`)
}

func uriSlash(path string) string {
	if runtime.GOOS == "windows" || isWindowsDrivePath(path) || isUNCPath(path) {
		return strings.ReplaceAll(path, "\\", "/")
	}
	return path
}

func trimDriveSlash(path string) string {
	if len(path) >= 3 && path[0] == '/' && unicode.IsLetter(rune(path[1])) && path[2] == ':' {
		return path[1:]
	}
	return path
}
