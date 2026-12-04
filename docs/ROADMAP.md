# anvil-mcp 路线图

> 定位：Windows 上 AI 编程助手的**通用上位替代工具集**。目标是让 AI（包括能力较弱的模型）不再拼 PowerShell 语法、不再整文件盲读、不再把文件写坏，用最少的调用次数和 token 完成任务。
>
> 平台：仅 Windows，发布预编译的单个 exe。
> 制定日期：2026-12-03。每个阶段完成后按"验收"一节实测，勾选后再进入下一阶段。

---

## 设计准则（所有工具都必须满足）

| # | 准则 | 说明 |
|---|---|---|
| G1 | **0 结果或出错时给下一步提示** | 不允许只返回 `found:false` 或 `0 hits`。要附带原因诊断和候选项（相似 key、相似文件名、正则转义提示等） |
| G2 | **截断时保留最重要的内容** | 定义排在引用前、源码排在测试前、错误排在警告前；截断时返回 `next_offset` 让 AI 能翻页 |
| G3 | **路径规则唯一且明确** | 相对路径统一按 `workspace_root` 解析（不依赖服务进程的工作目录）；结果中回显 `resolved_path` |
| G4 | **紧凑输出** | 默认省略零值和默认值字段；同一文件的命中按文件分组，不重复输出路径 |
| G5 | **批量优先** | 能一次做完的不拆成多次：多文件读取、多处编辑、多 key 修改、多个关键词搜索 |
| G6 | **写操作不破坏文件** | 保留原文件的编码、BOM、换行符和格式；只改需要改的字节（最小 diff）；原子写入 |
| G7 | **工具描述写明"替代谁"** | 描述第一句说明替代哪个 PowerShell 写法或内置工具，并给一个调用示例；长度控制在 400 字符以内 |
| G8 | **按需暴露工具** | 通过 profile 控制暴露哪些工具，避免弱模型面对几十个工具时选错 |
| G9 | **安全标注准确** | 只读、写文件、执行命令、联网分别使用正确的 MCP 标注，客户端才能对只读工具自动放行 |

**每个功能的完成标准**：单元测试 + stdio 端到端测试 + 实际 AI 场景验收（见第 7 节）。

---

## 第 0 阶段：基础设施与紧急修复

后面所有阶段都依赖本阶段的公共能力，先做。

### 0.1 紧急修复：`struct_patch` 改坏 JSON 和 TOML
- **现状（2026-12-03 实测）**：
  - 改 JSON 的一个值时，**整个文件的 key 被按字母重新排序**，原本写在一行的对象和数组被展开，diff 很大。原因是先反序列化成 map 再整体序列化回去。
  - 改 TOML 时**删掉了所有注释**，key 被重排，`"x"` 被改成 `'x'`。原因是用 `toml.Marshal` 整体重写。
  - 只有 YAML 是按原文精确修改的。
- **目标**：JSON 和 TOML 也做到**只替换目标值所在的那段字节**：
  - JSON：写一个保留字节位置的词法扫描器，定位目标值的 `[start, end)` 后原地替换。新增 key 时沿用同级元素的缩进和逗号风格。
  - TOML：标量值按行精确替换，保留行尾注释。复杂结构（新增表、数组表）如果无法精确修改，就退回整体重写，但必须在结果里返回 `warning: formatting_changed` 并在 diff 中可见。
- **验收**：改 `package.json` 中一个版本号，diff 只有 1 行；带注释的 TOML 改端口后注释仍在。

### 0.2 公共路径解析（G3）
- **现状**：相对路径按服务进程的工作目录解析。不同客户端启动服务时工作目录不同，同一个调用在不同客户端里结果不一样。
- **目标**：配置新增 `workspace_root`（默认取第一个 allowed root）；相对路径一律按它解析；支持 `/` 和 `\` 混用、`~`；所有工具结果回显 `resolved_path`；路径不存在时返回同目录下名字最接近的 3 个文件（G1）。
- **实现时的调整（2026-12-03）**：基准目录的优先级改为：配置的 `workspace_root` → 服务进程工作目录（仅当它位于允许的根目录内；Claude Code、Codex 启动 MCP 服务时工作目录就是项目目录，这是最符合 AI 预期的基准）→ 第一个允许的根目录。基准目录在 `anvil_info.workspace_root` 中可见，路径不存在的报错里也会写明。另外支持 Git Bash 风格的 `/d/xxx` 和 `/mnt/d/xxx` 路径，并自动去掉路径两端多余的引号。

### 0.3 公共提示与截断协议（G1、G2）
- 在 `mcpkit` 中统一结果外壳：`hints: []string`、`truncated`、`next_offset`、`total`。
- 错误统一为"原因 + 建议的下一步"，例如：`路径超出允许范围；允许的根目录为 D:\projects, E:\work`。

### 0.4 编码库 `internal/textenc`
后面的 file_read、file_edit、run_command 都依赖它。
- 检测：BOM（UTF-8、UTF-16LE/BE）→ 无 BOM 的 UTF-16 启发式判断 → 校验是否是合法 UTF-8 → 退回 GBK（CP936）；二进制文件识别。
- 换行符检测：CRLF、LF、混合（统计各自数量）。
- 能按原编码、原 BOM、原换行符写回。
- 测试素材库 `testdata/corpus/`：GBK 文件、UTF-16LE 带 BOM 文件、UTF-8 带 BOM 文件、混合换行文件、二进制文件、超长单行的压缩 JS。

### 0.5 Profile 与工具开关（G8）
- 配置 `profile: minimal | dev | full`，再加 `disabled_tools: []`。
  - `minimal`：file_read、file_edit、file_find、fast_search、code_outline、run_command
  - `dev`：minimal + 结构化配置 + Git + 进程管理 + 端口
  - `full`：全部
- `anvil_info` 返回当前 profile 和实际暴露的工具。

### 0.6 工程卫生
- 执行 `go mod tidy`（目前所有依赖都被标成 `// indirect`）。
- `git init`，加 `.gitattributes`（`*.go text eol=lf`；测试素材库标记为 `-text`，避免被 git 转换换行符）。
- 新增构建脚本 `build.ps1`：版本号注入、`-trimpath`、输出到 `bin/`。

### 第 0 阶段验收
- [x] 0.1 两个回归用例通过；另对本机工作区下 1617 个真实 JSON/TOML 文件、68,687 个路径做修改和删除，JSON 零语义错误（TOML 无法原位修改时退回整体重写并给出警告）
- [x] 相对路径按明确的基准目录解析，基准目录可查询（见 0.2 的调整说明）
- [x] 编码测试素材库在检测、读取、写回后逐字节一致
- [x] `go vet`、`go test` 全部通过

---

## 第 1 阶段：文件读写（替代 Get-Content / Set-Content / Out-File）

AI 在 Windows 上浪费最多的环节。即使客户端自带 Read/Edit，编码处理、按符号读取、批量编辑也是它们没有的能力。

### 1.1 `file_read`
- **为什么现有方式不好用**：
  - PowerShell 的 `Get-Content` 读 GBK 或 UTF-16 文件会出乱码；截取行范围要写 `Select-Object -Skip/-First`，AI 经常写错。
  - 有些客户端的内置 Read 不带行号、不支持多文件，大文件只能整个读。
- **目标**：
  - 参数：`path` 或 `paths[]`（批量）、`start_line`/`end_line`、`max_lines`（默认 400）、`symbol`（第 4 阶段接入语法树后启用：直接返回某个函数或类的完整内容）。
  - 输出：带行号；文件头一行写明 `encoding / bom / eol / total_lines`。
  - 超过 `max_lines` 且没指定范围时：返回前 N 行，再附上该文件的大纲摘要，提示 AI 按行号接着读（G1）。
  - 遇到二进制文件拒绝读取并说明类型；遇到 `.docx`、`.xlsx`、`.pdf` 时提示改用 doc_extract 或 table_inspect。
  - 返回内容哈希 `sha`，供 file_edit 检测文件是否在两次调用之间被改动。

### 1.2 `file_edit`
- **为什么现有方式不好用**：
  - AI 用 `Set-Content` / `Out-File` 写回时，PowerShell 5 默认输出 UTF-16，7 默认输出无 BOM 的 UTF-8。结果原本是 GBK 的文件被转码、原本带 BOM 的文件丢了 BOM、CRLF 变成 LF，**而且 AI 自己察觉不到**。
  - 用正则替换做多行编辑时，转义几乎必错。
- **目标**：
  - 参数：`path`、`edits: [{old, new, replace_all?}]`（一次调用可做多处修改，按顺序执行，要么全部成功要么全部不改）、`expected_sha?`、`dry_run?`。
  - **默认直接写入**，并返回 diff。理由：`old` 必须唯一匹配本身就是安全校验；如果默认只预览，每次编辑都要多一次调用。这一点和 struct_patch、batch_replace 默认只预览不同，要在工具描述里写清楚。
  - `old` 和 `new` 中的 `\n` 自动转换成文件原本的换行符；保留原编码和 BOM（G6）。
  - 匹配失败时的提示（G1）：
    - 0 处匹配：查找忽略空白和缩进后的近似匹配，返回所在行号和原文，告诉 AI 应该怎么改 `old`。
    - 多处匹配：返回每处的行号和上下文，提示加长 `old` 或使用 `replace_all`。
  - 修改后对 JSON、YAML、TOML、Go 文件做语法检查；有语法错误时仍然写入，但返回 `warning`（AI 可能正在分多步修改）。

### 1.3 `file_write`
- **目标**：新建或整体覆盖文件。
  - 覆盖已存在的文件必须传 `overwrite: true`；覆盖时沿用原文件的编码、BOM 和换行符。
  - 新文件默认无 BOM 的 UTF-8；换行符按同目录同扩展名文件的多数派决定，没有参考时用 LF。可以显式指定 `encoding` 和 `eol`（比如 `.bat`、`.ps1` 需要 CRLF 或 BOM）。
  - 自动创建父目录；原子写入。

### 1.4 `file_find`
- **为什么需要**：目前没有任何"按文件名找文件"的工具。AI 只能用 `Get-ChildItem -Recurse -Filter`，又慢又会扫进 `node_modules`。
- **目标**：参数 `pattern`（glob，如 `**/*Dialog*.cs`）、`path`、`type: file|dir`、`sort: name|mtime|size`、`max_results`。自动跳过常见噪声目录；结果包含相对路径、大小、修改时间。

### 1.5 `file_ops`（第 5 阶段再做也可以）
- `mkdir` / `move` / `copy` / `delete`；删除默认移到回收站；路径都要经过安全检查。

### 第 1 阶段验收
- [x] 读 GBK、UTF-16 文件不乱码；编辑后用十六进制比对，除修改处外逐字节一致（另对约 29,800 个真实文本文件做往返测试，只有 4 个第三方库中故意构造的非法编码素材无法还原，file_edit 会拒绝编辑它们）
- [x] 带 BOM、CRLF 的 `.cs` 文件编辑后 BOM 和 CRLF 不变
- [x] `old` 匹配 0 处或多处时，返回的提示能让 AI 下一次调用就改对（单元测试覆盖：缩进不同、中途不一致、带行号前缀、大小写不同、完全不存在）
- [x] 弱模型验收：本机没有 Haiku，改用 agy 的 `gemini-4-carbon-low` 和 codex 默认模型，只给任务描述，完成"给 C# 方法加一行日志 + 改 GBK ini 端口"。两者都只用 anvil 工具完成任务，结果逐字节正确
- 验收中发现：agy 启动 MCP 服务时工作目录不是项目目录，模型不传路径时会搜到整个工作区根目录。已做三项改进：支持客户端 roots（仅旧版协议有效，2026-07-28 版协议已弃用 roots）；基准目录只是猜测时，`file_find` 会提示传项目路径；新增 `-workspace` 启动参数

---

## 第 2 阶段：命令执行（替代 PowerShell 拼命令）

### 2.1 `run_command`
- **为什么现有方式不好用**：
  - 引号和转义：PowerShell、cmd 和程序自身三层规则叠加，AI 经常写错。
  - `&&` 在 PowerShell 5 里不能用；`$` 会被当成变量展开。
  - 程序输出是 GBK 时 AI 看到的是乱码；输出太长会把上下文撑爆。
  - 超时后只杀掉父进程，子进程（比如 npm 拉起的 node）还留在后台。
- **目标**：
  - 参数：`command`（可执行程序名）、`args: []string`（直接传数组，**不经过 shell**）、`cwd`（必须在允许的根目录内）、`env`（额外的环境变量）、`stdin`、`timeout_seconds`（默认 60，最大 600）。
  - 输出：`exit_code`、`duration`、`stdout`、`stderr`。按 0.4 的编码库自动解码成 UTF-8；输出太长时**保留开头 N 行和结尾 M 行**（错误信息通常在结尾）。完整输出可选保存到文件。
  - 进程放进 **Windows Job Object**，超时或服务退出时连同子进程一起结束。
  - 可执行程序解析：按 PATH 和 PATHEXT 查找（处理 `npm` 实际是 `npm.cmd` 这类情况），结果里回显实际执行的完整路径。
  - 可选 `shell: "pwsh" | "cmd"`，用于确实需要管道的场景，**默认关闭**，需要在配置里开启。
- **安全边界**：
  - 模块默认关闭，需要在配置里开启。
  - `exec.allow`：允许执行的程序白名单（如 `git, go, node, npm, pnpm, dotnet, cargo, python`）；`exec.deny`：参数黑名单规则（如 `rm -rf /`、`format`、`Remove-Item -Recurse` 指向根目录）。
  - 标注为破坏性、非只读，客户端会要求用户确认。

### 2.2 后台进程管理：`proc_start` / `proc_status` / `proc_logs` / `proc_stop`
- **为什么需要**：AI 运行 `npm run dev`、`go run .` 这类不会自己结束的命令时，调用会一直卡住直到超时；在 PowerShell 里用 `Start-Process` 又拿不到日志。
- **目标**：
  - `proc_start`：参数同 run_command，再加 `name`、`wait_for: {port | log_regex, timeout}`。日志写入环形缓冲区和文件。返回进程 id 以及"是否已就绪"。
  - `proc_logs`：参数 `tail`、`since_cursor`（增量读取）、`grep`。
  - `proc_status` 列出所有由本服务启动的进程；`proc_stop` 结束整个进程树。
  - 服务退出时清理所有子进程。

### 2.3 `port_inspect` 增加结束进程
- 增加 `kill: true` 参数（结束占用端口的整个进程树）。需要确认，标注为破坏性；系统进程（PID 4、svchost 等）拒绝结束。
- **实现时的调整**：改为独立工具 `port_kill`，不给 `port_inspect` 加参数。这样 `port_inspect` 仍是只读工具，客户端可以继续自动放行；`port_kill` 单独标注为破坏性操作。它只结束监听该端口的进程（不动已连接的客户端），结束后会复查端口是否已释放；不会结束系统进程，也不会结束 anvil-mcp 自身。

### 第 2 阶段验收
- [x] 带空格、引号、`$`、中文的参数原样传给程序（回显测试程序 + `.cmd` 批处理 + stdio 端到端测试）
- [x] GBK 输出不乱码（测试程序直接输出 GBK 字节验证；cmd shell 模式输出中文验证）
- [x] `npm run dev` 用 proc_start 启动，等端口就绪后返回；proc_stop 后不残留 node 进程（弱模型实测：npm → cmd → node 整条进程树被清理，端口释放）
- [x] 不在白名单里的程序被拒绝，并提示如何修改配置
- [x] 弱模型（agy `gemini-4-carbon-low`）实测：启动开发服务器 → 检查接口 → 停止 → git 提交。提交信息 `修复: 登录页 "记住我" 失效 ($HOME 路径 & 中文)` 一字不差，全程没有调用 PowerShell
- 实测中修复的问题：Windows 会给控制台程序挂一个隐藏的 conhost.exe，起初被误报为"遗留后台进程"，现已排除

---

## 第 3 阶段：现有工具打磨

### 3.1 `struct_query` / `struct_patch`
| 问题 | 现状（实测） | 目标 |
|---|---|---|
| key 不存在 | 只返回 `found:false` | 返回最长的有效前缀、该处所有子 key、拼写最接近的候选（G1） |
| JSONC 不支持 | `tsconfig.json`、VS Code 的 `settings.json` 带注释，解析失败；`.jsonc` 扩展名无法识别 | 支持 JSONC 的读取和精确修改（保留注释） |
| 一次只能改一处 | 改 5 处要调用 10 次 | `ops: [{op: set\|delete\|append\|insert, path, value}]` 一次完成 |
| 不支持 `.env` 写入 | 只能读 | 支持 set 和 delete，保留注释和顺序 |
| 格式覆盖不全 | 只有 JSON、YAML、TOML、.env | 新增 XML（`pom.xml`、`*.csproj`）、INI、`.properties` 的查询；XML 的修改放到后面 |

### 3.2 `fast_search`
| 问题 | 现状（实测） | 目标 |
|---|---|---|
| 正则写错时静默 | `func (g \*Guard)` 括号未转义，返回 0 条且无提示 | 0 命中时诊断：未转义的元字符、按字面量搜索有多少条、按忽略大小写搜索有多少条 |
| 只有一种输出模式 | 想知道"哪些文件包含"时也返回所有行 | `output: lines \| files \| count` |
| 一次只能搜一个词 | — | `queries: []`，任意一个匹配即算命中，结果标明命中的是哪个词 |
| 无法排除 | — | `exclude` glob |
| 输出冗余 | 每条命中都重复完整文件路径 | 按文件分组（G4） |

### 3.3 `code_find_symbol`
| 问题 | 现状（实测） | 目标 |
|---|---|---|
| 定义被截掉 | `max_hits=5` 时返回的 5 条全是引用 | 定义永远排在最前面，不参与截断 |
| 测试文件干扰 | — | 源码在前、测试在后；`include_tests` 开关 |
| 缺少上下文 | 只有一行片段 | 每条命中附带它所在的函数或类名 |
| 非 Go 语言不准 | 全词匹配，会命中注释和字符串 | 第 4 阶段改用语法树 |

### 3.4 Git
| 工具 | 问题 | 目标 |
|---|---|---|
| `git_digest` | 只有统计，看不到改了什么 | 不变，保持轻量；增加 `compact` 参数 |
| 新增 `git_diff` | AI 只能用 `git diff` 拿到全部内容，容易撑爆上下文 | 参数：`paths`、`staged`、`base_ref`、`context_lines`、每个文件的字节预算；超出预算的文件只给统计并提示单独查看 |
| 新增 `git_log` | — | 按路径、作者、时间、提交信息过滤；可选附带每个提交改动的文件 |
| 新增 `git_blame` | — | 按行范围查看，同一提交的连续行合并成一段 |
| 新增 `git_show` | — | 某个提交的统计信息，可选带具体改动（有预算） |
| `workspace_git_status` | 20 个仓库输出很长；其中一个仓库显示 8000 多个未暂存文件，未做任何说明 | 默认紧凑表格；干净的仓库合并成一行；未暂存文件数异常多时检查是否只是换行符差异并提示 |

### 3.5 `project_map`
- **现状**：只识别 go.mod、package.json、Cargo.toml、pyproject.toml。
- **目标**：
  - 新增 `pom.xml`、`build.gradle(.kts)`、`*.csproj` 和 `*.sln`、`requirements.txt`、`composer.json`、`CMakeLists.txt`。
  - **识别"怎么构建、怎么测试"**：`package.json` 的 scripts、Makefile 的目标、`justfile`、`.csproj` 的项目类型、CI 配置文件里的命令。这是 AI 拿到新仓库后最想知道的信息。
  - 识别并汇总项目里的 AI 指令文件（`AGENTS.md`、`CLAUDE.md`、`.cursorrules`）。

### 3.6 `http_request`
- 增加 `allow_hosts`（默认只允许 `localhost`、`127.0.0.1` 和内网地址，其他地址需要在配置里放开）。
- 增加 `save_to`：把响应体保存到文件（用于下载或大响应）。
- 响应头默认只返回常用的几个，可选返回全部。

### 3.7 `table_inspect` / `doc_extract` / `clipboard_tool`
- 本轮没有实际调用测试。先补充真实文件的回归用例：合并单元格的 xlsx、GBK 编码的 CSV、扫描版 PDF（无文本层时提示"需要 OCR"而不是返回空）。

### 第 3 阶段验收
- [x] 上面每个表格的"现状"一列都写成回归测试，并全部通过（`fast_search`、`code_find_symbol`、Git 工具、`project_map`、`http_request`、`struct_query`/`struct_patch` 各有专项测试）
- [x] 改带注释的 `tsconfig.json`，注释保留，diff 只有 1 行（第 0 阶段已完成）
- [x] 弱模型自我纠正：agy `gemini-4-carbon-low` 第一次传了相对路径，报错里的基准目录提示让它在下一次调用就改为绝对路径
- [x] 弱模型实测（只给任务描述）：用 `git_blame` / `git_log` / `git_show` 查出某行的来源提交；用 `struct_patch` 的 `ops` 一次修改 `package.json` 两处（diff 只有这两处）；修改 `.env`（CRLF 和中文注释保留）；用 `git_diff` 列出改动并提示未跟踪文件。全程没有调用 PowerShell
- 实现时的调整：
  - `http_request` 默认返回全部响应头，只去掉 Date、安全策略等噪声头（白名单方式会丢掉调试时最有用的自定义 `X-` 头）；
  - `fast_search` 的输出改为按文件分组（`files[].hits`），并且会先解码再搜索，GBK/UTF-16 文件也能用中文搜到；
  - 抽出共享的 `internal/globx`，`fast_search`、`batch_replace`、`file_find` 都支持 `**`。

---

## 第 4 阶段：语法树（tree-sitter）

### 4.0 现状（实测）
- C# 文件 337 行只识别出 2 个声明：参数换行的多行签名和 `{` 另起一行的写法（C# 的标准风格）都匹配不上。Java 和 C++ 存在同样的问题。
- 所有非 Go 语言都没有 `end_line`。
- Rust 的 impl 方法没有归到所属类型下。
- Vue 只能识别 script 里的箭头函数，识别不了 `defineProps`、`ref`、`computed`。
- `code_find_symbol` 对非 Go 语言会命中注释和字符串。

### 4.1 构建链验证（先做，决定是否采用 cgo 方案）
- 用 `zig cc` 作为 C 编译器，编一个只包含 C# 语法的最小例子；确认静态链接后是一个不依赖额外 DLL 的 exe；记录 exe 体积和编译时间。
- 如果失败或体积不可接受，退回 wazero + WASM 语法包的纯 Go 方案。

### 4.2 解析器封装 `internal/syntax`
- 统一管理语法树和解析器的生命周期（C 侧内存需要手动 `Close`，否则常驻进程会持续泄漏）。
- 解析器池；单文件大小上限；解析超时。
- 压力测试：连续解析 1 万次后内存平稳。

### 4.3 统一声明模型
- 每种语言一个查询文件，提取结果统一为：`kind / name / signature / start_line / end_line / children[] / doc`（doc 只取文档注释第一行）。
- 首批语言：TS、JS、TSX、Vue（先按 SFC 结构拆出 script 部分）、Python、Java、C#、C/C++、Rust、PHP、Kotlin。Go 继续使用原生语法树解析。
- 不支持的语言保留现有正则方案兜底，并在结果中标明 `precision: heuristic`。

### 4.4 接入各工具
- `code_outline`：所有支持的语言都有 `end_line` 和嵌套结构。
- `code_find_symbol`：支持的语言忽略注释和字符串，区分定义和引用。
- `file_read` 的 `symbol` 参数：直接返回某个函数或类的完整内容。

### 第 4 阶段验收
- [x] 实测出问题的那个 C# 文件（多行签名 + `{` 另起一行）能识别出全部 4 个方法，起止行号正确
- [x] 每种首批语言都有单元测试样例（多行签名、`{` 另起一行、嵌套、表达式体、装饰器等写法），并对本机工作区的 1265 个真实源文件（C/C++/C#/JS/TS/TSX/Python/Rust/Vue）做压力测试：识别出 13,855 个声明，起止行号零异常，首个声明的定义零遗漏，平均每个文件 4ms，最慢 100ms。本机没有 Java/PHP 项目，这两种语言只有单元测试
- [x] 内存压力测试通过：连续解析 4 万次，进程私有内存稳定在约 18MB
- [x] exe 只依赖 KERNEL32 和 Windows 10/11 自带的 Universal CRT；cgo 版 exe 31.9MB
- [x] 弱模型实测（agy `gemini-4-carbon-low`，只给任务描述）：5 次工具调用完成 4 项任务。用 `code_outline` 列出 C# 类的全部方法和行号；用 `file_read` + `symbol` 只读出 `Login` 方法；用 `code_find_symbol` 找出 `Logout` 的 2 处真实调用及所在方法（注释和字符串里的出现被正确排除）；用 `symbol` 定位 TS 方法后用 `file_edit` 插入一行。只读操作没有改动任何文件
- 4.1 构建链结论：zig 0.17.1 作为 C 编译器，首次冷编译约 74 秒，有缓存时约 2 秒
- 实现时的调整：
  - tree-sitter 代码放在 `//go:build cgo` 文件中；没有 C 编译器时 Go 会自动关闭 cgo，所以 `go install` 仍然能用，只是非 Go 语言回退到启发式识别。完整版由 `build.ps1` 用 zig 构建，并通过 GitHub Releases 发布；`anvil_info.syntax_engine` 会显示当前使用的引擎
  - 不使用查询文件，而是直接按语法节点类型映射为声明类型，更直观也更好测
  - Vue 拆出 `<script>` 部分后交给 TS/JS 语法解析；Kotlin 没有官方 Go 绑定，暂时保留正则方案
  - `file_read` 新增 `symbol` 参数，可按 `ClassName.method` 或 Go 的 `Receiver.Method` 只读取某个声明

---

## 第 5 阶段：增值能力

| 工具 | 解决的问题 | 要点 |
|---|---|---|
| `build_diagnose` | AI 修编译错误时，要在几百行构建输出里找错误，非常费 token | 运行或解析 `go build/vet`、`tsc`、`eslint`、`cargo`、`dotnet build`、`mvn`、`pytest` 的输出，整理为 `{file, line, col, severity, message}`；错误在前；相同错误合并 |
| `env_inspect` | AI 在 Windows 上反复执行 `where`、`node -v`、`$env:PATH` | 一次返回 PATH（按条目拆开并标记不存在的目录）、各工具链版本、某个命令实际对应的可执行文件路径 |
| `encoding_tool` | 文件已经被改坏（编码或换行符）时需要修复 | 批量检测和转换编码、BOM、换行符；默认只预览 |
| `code_deps` | 改动前需要判断影响范围 | 某个文件 import 了谁、被谁 import（基于语法树） |
| `doc_extract` 扩展 | — | 支持 `.pptx`；PDF 可按页范围读取；Markdown 标题大纲 |
| `file_ops` | 见 1.5 | 删除默认移入回收站 |

### 第 5 阶段验收
- [x] `build_diagnose`：针对 go build/vet/test、tsc（两种格式）、eslint、dotnet/msbuild、rustc/cargo、javac/Maven、pytest、Python traceback、gcc/clang 的真实输出格式各有一个解析测试；另在 Windows 上实际运行 `go vet` 和 `go test`，验证能识别 Windows 特有的 `vet.exe:` 前缀和 `.\main.go` 路径（这两点都是实测时发现并修复的）
- [x] `env_inspect`：在本机实测，能找到 go 并给出版本号，不存在的工具列入 not_found，代理地址里的密码会被打码，能正确读取 ANSI 代码页
- [x] `file_ops`：覆盖建目录、复制目录、移入已存在的目录、改名、覆盖保护、禁止把目录复制进自身、禁止删除根目录、禁止越界、永久删除；真实的"移入回收站"测试需显式开启，已手动验证通过
- [x] `encoding_tool`：在 UTF-8 BOM、GBK、UTF-16 混合的目录中检测正确；转换默认只预览；GBK 转 UTF-8 BOM 逐字节正确；只改换行符；无法无损还原的文件拒绝转换
- [x] `code_deps`：TS/Vue（相对路径、`index` 文件、`@/` 别名、`require`）、Go（按包）、Python（相对和绝对导入）、C#（按命名空间，标为近似结果）
- [x] 弱模型实测（agy `gemini-4-carbon-low`，只给任务描述）：用 `build_diagnose` 找出 3 处编译错误，一次 `file_edit` 修好两处后复查通过；用 `env_inspect` 报告 go 和 node 的版本及路径；用 `encoding_tool` 先检测、再把 2 个 GBK 文件转成 UTF-8，原本就是 UTF-8 的文件没有改动；用 `file_ops` 把目录改名。全程没有调用 PowerShell。验收中发现模型第一次没传 cwd 时只看到 go vet 的原始报错，已为 `build_diagnose` 补上"基准目录只是猜测"的提示
- 实现时的调整：`build_diagnose` 放在 exec 模块里（要执行构建命令），和其他执行类工具一样默认关闭；`env_inspect` 只运行各工具的 `--version`，放在 winops 模块，默认开启

---

## 第 6 阶段：发布

- README（中英文）按 profile 重写，补上每个工具"替代谁"的对照表。
- 更新推荐的 Agent 指令片段（`AGENTS.md` / `CLAUDE.md` / `.cursorrules`），与新工具保持一致。
- `build.ps1` 产出带版本号的 exe 和 SHA256 校验文件；补上 CHANGELOG。
- 每个客户端（Claude Code、Codex、Cursor、Antigravity）实际接入一遍，确认工具都能被正确列出和调用。

### 第 6 阶段验收
- [x] README 中英文版：工具表注明每个工具"替代谁"，并标明执行类工具默认关闭（默认暴露 28 个，开启后 34 个）；补充 profile、三种安装方式、实测数据、开发目录结构和 cgo 测试方法
- [x] 推荐的 Agent 规则片段已覆盖全部工具
- [x] `build.ps1` 输出带版本号的 exe 和 SHA256；新增 `CHANGELOG.md`（v0.3.0 已发布，第 5 阶段记在 Unreleased 下）
- [x] 客户端接入（均按 README 中的配置写法）：
  - Claude Code：`claude mcp list` 显示已连接，本会话一直在使用这些工具
  - Codex：按 README 的 TOML 写法挂载，模型实际调用了 `anvil_info` 和 `code_outline`，结果正确
  - Cursor：按 README 的 `mcp.json` 写法，Cursor 终端 Agent 能启动服务并列出全部 34 个工具；让模型调用工具需要先登录 Cursor 账号（`agent login`），这一步需要用户本人操作
  - Antigravity（agy）：第 1 到第 5 阶段的弱模型验收都通过它完成

---

## 7. 测试与验收方法

1. **单元测试**：每个功能都要覆盖正常路径、边界情况，以及"现状"中列出的每一个问题（写成回归用例）。
2. **端到端测试**：扩展 `cmd/anvil-mcp/e2e_test.go`，通过 stdio 调用每一个新工具。
3. **真实 AI 场景验收**：每个阶段结束后，重新编译 exe，在客户端里重启 MCP 服务，然后：
   - 由 Claude 按该阶段的验收清单逐项调用工具实测；
   - 再派一个弱模型（Haiku）子代理，只给任务描述、不教它工具用法，让它完成该阶段的典型任务。记录它调用错了几次、有没有退回去用 PowerShell。**这个指标就是"弱模型也好用"的衡量标准。**
4. **体积和性能基线**：记录 exe 体积，以及 project_map、code_outline、fast_search 在大仓库（如 `gin-vue-admin`）上的耗时，后续阶段不允许明显退化。

---

## 执行顺序总览

| 阶段 | 内容 | 依赖 |
|---|---|---|
| 0 | 基础设施 + struct_patch 紧急修复 | — |
| 1 | file_read / file_edit / file_write / file_find | 0.2、0.4 |
| 2 | run_command / 后台进程管理 / 端口结束进程 | 0.4 |
| 3 | 现有工具打磨 | 0.3 |
| 4 | 语法树 | 4.1 的构建链验证结果 |
| 5 | 增值能力 | 2、4 |
| 6 | 发布 | 全部 |

第 2 阶段和第 3 阶段可以互换顺序或交替进行；4.1 的构建链验证可以和第 1 阶段并行，提前确定语法树方案。
