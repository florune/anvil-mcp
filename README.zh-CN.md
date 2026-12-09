# anvil-mcp

[![M8ven Score](https://m8ven.ai/badge/mcp/florune-anvil-mcp-9ymyyj?v=3db782155673ed9e8ed742360ff54677)](https://m8ven.ai/mcp/florune-anvil-mcp-9ymyyj?s=readme)

[English](README.md)

**单个 exe、无运行时依赖的 Go MCP 服务器。为 Windows 上的 AI 编程助手提供 PowerShell 里最容易出错那些操作的可靠替代：不破坏编码地读写文件、不踩引号坑地执行命令、管理开发服务器、精确修改配置、代码导航、Git 摘要，以及 Office/PDF 解析。**

基于官方 [Model Context Protocol Go SDK](https://github.com/modelcontextprotocol/go-sdk)（`stdio` 传输）构建，无需 Node.js、Python 等运行时。

---

## 为什么需要它？

在 Windows 上，AI 助手会反复在同样的地方浪费轮次和 token：

- `Get-Content` 读 GBK / UTF-16 文件出乱码；`Set-Content` / `Out-File` 会悄悄把文件改成 UTF-16、加上或去掉 BOM、改掉 CRLF。
- 命令里有 `"`、`$`、`&&`、中文或带空格的路径时，引号转义出错。
- `npm run dev` 永远不返回，AI 被卡住；强行结束后还残留 `node.exe`。
- 用"解析再序列化"的方式改 `package.json` 会把所有 key 重新排序；改 TOML 会丢掉注释。
- 为了找一个函数签名，整个读进 1500 行的文件。

`anvil-mcp` 用 **34 个确定性工具**替代这些做法。设计目标是**能力较弱的模型也能用对**：每个"找不到"的结果都会说明原因并给出下一步建议，输出有上限，写入不会破坏文件。

实测情况：

- JSON/TOML 精确修改：对 1617 个真实配置文件、68,687 个路径逐一做修改和删除，并与"解析后修改"的预期结果逐一比对。
- 编码往返：在约 29,800 个真实文本文件（UTF-8、UTF-8 BOM、UTF-16、GBK）上验证解码再写回逐字节一致。
- 语法树大纲：在 1265 个真实源文件（C/C++/C#/JS/TS/TSX/Python/Rust/Vue）上运行，识别出 13,855 个声明，起止行号零异常，平均每个文件约 4 毫秒。
- 弱模型端到端验收：只给任务描述、不教工具用法，模型做到了以下几点，全程没有调用 PowerShell：
  - 逐字节正确地修改 GBK 文件和 UTF-8 BOM + CRLF 文件；
  - 启动并停止开发服务器；
  - 提交了一条同时包含 `"`、`$HOME`、`&` 和中文的 git 提交信息，一字不差。

---

## 工具（34 个）

| 类别 | 工具 | 替代什么 / 做什么 |
| :--- | :--- | :--- |
| 核心 | `anvil_info` | 版本、允许访问的根目录、相对路径的基准目录、当前暴露的工具、各项上限。 |
| **文件** | `file_read` | 替代 `Get-Content` / `cat`。带行号，支持行范围、读末尾（`start_line: -50`）、一次读多个文件，或**按名称只读某个函数或类**（`symbol: "UserService.Login"`）；自动识别 UTF-8 / BOM / UTF-16 / GBK。 |
| **文件** | `file_edit` | 替代 `Set-Content` / sed。精确的 `old -> new` 替换（可一次提交多处，要么全部成功要么都不改），按**原编码、原 BOM、原换行符**写回。`old` 找不到时，报错会给出最接近的真实文本供复制。 |
| **文件** | `file_write` | 替代 `Out-File` / `New-Item`。新建或覆盖（覆盖须显式传 `overwrite: true`），原子写入，可指定编码和换行符。 |
| **文件** | `file_ops` | 替代 `New-Item` / `Move-Item` / `Copy-Item` / `Remove-Item`：建目录、移动（可跨磁盘）、复制（包括整个目录）、删除（**默认移到回收站**）。允许访问的根目录本身不能被删除或移动。 |
| **文件** | `encoding_tool` | 在整个目录里找出编码或换行符不一致的文件并转换（默认只预览，无法无损还原的文件拒绝处理）。 |
| **文件** | `file_find` | 替代 `Get-ChildItem -Recurse`。按文件名、glob、`**` 查找；自动跳过 `node_modules`、`.git`、`bin`、`obj` 等目录；支持排序、分页和相似文件名提示。 |
| **执行** | `run_command` | 替代在 PowerShell 里敲命令。程序 + **参数数组，不经过 shell**；GBK 输出自动解码，去掉颜色码，长输出保留开头和结尾；超时结束整个进程树；标准输入关闭，交互提示不会卡住。 |
| **执行** | `build_diagnose` | 运行项目的构建、类型检查或测试（自动识别 go vet/test、tsc、eslint、dotnet、cargo、mvn、gradle、pytest），只返回 `{file, line, col, severity, code, message}` 形式的问题列表，错误排在前面。也可以解析已有的输出文本。 |
| **执行** | `proc_start` / `proc_status` / `proc_logs` / `proc_stop` | 开发服务器、watch 进程：后台启动，等待端口或日志就绪；按游标或正则读取新输出；停止时连同整个进程树一起结束。 |
| 代码 | `project_map` | 紧凑目录树、语言统计、依赖清单（Go、npm、Cargo、Python、Maven、Gradle、.NET、PHP、CMake）、**项目怎么构建/测试/运行**（scripts、Makefile、CI 步骤），以及应先阅读的 AI 指令文件。 |
| 代码 | `code_outline` | 类型、函数的**精确起止行号和嵌套结构**（类 -> 方法），以及签名和文档注释。Go 用 go/ast；C、C++、C#、Java、JavaScript、TypeScript/TSX、Python、Rust、PHP、Vue 用 tree-sitter。`precision` 字段标明用的是真实解析器还是启发式回退。 |
| 代码 | `code_deps` | 影响范围分析：一个文件依赖了谁（解析到项目内的文件，并标出外部包）、被哪些文件依赖。支持 Go、TS/JS/Vue（相对路径、index 文件、`@/` 别名）、Python、C/C++；C#/Java 按命名空间或包匹配。 |
| 代码 | `code_find_symbol` | 先列定义，再列引用，最后是测试文件；Go 的命中附带所在函数名。 |
| 结构化 | `struct_query` | 按路径查询 JSON / **JSONC** / YAML / TOML / `.env`；查不到时返回同级可用的 key 和最接近的 key 名。 |
| 结构化 | `struct_patch` | 在 JSON/JSONC/YAML/TOML/`.env` 中修改、删除或追加，**只改目标位置的字节**：key 顺序、注释、引号、缩进都保持不变；一次可提交多处修改（`ops`，要么全部成功要么都不改）。写入前会校验修改结果符合预期。默认 `dry_run: true`。 |
| 结构化 | `table_inspect` | `.xlsx` / `.csv` / `.tsv`，支持搜索、选列和分页。 |
| 结构化 | `doc_extract` | 提取 `.docx` / `.pdf` 文本，列出 `.zip` 内容并预览其中文件。 |
| 搜索 | `fast_search` | 替代 `Select-String` / `findstr`。按文件分组的并发搜索；能搜 GBK/UTF-16 文件；支持多关键词、`**`、排除规则，以及"匹配行/文件名/计数"三种输出；0 结果时说明原因（正则未转义、大小写、glob 过滤）。 |
| 搜索 | `batch_replace` | 多文件批量替换，输出 diff，默认 `dry_run: true`。 |
| Git | `git_digest` | 一次调用返回分支、领先/落后、暂存/未暂存/未跟踪文件、改动统计和近期提交。 |
| Git | `git_diff` | 未暂存、已暂存或分支间的改动；按文件分配输出预算；标出只有换行符变化的文件，并提示未跟踪文件。 |
| Git | `git_log` / `git_show` / `git_blame` | 按路径、作者、时间、提交信息过滤的历史；单个提交的详情和改动；按行范围 blame，同一提交的连续行合并。 |
| Git | `workspace_git_status` | 目录下所有仓库的状态；干净的仓库合并成一行，并能识别"只是换行符变化"。 |
| 网络 | `http_request` | 替代 `curl` / `Invoke-WebRequest`，没有引号问题；`save_to` 可下载到文件。默认只能访问本机和内网地址，其他主机需加入 `net.allow_hosts`。 |
| Windows | `port_inspect` | 查端口被哪个进程占用（PID、进程名、命令行），只读。 |
| Windows | `port_kill` | 释放被占用的端口：结束监听进程及其子进程，不会动系统进程和本服务自身。 |
| Windows | `env_inspect` | 系统版本、ANSI 代码页（936 即 GBK）、已安装工具链的路径和版本、PATH 问题（不存在或重复的目录）、某个命令在 PATH 里的全部位置、开发相关环境变量（代理密码会打码）。 |
| Windows | `clipboard_tool` | 读取剪贴板文本，或把剪贴板图片保存为文件。 |

**执行类工具默认关闭。** `run_command`、`build_diagnose` 和 `proc_*` 会运行程序，需要在 `config.yaml` 里设置 `exec.enabled: true` 后才会出现（默认暴露 28 个工具，开启后共 34 个）。

### 按需暴露工具（profile）

工具越少，弱模型越不容易选错。在 `config.yaml` 中设置 `server.profile`：

- `minimal`：文件读写查找、搜索、代码大纲、`run_command`
- `dev`：日常开发全套（除剪贴板外的所有工具）
- `full`：全部工具（默认）

`server.disabled_tools` 可以单独隐藏某些工具。

---

## 安全设计

- **路径隔离**：所有路径都会解析（包括符号链接），并且必须位于 `security.allowed_roots` 内；拒绝 `..` 穿越、NTFS 备用数据流、悬空的符号链接写入。
- **不会悄悄写坏文件**：无法逐字节还原编码的文件，`file_edit` 拒绝编辑；修改结果与预期不一致时，`struct_patch` 拒绝写入。
- **全部原子写入**：先写临时文件，同步后再重命名替换。
- **执行命令默认关闭**（`exec.enabled: false`），开启后也只允许白名单里的开发工具。
  - `format`、`diskpart`、`bcdedit`、`shutdown` 等程序始终拒绝。
  - shell 模式默认关闭，危险脚本会被拦截。
  - 进程运行在 Windows Job Object 中，服务退出时一并结束。
- **输出有上限**：所有返回结果都受 `max_output_bytes` 约束，截断时不切坏 UTF-8 字符，并附带分页提示。
- 日志只写到 stderr，stdout 只传输 MCP 消息。

---

## 安装

主要面向 Windows，也能在 Linux/macOS 上编译（仅限 Windows 的工具会返回不支持）。

| 方式 | 解析引擎 | 说明 |
| :--- | :--- | :--- |
| 从 [Releases](https://github.com/florune/anvil-mcp/releases) **下载预编译 exe** | tree-sitter | 推荐。单个 exe，无需任何运行时（使用 Windows 10/11 自带的 UCRT）。 |
| `go install github.com/florune/anvil-mcp/cmd/anvil-mcp@latest` | Go 用 go/ast，其他语言为启发式 | 不需要 C 编译器。可通过 `anvil_info.syntax_engine` 查看。 |
| 装好 [zig](https://ziglang.org)（`winget install zig.zig`）后运行 `.\build.ps1` | tree-sitter | 从源码构建完整版（通过 `zig cc` 启用 cgo）。没有 zig 时构建纯 Go 版。 |

从源码构建（需要 Go 1.24+，开发环境为 Go 1.26）：

```powershell
git clone https://github.com/florune/anvil-mcp.git
cd anvil-mcp
.\build.ps1 -Test        # 先跑 vet 和测试，再生成带版本号和 sha256 的 bin\anvil-mcp.exe
```

### 配置

配置加载优先级：`-config <路径>` → 环境变量 `ANVIL_MCP_CONFIG` → `./config.yaml` → exe 同目录的 `config.yaml` → 内置默认值（只允许访问当前目录）。

```powershell
copy config.example.yaml config.yaml   # 然后修改 allowed_roots，需要时开启 exec
```

常用参数：`-roots "D:\projects,E:\work"` 覆盖 `allowed_roots`；`-workspace D:\projects\app` 指定相对路径的基准目录。

相对路径基准目录的确定顺序：

1. `security.workspace_root` 或 `-workspace` 参数；
2. 客户端告知的项目目录（MCP roots，仅旧版协议的客户端会提供）；
3. 服务进程的工作目录（必须在允许的根目录内）；
4. 第一个允许的根目录。

当前生效的是哪一个，可以用 `anvil_info` 查看。传绝对路径始终有效。

---

## 客户端接入

把 `C:\path\to\anvil-mcp` 换成你的实际路径。

**Claude Code**

```bash
claude mcp add -s user anvil-mcp -- C:\path\to\anvil-mcp\bin\anvil-mcp.exe -config C:\path\to\anvil-mcp\config.yaml
```

**Codex**（`~/.codex/config.toml`）

```toml
[mcp_servers.anvil-mcp]
command = 'C:\path\to\anvil-mcp\bin\anvil-mcp.exe'
args = ["-config", 'C:\path\to\anvil-mcp\config.yaml']
# 可选：允许 Codex 调用这些工具时不再逐次询问
default_tools_approval_mode = "approve"
```

**Cursor / Antigravity**（`mcp.json` / `mcp_config.json`）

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

## 推荐的 Agent 规则

放进 `AGENTS.md`、`CLAUDE.md` 或 `.cursorrules`：

```markdown
## 优先使用 anvil-mcp 工具（Windows）
- 读文件用 `file_read`（自动处理 GBK/UTF-16/BOM），不要用 Get-Content/cat。
- 改已有文件用 `file_edit`（保留编码、BOM 和 CRLF）；新建或整体替换用 `file_write`。不要用 Set-Content/Out-File/echo > 写文件。
- 执行程序用 `run_command`（参数传数组，不用处理引号）。长时间运行的程序用 `proc_start`（配合 wait_for_port / wait_for_log）、`proc_logs`、`proc_stop`。
- 按文件名找文件用 `file_find`，搜内容用 `fast_search`，读大文件前先用 `code_outline` 看结构。
- 配置文件用 `struct_query` / `struct_patch`（先看 dry-run 的 diff，再传 dry_run=false）。
- Git 概况用 `git_digest`；HTTP 用 `http_request`；端口被占用用 `port_inspect` / `port_kill`。
- 编译和测试错误用 `build_diagnose`；工具链版本和 PATH 用 `env_inspect`；移动、复制、删除、建目录用 `file_ops`（删除会进回收站）；修改公共文件前用 `code_deps` 看影响范围。
- 尽量传绝对路径。
```

---

## 开发

```text
cmd/anvil-mcp/          入口、profile、MCP roots、stdio 端到端测试
internal/config/        YAML 配置、默认值、${ENV} 与 ~ 展开
internal/security/      路径隔离、相对路径基准、相似路径提示
internal/textenc/       编码/BOM/换行检测与逐字节还原
internal/syntax/        声明与符号：go/ast + tree-sitter（仅 cgo 构建）
internal/procjob/       Windows Job Object（结束整个进程树）
internal/globx/         不区分大小写、支持 ** 的 glob 匹配
internal/fsutil/        原子写入、回收站
internal/mcpkit/        输出上限、分页、错误提示
internal/modules/
  files/                file_read、file_edit、file_write、file_find、file_ops、encoding_tool
  execops/              run_command、build_diagnose、proc_*
  code/                 project_map、code_outline、code_find_symbol、code_deps
  structured/           struct_query、struct_patch（JSON/JSONC/TOML/YAML/.env 精确修改）、table_inspect、doc_extract
  search/               fast_search、batch_replace
  gitops/               git_digest、git_diff、git_log、git_blame、git_show、workspace_git_status
  netops/               http_request
  winops/               port_inspect、port_kill、env_inspect、clipboard_tool
docs/ROADMAP.md         路线图与验收记录
```

每个模块实现 `registry.Module`（`Name`、`Register`、`Close`），路径统一经过 `security.Guard`，结果通过 `mcpkit` 返回。

```powershell
go vet ./...
go test -count=1 ./...                 # 纯 Go 模式
.\build.ps1 -Test                      # 装有 zig 时：在 cgo（tree-sitter）模式下跑 vet 和测试，然后构建
# 可选：用你自己的项目目录做真实文件压力测试
$env:ANVIL_REALWORLD_DIR = "D:\projects"; go test -run RealWorld -v ./internal/...
```

版本变更记录见 [CHANGELOG.md](CHANGELOG.md)。

---

## 许可证

MIT，详见 [LICENSE](LICENSE)。
