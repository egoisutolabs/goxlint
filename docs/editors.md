# Editors

Your linter can run as an experimental language server. The editor starts
`<linter> lsp` and talks to it over stdin and stdout. This document uses the
name `goxlint` for the linter command. Use the name of your command.

The `lsp` subcommand is experimental. A later release can change the protocol
details, the flags, and the capabilities. Dedicated editor extensions, such as
a VS Code extension, are not in this repository.

The server reports diagnostics and code actions for Go files. Run it next to
gopls. gopls keeps completion, types, and refactoring.

## Start the server

```sh
goxlint lsp
goxlint lsp -C ../..
goxlint lsp -c ./config/.goxlintrc.json -tags integration,e2e
```

The server reads JSON-RPC 2.0 messages from stdin and writes JSON-RPC 2.0
messages to stdout. Usage errors and server log lines go to stderr. Do not mix
other output with stdout.

`goxlint lsp -h` and `goxlint lsp --help` write the usage text to stderr and
exit with `0`.

## Flags

| Flag | Value | Action |
| --- | --- | --- |
| `-C` | directory | Select the directory for the server before config discovery. Relative paths start in this directory. |
| `-c` | path | Use this configuration file. If you do not use `-c`, the server finds the nearest `.goxlintrc.json`. |
| `-tags` | list | Use these build tags in typed mode, for example `-tags integration,e2e`. |
| `-h`, `--help` | | Show the usage text. |

`-C` has the same role as `go -C`. The server searches for `.goxlintrc.json`
from the directory that `-C` selects. A relative `-c` path starts in that
directory. If you do not give `-C`, the server uses the current directory.

The `initialize` request can send a workspace `rootUri`. The server stores
that value. Config discovery and package loading use the directory of the
process, or the directory that `-C` selects. Set that directory to the
workspace root.

The server does not accept package patterns or file patterns. An extra
argument is a usage error.

## Lifecycle

The client and the server use this order:

1. The client sends `initialize`.
2. The server replies with its capabilities.
3. The client sends `initialized`.
4. The client opens, changes, saves, and closes documents.
5. The client sends `shutdown`.
6. The client sends `exit`.

A request before `initialize` gets the error `server not initialized`. After
`shutdown`, a request gets the error `server is shutting down`. The server
ignores notifications that it does not handle, including `$/` notifications
and `workspace/didChangeConfiguration`.

The server name in the `initialize` result is `goxlint`.

## Capabilities

The `initialize` result advertises these capabilities:

| Capability | Value |
| --- | --- |
| `textDocumentSync.openClose` | `true` |
| `textDocumentSync.change` | `1` (full document) |
| `textDocumentSync.save.includeText` | `true` |
| `codeActionProvider` | `true` |

The server uses UTF-16 column positions. It does not negotiate a different
position encoding.

## Diagnostics

The server lints a document when the client sends `textDocument/didOpen` or
`textDocument/didSave`. It uses the unsaved buffer as an overlay. This is the
same overlay path as `--stdin-filename`. File rules, typed rules, and package
rules all see that buffer.

`textDocument/didChange` stores the new buffer. The server does not lint on
`didChange`. Diagnostics stay at the last open or save until the next save.

When the client sends `textDocument/didClose`, the server publishes an empty
diagnostic list for that document.

Each published diagnostic has these fields:

| Field | Contents |
| --- | --- |
| `range` | The source range. Lines start at 0. Columns are UTF-16 offsets. |
| `severity` | `1` for `error`, `2` for `warn`. |
| `code` | The rule ID. |
| `source` | `goxlint`. |
| `message` | The diagnostic message. If the rule set help text, the help is on the next line. |
| `relatedInformation` | Related locations, when the diagnostic has them. |

A related location can point at another loaded file. Columns in that file
are also UTF-16 offsets. If the server does not have the source of that file,
the related range uses only the line.

The server publishes findings for the open file. It also publishes an
internal-error diagnostic from another file in the same load.

An ignored filename produces no diagnostics.

If a rule panics, or reports a position outside its file, the engine turns
that failure into an internal-error diagnostic. The server publishes that
diagnostic. Other rules keep reporting. The server keeps running.

## Code actions

The client sends `textDocument/codeAction`. The server returns `quickfix`
actions for the diagnostics in the request.

| Action | When the server offers it |
| --- | --- |
| A `safe` fix | The diagnostic has a `safe` fix. The action is preferred. |
| A `suggestion` fix | The diagnostic has a `suggestion` fix. The action is not preferred. |
| `Ignore <rule> on this line` | The diagnostic is a rule finding. |

The server does not offer a `dangerous` fix.

The title of a fix action is the fix message. If the fix has no message, the
title is `Apply fix for <rule>`.

The ignore action inserts this comment above the diagnostic line:

```go
//goxlint:ignore acme/no-println ignored from the editor
```

The comment uses the indent of that line. If the previous line already has a
`//goxlint:ignore` directive, the action adds the rule ID to that directive.
The action does not replace the reason.

The server does not offer the ignore action for an internal-error diagnostic
or for `goxlint/unused-suppression`.

If the buffer changed after the last lint, the server returns no code
actions. Save the file, then ask for code actions again.

The server does not support `source.fixAll`.

## Failures

A configuration error or a path error stops that lint. The server sends the
error with `window/logMessage` and publishes an empty diagnostic list. The
server keeps running.

A load error does not stop the server. The server sends each load error with
`window/logMessage` as a warning. It still publishes the diagnostics from the
files that loaded.

A malformed JSON-RPC frame is skipped. A write failure or a broken transport
stops the server.

## Exit codes

| Code | Condition |
| --- | --- |
| `0` | The client sent `shutdown` and then `exit`. Help also exits with `0`. The server also exits with `0` when stdin closes. |
| `1` | A usage error, an invalid `-C` directory, `exit` without `shutdown`, or a transport error. |

A lint run uses `2` for a usage error. The `lsp` subcommand uses `1` for a
usage error.

## Set up a generic LSP client

Use these values in a client that can start a language server over stdio:

1. Set the command to your linter binary.
2. Set the arguments to `lsp`. Add `-C`, `-c`, or `-tags` when you need them.
3. Set the language ID of Go files to `go`.
4. Set the working directory, or `-C`, to the workspace root.
5. Send `file:` URIs for documents on disk. The server rejects other URI
   schemes with `window/logMessage`.

For example:

```text
command: goxlint
args: ["lsp"]
languageId: go
root: the workspace directory
```

If the linter lives in another module, start it with `-C` and the workspace
root:

```text
command: goxlint
args: ["lsp", "-C", "/path/to/workspace"]
languageId: go
root: /path/to/workspace
```

The client must speak JSON-RPC 2.0 with `Content-Length` frames on stdin and
stdout.

## What the server does not include

- Dedicated editor extensions, such as a VS Code extension.
- Editor-specific plugin configuration for Neovim, Helix, or Zed.
- Lint while you type. The server lints on open and on save.
- `source.fixAll`.
- Watching `.goxlintrc.json`. After you change the configuration, save an
  open Go file to lint with the new settings.
- Hover, completion, and other language features.

Read [Command line](cli.md#lsp) for the same flags and exit codes.
Read [Fixes](fixes.md) for fix levels.
Read [Suppressions](suppressions.md) for `//goxlint:ignore`.
