package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/egoisutolabs/goxlint/internal/config"
	"github.com/egoisutolabs/goxlint/internal/lintrun"
	"github.com/egoisutolabs/goxlint/internal/lsp"
)

// lspCommand runs the experimental language server on stdin and stdout.
// Usage and runtime errors go to stderr so they do not mix with JSON-RPC.
func lspCommand(args []string, stdin io.Reader, stdout, stderr io.Writer, reg *config.Registry) int {
	fs := flag.NewFlagSet("goxlint lsp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	chdir := fs.String("C", "", "change to `dir` before loading config and packages; -c selects the config file")
	configPath := fs.String("c", "", "path to config file (default: nearest "+config.FileName+")")
	tags := fs.String("tags", "", "comma-separated build tags for type-aware loading, as in go build -tags")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goxlint lsp [-C dir] [-c path] [-tags tags]\n\nThe lsp subcommand is experimental.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "goxlint lsp: unexpected argument %q\n", fs.Arg(0))
		return 1
	}
	dir, err := workingDir(fs, *chdir)
	if err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 1
	}
	server := lsp.NewServer(stdin, stdout, lsp.Options{
		Registry:   reg,
		ConfigPath: *configPath,
		Tags:       lintrun.SplitTags(*tags),
		Dir:        dir,
	})
	server.Log = stderr
	if err := server.Run(); err != nil {
		fmt.Fprintln(stderr, "goxlint:", err)
		return 1
	}
	return 0
}
