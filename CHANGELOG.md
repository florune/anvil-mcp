# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.4.0] - 2026-12-04

### Added
- `build_diagnose` (exec, opt-in): runs the project's build/type-check/test command (auto-detected from
  go.mod, tsconfig.json, *.sln/*.csproj, Cargo.toml, pom.xml, build.gradle, pytest config — or a preset or
  explicit command) and returns only `{file, line, col, severity, code, message}` diagnostics, errors first.
  Parses go build/vet/test, tsc, eslint, dotnet/msbuild, cargo/rustc, javac/maven, pytest, Python tracebacks
  and gcc/clang output; can also parse output passed in directly.
- `env_inspect`: OS, ANSI code page, installed toolchains with path and version, PATH entries flagged as
  missing/duplicate, all PATH matches of chosen commands, dev environment variables (proxy credentials masked).
- `file_ops`: mkdir, move (across drives), copy (files and directories), delete — to the Recycle Bin by default,
  `permanent: true` to really delete. Allowed roots and the workspace root are protected.
- `encoding_tool`: detect encodings/BOM/line endings across a directory and convert them (dry run by default,
  lossy files refused).
- `code_deps`: what a file imports (resolved to project files, externals flagged) and which project files import
  it — Go, TS/JS/Vue (relative paths, index files, `@/` alias), Python, C/C++; C#/Java by namespace/package.
- `CHANGELOG.md`.

### Fixed
- `build_diagnose` recognizes Windows `go vet` output (`vet.exe:` prefix, `.\main.go` paths).
- `build_diagnose` hints to pass `cwd` when no project directory is known.

### Documentation
- README: exec tools marked as opt-in in the tool table, updated development layout, Codex auto-approval and
  Claude Code user-scope examples, tree-sitter stress-test numbers.

## [0.3.0] - 2026-12-04

First public release.

### Added
- **Files**: `file_read` (encoding-aware, line ranges, tail, several files, read one declaration by `symbol`),
  `file_edit` (exact replacements written back in the original encoding/BOM/line endings, all-or-nothing
  multi-edit, actionable "not found" diagnostics), `file_write`, `file_find`.
- **Exec** (opt-in via `exec.enabled`): `run_command` (argument arrays, no shell, GBK output decoding, process
  tree killed on timeout via Windows Job Objects), `proc_start` / `proc_status` / `proc_logs` / `proc_stop`.
- **Windows**: `port_kill`.
- **Git**: `git_diff` (per-file budgets, CRLF-only detection, untracked notice), `git_log`, `git_blame`,
  `git_show`; `workspace_git_status` compact output and line-ending churn detection.
- **Syntax engine** (`internal/syntax`): go/ast for Go and tree-sitter (cgo builds) for C, C++, C#, Java,
  JavaScript, TypeScript/TSX, Python, Rust, PHP and Vue scripts — exact outlines with nesting, signatures and doc
  comments; comment/string-aware symbol search. `anvil_info.syntax_engine` reports the active engine.
- `struct_patch`: surgical JSON/JSONC/TOML edits (only target bytes change, verified against a decoded oracle),
  `ops` for several changes per call, `append`, `.env` files. `struct_query`: JSONC and "did you mean" misses.
- `fast_search`: results grouped by file, GBK/UTF-16 aware, multiple queries, exclude, `**` globs,
  lines/files/count output, zero-result diagnostics.
- `code_find_symbol`: definitions first, tests last or excluded, enclosing function.
- `project_map`: build/test/run commands, more manifests, AI instruction files.
- `http_request`: localhost/private networks by default plus `net.allow_hosts`, checked on redirects and dials;
  `save_to`.
- Tool profiles (`minimal`, `dev`, `full`) and `disabled_tools`; relative-path base from `workspace_root`,
  `-workspace`, MCP roots or the server's working directory, with "did you mean" path errors.
- `build.ps1`: version stamping, sha256, cgo build via zig when available.

### Fixed
- `struct_patch` no longer reorders JSON keys or drops TOML comments.

[Unreleased]: https://github.com/florune/anvil-mcp/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/florune/anvil-mcp/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/florune/anvil-mcp/releases/tag/v0.3.0
