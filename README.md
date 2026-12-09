# anvil-mcp

[![M8ven Score](https://m8ven.ai/badge/mcp/florune-anvil-mcp-9ymyyj?v=3db782155673ed9e8ed742360ff54677)](https://m8ven.ai/mcp/florune-anvil-mcp-9ymyyj?s=readme)

[中文文档](README.zh-CN.md)

**A single-binary Go MCP server that gives AI coding agents on Windows dependable replacements for the things they keep getting wrong in PowerShell: reading and editing files without breaking encodings, running commands without quoting bugs, managing dev servers, surgical config edits, code navigation, Git digests and Office/PDF inspection.**

Built on the official [Model Context Protocol Go SDK](https://github.com/modelcontextprotocol/go-sdk) (`stdio` transport). No Node.js, Python or other runtime required.

---

## Why `anvil-mcp`?

On Windows, AI agents waste turns and tokens on the same failures again and again:

- `Get-Content` shows GBK/UTF-16 files as garbage; `Set-Content` / `Out-File` silently rewrite files as UTF-16 or add/drop a BOM and change CRLF.
- Commands break on quoting: `"`, `$`, `&&`, Chinese text, paths with spaces.
- `npm run dev` never returns and blocks the agent; killing it leaves `node.exe` behind.
- Editing `package.json` by decode + re-encode reorders every key; editing TOML drops comments.
- Reading a 1,500-line file to find one function signature.

`anvil-mcp` replaces those workflows with **34 deterministic tools** designed so that even weaker models use them correctly: every "not found" result explains why and suggests the next call, output is bounded, and writes never corrupt files.

What it was tested against:

- Surgical JSON/TOML patching was run against 1,617 real config files (68,687 paths, set + delete each) and verified against a decode/modify oracle.
- Encoding round trips were checked on ~29,800 real text files (UTF-8, UTF-8 BOM, UTF-16, GBK).
- tree-sitter outlines were run on 1,265 real source files (C/C++/C#/JS/TS/TSX/Python/Rust/Vue): 13,855 declarations, no bad line ranges, ~4 ms per file.
- End-to-end acceptance runs with a weak model (only a task description, no tool instructions) edited GBK and UTF-8-BOM/CRLF files byte-exactly, started and stopped a dev server, and committed a message containing `"`, `$HOME`, `&` and Chinese characters — without a single PowerShell call.

---

## Tools (34)

| Area | Tool | What it replaces / does |
| :--- | :--- | :--- |
| Core | `anvil_info` | Version, allowed roots, the directory relative paths resolve against, exposed tools, limits. |
| **Files** | `file_read` | `Get-Content` / `cat`. Line numbers, ranges, tail (`start_line: -50`), several files per call, or **exactly one function/class by name** (`symbol: "UserService.Login"`); auto-detects UTF-8 / BOM / UTF-16 / GBK. |
| **Files** | `file_edit` | `Set-Content` / sed. Exact `old -> new` replacement (one or many edits, all-or-nothing) written back in the file's **original encoding, BOM and line endings**. When `old` is not found, the error shows the closest real text to copy. |
| **Files** | `file_write` | `Out-File` / `New-Item`. Create or overwrite (explicit `overwrite: true`), atomic, controllable encoding/EOL. |
| **Files** | `file_ops` | `New-Item` / `Move-Item` / `Copy-Item` / `Remove-Item`: mkdir, move (across drives), copy (directories too), delete **to the Recycle Bin** by default. Roots can never be deleted or moved. |
| **Files** | `encoding_tool` | Find files with unexpected encodings / line endings across a directory and convert them (dry run by default, lossy files refused). |
| **Files** | `file_find` | `Get-ChildItem -Recurse`. Name/glob/`**` search, skips `node_modules`, `.git`, `bin`, `obj`..., sorting and paging, "did you mean" names. |
| **Exec** | `run_command` | Typing commands into PowerShell. Program + **argument array, no shell**; GBK output decoded, colors stripped, head + tail of long output, whole process tree killed on timeout, stdin closed so prompts cannot hang. |
| **Exec** | `build_diagnose` | Runs the project's build/type-check/test (auto-detected: go vet/test, tsc, eslint, dotnet, cargo, mvn, gradle, pytest) and returns only `{file, line, col, severity, code, message}` problems, errors first. Can also parse output you already have. |
| **Exec** | `proc_start` / `proc_status` / `proc_logs` / `proc_stop` | Dev servers and watchers: start in background, wait for a port or log line, read new output by cursor or regex, stop the whole tree. |
| Code | `project_map` | Compact tree, language stats, manifests (Go, npm, Cargo, Python, Maven, Gradle, .NET, PHP, CMake), **how to build/test/run** (scripts, Makefile, CI steps) and AI instruction files to read first. |
| Code | `code_outline` | Types/functions with **exact line ranges and nesting** (classes -> methods), signatures and doc comments. Go via go/ast; C, C++, C#, Java, JavaScript, TypeScript/TSX, Python, Rust, PHP and Vue via tree-sitter. `precision` tells whether a real parser or the heuristic fallback was used. |
| Code | `code_deps` | Impact analysis: what a file imports (resolved to project files, externals flagged) and which files import it. Go, TS/JS/Vue (relative, index, `@/`), Python, C/C++; C#/Java by namespace. |
| Code | `code_find_symbol` | Definitions first, then references, then tests; Go hits include the enclosing function. |
| Structured | `struct_query` | Query JSON / **JSONC** / YAML / TOML / `.env` by path; misses return available keys and the closest key name. |
| Structured | `struct_patch` | Set/delete/append in JSON/JSONC/YAML/TOML/`.env` **editing only the target bytes** — key order, comments, quotes and indentation are preserved; several changes per call (`ops`, all or nothing). Every change is verified semantically before writing. `dry_run: true` by default. |
| Structured | `table_inspect` | `.xlsx` / `.csv` / `.tsv` with search, column projection and paging. |
| Structured | `doc_extract` | Text from `.docx` / `.pdf`, `.zip` listing and previews. |
| Search | `fast_search` | `Select-String` / `findstr`. Concurrent search grouped by file; searches GBK/UTF-16 files, several queries, `**` globs, exclude, lines/files/count output; explains zero results (unescaped regex, case, globs). |
| Search | `batch_replace` | Multi-file replace with diffs, `dry_run: true` by default. |
| Git | `git_digest` | Branch, ahead/behind, staged/unstaged/untracked, diff stats and recent commits in one call. |
| Git | `git_diff` | Unstaged/staged/branch diffs with per-file size budgets; flags CRLF-only changes and untracked files. |
| Git | `git_log` / `git_show` / `git_blame` | History filtered by path/author/date/message, one commit with budgeted patch, line-range blame merged by commit. |
| Git | `workspace_git_status` | Status of every repository under a directory; clean repos collapsed, line-ending-only churn detected. |
| Net | `http_request` | `curl` / `Invoke-WebRequest` without quoting issues; `save_to` for downloads. Only localhost/private networks unless hosts are listed in `net.allow_hosts`. |
| Windows | `port_inspect` | Which process owns a port (PID, name, command line). Read-only. |
| Windows | `port_kill` | Free a busy port: stops the listening process tree, never system processes or the server itself. |
| Windows | `env_inspect` | OS, ANSI code page (936 = GBK), installed toolchains with path and version, PATH problems (missing/duplicate), every PATH match of a command, dev environment variables (proxy credentials masked). |
| Windows | `clipboard_tool` | Read clipboard text or save clipboard images. |

**Exec tools are opt-in.** `run_command`, `build_diagnose` and `proc_*` run programs, so they only appear after you set `exec.enabled: true` in `config.yaml` (28 tools are exposed by default, 34 with exec enabled).

### Profiles

Fewer tools make weaker models choose better. Set `server.profile` in `config.yaml`:

- `minimal` — file read/edit/write/find, search, outline, `run_command`
- `dev` — everyday development set (everything except the clipboard)
- `full` — everything (default)

`server.disabled_tools` hides individual tools.

---

## Safety

- **Path confinement**: every path is resolved (symlinks included) and must stay inside `security.allowed_roots`; `..` traversal, NTFS alternate data streams and dangling write symlinks are rejected.
- **No silent corruption**: `file_edit` refuses files that cannot be re-encoded byte-for-byte; `struct_patch` refuses to write when the result does not match the intended change.
- **Atomic writes** (temp file + sync + rename) everywhere.
- **Command execution is opt-in** (`exec.enabled: false` by default) and limited to an allowlist of developer tools; `format`, `diskpart`, `bcdedit`, `shutdown`... are always refused, shell mode is off by default and destructive script patterns are blocked. Process trees run in a Windows Job Object and die with the server.
- **Bounded output**: every response respects `max_output_bytes` with UTF-8-safe truncation and paging hints.
- Logs go to stderr only; stdout carries MCP frames.

---

## Install

Windows is the primary target; the server also builds on Linux/macOS (Windows-only tools are stubbed).

| Option | Syntax engine | Notes |
| :--- | :--- | :--- |
| **Prebuilt exe** from [Releases](https://github.com/florune/anvil-mcp/releases) | tree-sitter | Recommended. Single exe, no runtime needed (uses the Windows 10/11 built-in UCRT). |
| `go install github.com/florune/anvil-mcp/cmd/anvil-mcp@latest` | Go: go/ast, others: heuristic | Works without a C compiler. Check `anvil_info.syntax_engine`. |
| `.\build.ps1` with [zig](https://ziglang.org) installed (`winget install zig.zig`) | tree-sitter | Builds the full version from source (cgo via `zig cc`). Without zig it builds the pure-Go variant. |

From source (Go 1.24+, developed with Go 1.26):

```powershell
git clone https://github.com/florune/anvil-mcp.git
cd anvil-mcp
.\build.ps1 -Test        # vet + tests, then bin\anvil-mcp.exe with a version stamp and sha256
```

### Configure

Configuration precedence: `-config <path>` → `ANVIL_MCP_CONFIG` → `./config.yaml` → `<exe_dir>/config.yaml` → built-in defaults (current directory as the only allowed root).

```powershell
copy config.example.yaml config.yaml   # then edit allowed_roots, enable exec if wanted
```

Useful flags: `-roots "D:\projects,E:\work"` overrides `allowed_roots`; `-workspace D:\projects\app` sets the directory relative paths resolve against.

Relative paths resolve against, in order: `security.workspace_root` / `-workspace` → the project root reported by the client (MCP roots, older protocol versions) → the server's working directory if it is inside an allowed root → the first allowed root. `anvil_info` shows which one is active. Absolute paths always work.

---

## Client Setup

Replace `C:\path\to\anvil-mcp` with your build location.

**Claude Code**

```bash
claude mcp add -s user anvil-mcp -- C:\path\to\anvil-mcp\bin\anvil-mcp.exe -config C:\path\to\anvil-mcp\config.yaml
```

**Codex** (`~/.codex/config.toml`)

```toml
[mcp_servers.anvil-mcp]
command = 'C:\path\to\anvil-mcp\bin\anvil-mcp.exe'
args = ["-config", 'C:\path\to\anvil-mcp\config.yaml']
# optional: let Codex call the tools without asking each time
default_tools_approval_mode = "approve"
```

**Cursor / Antigravity** (`mcp.json` / `mcp_config.json`)

```json
{
  "mcpServers": {
    "anvil-mcp": {
      "command": "C:\\path\\to\\anvil-mcp\\bin\\anvil-mcp.exe",
      "args": ["-config", "C:\\path\\to\\anvil-mcp\\config.yaml"]
    }
  }
}
```

---

## Recommended Agent Rules

Put this in `AGENTS.md`, `CLAUDE.md` or `.cursorrules`:

```markdown
## Prefer anvil-mcp tools (Windows)
- Read files with `file_read` (handles GBK/UTF-16/BOM); never Get-Content/cat.
- Change existing files with `file_edit` (keeps encoding, BOM and CRLF); create or replace whole files with `file_write`. Never write files with Set-Content/Out-File/echo >.
- Run programs with `run_command` (arguments as an array, no shell quoting). Long-running programs: `proc_start` (wait_for_port / wait_for_log), `proc_logs`, `proc_stop`.
- Find files with `file_find`, search text with `fast_search`, get structure with `code_outline` before reading big files.
- Config files: `struct_query` / `struct_patch` (review the dry-run diff, then dry_run=false).
- Git overview: `git_digest`; HTTP: `http_request`; busy port: `port_inspect` / `port_kill`.
- Compile/test errors: `build_diagnose`. Toolchain versions and PATH: `env_inspect`. Move/copy/delete/mkdir: `file_ops` (deletes go to the Recycle Bin). Before changing a shared file: `code_deps`.
- Prefer absolute paths.
```

---

## Development

```text
cmd/anvil-mcp/          entrypoint, profiles, MCP roots, stdio E2E tests
internal/config/        YAML config, defaults, ${ENV} and ~ expansion
internal/security/      path confinement, relative-path base, "did you mean" hints
internal/textenc/       encoding/BOM/EOL detection and byte-exact re-encoding
internal/syntax/        declarations and symbols: go/ast + tree-sitter (cgo builds only)
internal/procjob/       Windows Job Objects (kill whole process trees)
internal/globx/         case-insensitive globs with ** support
internal/fsutil/        atomic writes, Recycle Bin
internal/mcpkit/        bounded results, paging, error hints
internal/modules/
  files/                file_read, file_edit, file_write, file_find, file_ops, encoding_tool
  execops/              run_command, build_diagnose, proc_*
  code/                 project_map, code_outline, code_find_symbol, code_deps
  structured/           struct_query, struct_patch (surgical JSON/JSONC/TOML/YAML/.env), table_inspect, doc_extract
  search/               fast_search, batch_replace
  gitops/               git_digest, git_diff, git_log, git_blame, git_show, workspace_git_status
  netops/               http_request
  winops/               port_inspect, port_kill, env_inspect, clipboard_tool
docs/ROADMAP.md         plan and acceptance log (Chinese)
```

Each module implements `registry.Module` (`Name`, `Register`, `Close`), routes paths through `security.Guard` and returns results via `mcpkit`.

```powershell
go vet ./...
go test -count=1 ./...                 # pure-Go mode
.\build.ps1 -Test                      # with zig: vet + tests in cgo (tree-sitter) mode, then build
# optional real-world stress tests against a directory of your own projects:
$env:ANVIL_REALWORLD_DIR = "D:\projects"; go test -run RealWorld -v ./internal/...
```

Release notes: [CHANGELOG.md](CHANGELOG.md).

---

## License

MIT — see [LICENSE](LICENSE).
