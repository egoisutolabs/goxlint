# How goxlint works

This document describes what goxlint does during a run. Read it to understand
performance, load errors, and the order of results.

## Overview

1. Read the command line and the configuration.
2. Select the load mode.
3. Load the files.
4. Run the file rules on each file.
5. Run the package rules on each package.
6. Apply suppressions and report unused suppressions.
7. Apply fixes, if a fix flag is set. Then load and lint again.
8. Show the diagnostics and the summary. Exit with a code.

## 1. Configuration

If you set `-C`, goxlint selects that directory first. goxlint finds
`.goxlintrc.json` from that directory and decodes it. Then it applies the `-D`,
`-W`, and `-A` flags. Then it validates all rule IDs and categories against the
registered plugins. An error stops the run with exit code `2`. goxlint does not
load or change files before this step is complete.

## 2. Load mode

goxlint has two load modes.

| Mode | When | What a rule gets |
| --- | --- | --- |
| Syntax mode | No enabled rule has `NeedsTypes` or `NeedsSSA`. | The syntax tree and the source. |
| Typed mode | One or more enabled rules have `NeedsTypes` or `NeedsSSA`. | Also `Pkg` and `TypesInfo`. A rule with `NeedsSSA` can also read SSA form. |

Syntax mode is much faster. It only parses files.

## 3. Loading

### Syntax mode

goxlint expands the patterns itself:

- `dir/...` walks the directory tree. goxlint skips `vendor`, `testdata`,
  `node_modules`, and directories whose names start with `.` or `_`.
- goxlint reads all `.go` files. It does not examine build constraints.
- goxlint does not stop at nested modules.
- goxlint parses the files at the same time on all processors.

### Typed mode

goxlint uses `golang.org/x/tools/go/packages`. It has the same behavior as
`go build` and `go vet`:

- The Go tool expands the patterns. `./...` does not go into nested modules.
  From a linter module inside the repository, use `-C` with the repository
  root. Read [Run from another directory](cli.md#run-from-another-directory).
- goxlint loads test files too.
- Build constraints apply. Files that need a build tag are not loaded. Give
  the tags with `--tags`.
- A `.go` file pattern loads the package that contains the file.

Each file is linted one time, also when it is in more than one variant of a
package.

### Both modes

goxlint does not lint generated files or files that agree with `ignorePatterns`.

### Stdin buffers

With `--stdin-filename`, the source from stdin replaces disk contents for that
file. Syntax mode parses the buffer and sibling files. Typed mode passes the
buffer through `packages.Config.Overlay` and loads its package. The engine
uses the same buffer for the syntax tree, source text, and type information.

Package rules can use other loaded files as evidence. The CLI shows ordinary
findings only for the supplied file. It also shows internal rule errors from
supporting files. With a fix flag, it changes the overlay between
passes and writes the resulting source to stdout. It does not write files.
Read [Source from stdin](cli.md#source-from-stdin).

### Load errors

A load error occurs when:

- A file or a pattern does not exist.
- A file has a syntax error.
- A package has a type error (typed mode).

A load error does not stop the run. goxlint shows each error one time on stderr.
It lints all files that it can, and it exits with code `2`.

A load error makes some results unreliable. goxlint marks these files as
incomplete:

- All files in the directory of a file that did not load (syntax mode).
- All files of a package that has errors (typed mode).
- All files of a package that imports a package with errors, directly or
  through other packages (typed mode). Their type information can be partial.

For an incomplete file, goxlint:

- Runs the file rules and shows their diagnostics.
- Does not run package rules on its package.
- Does not report unused suppressions.
- Does not apply fixes.

Files in other packages are not affected.

## 4. File rules

For each file, goxlint finds the enabled rules after overrides. It calls `Create`
of each rule. Then it walks the syntax tree one time. During the walk, it calls
the handlers of all rules.

- goxlint visits only the node types that the rules registered. An interface
  handler, such as `ast.Stmt`, runs only for the node types that implement
  the interface.
- A pattern handler is a handler for the root node type of the pattern.
  goxlint calls it in this same walk. An interface root, such as `$x`, runs
  for the concrete node types that implement that interface.
- When a rule calls `UsesOf`, goxlint walks that file again and records each
  use. It records the uses one time for the file and shares them with the
  other rules.
- When a rule with `NeedsSSA` calls `SSA`, `SSAFuncLit`, or `SSAPackage`,
  goxlint builds SSA for that package. It builds SSA one time and shares it
  with the other rules of the package. If no enabled rule has `NeedsSSA`,
  goxlint does not build SSA.
- goxlint lints different files at the same time.
- If a rule causes a panic, goxlint stops that rule on that file and reports an
  internal error. Other rules continue.

## 5. Package rules

goxlint puts the files in groups by directory and package name. For each group,
it runs each enabled package rule one time, in rule ID order. Different groups
run at the same time. If a package rule has `NeedsSSA`, goxlint can build SSA
for every typed package in the group. A file where the rule is off can still
supply SSA as evidence. Read [Package rules](package-rules.md).

## 6. Suppressions

goxlint applies suppressions to the diagnostics of both phases together. Then it
adds unused-suppression reports. The audit uses the registered rule IDs and
the rules enabled for each file. Non-redundant targets for registered rules
that are off for the file are kept. Read [Suppressions](suppressions.md).

## 7. Fixes

If you give a fix flag, goxlint applies the permitted fixes and writes the files.
Then it loads and lints all files again. It repeats this process until no fixes
apply, with a limit of ten passes. It rejects fixes with invalid syntax before
writing. After the last pass, it formats changed files that were originally
`gofmt`-clean. The output shows diagnostics from the final files. Read
[Fixes](fixes.md).

## 8. Output

goxlint sorts the diagnostics of each file by line and column. It shows them in
the selected format. The `default` format also shows a summary:

```text
Found 2 warnings and 1 error.
Finished in 412ms on 38 files with 6 rules using 8 threads (typed mode).
```

The rule count is the number of different rules enabled for one or more files
in the run. A rule that only an override enables is in the count when that
rule is enabled for a file. A rule that overrides turn off for every file in
the run is not in the count. The count is zero when the run has no files.

## Positions

All positions are physical positions in the file. goxlint ignores `//line`
directives. Thus the line and column always agree with the code frame and with
suppression comments.

## Performance

Measured engine times are in [Benchmarks](benchmarks.md).

Use [`--timing`](cli.md#rule-timing) to find expensive rules. The engine records
callback durations in a separate map for each file or package worker. After
the workers finish, it sums the maps by rule ID. The CLI adds the totals from
all lint passes and shows load time separately. Normal runs do not install
handler timers.

- Keep rules in syntax mode when possible. Typed mode type-checks all
  dependencies.
- Register a concrete node type when one node type is enough. An interface
  type matches every node type that implements it.
- Do expensive work only when a cheap test agrees. For example, compare a name
  before you get type information.
