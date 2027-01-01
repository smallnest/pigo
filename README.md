# <img src="docs/icon.svg" width="34" alt="pigo icon"> pigo

[![CI](https://github.com/smallnest/pigo/actions/workflows/ci.yml/badge.svg)](https://github.com/smallnest/pigo/actions/workflows/ci.yml)
[![Release](https://github.com/smallnest/pigo/actions/workflows/release.yml/badge.svg)](https://github.com/smallnest/pigo/actions/workflows/release.yml)

使用 Go 复刻的 [pi](https://pi.dev) AI Agent —— 一个面向命令行的编码智能体，同时支持**无头（headless）脚本模式**与**交互式 REPL**。

pigo 可以读写文件、执行命令、检索代码、抓取网页，并借助大模型完成从"读懂需求"到"改好代码"的闭环。它兼容 OpenAI / Anthropic 等多种协议网关，支持会话续跑、项目信任、技能（Skills）、插件与包管理。

> 模块路径：`github.com/smallnest/pigo` · Go 1.27+

> 📖 配套电子书《用 Go 编写 pi Agent》：[write_pi_agent_in_go.pdf](https://github.com/smallnest/ebooks/blob/master/write_pi_agent_in_go.pdf)

![](docs/pigo-tui.png)

---

## 目录

- [特性一览](#特性一览)
- [架构总览](#架构总览)
- [安装与构建](#安装与构建)
- [快速开始](#快速开始)
- [命令行参数](#命令行参数)
- [模型与 Provider](#模型与-provider)
- [内置工具](#内置工具)
- [运行模式](#运行模式)
- [作为 SDK 嵌入](#作为-sdk-嵌入)
- [系统提示词组装](#系统提示词组装)
- [项目信任](#项目信任)
- [技能 Skills](#技能-skills)
- [提示词模板](#提示词模板)
- [插件](#插件)
- [Hooks](#hooks)
- [包管理](#包管理)
- [自更新](#自更新)
- [发布release](#发布release)
- [目录与环境变量](#目录与环境变量)
- [安全说明](#安全说明)

---

## 特性一览

- **两种模式**：无头 `-p` 一次性执行（适合脚本 / CI），或直接进入交互式 REPL。
- **多 Provider**：OpenRouter（默认）、本地 Ollama、NVIDIA NIM、Anthropic、任意 OpenAI 兼容端点。
- **内置工具集**：`read` / `write` / `edit` / `grep` / `find` / `bash`（支持 `run_in_background` 后台执行，配套 `bash_output` / `kill_bash`）/ `todo` / `webfetch`。
- **会话管理**：`--session-id` 可在启动前指定新会话 id（对标 Claude Code / Pi），`--resume` / `--continue` / `--name` / `--fork-session` 支持按 id、名称或路径续跑、交互式选择与分叉；TUI/REPL 内置 `/resume`、`/rename`、`/branch`、`/clear`，会话按项目归属并恢复模型与连接配置。
- **stream-json 输出**：逐行 JSON 事件，首个事件携带 `session_id`，便于调用方关联。
- **Shell 逃逸**：REPL / TUI 输入行以 `!` 开头即为本地 shell 命令（对标 Claude Code / Codex），剔除 `!` 后直接执行、输出原样打印，不经过 LLM、不进入上下文。
- **系统提示词分层组装**：base 指令 + 环境块 + `AGENTS.md`（general→specific）+ `--append-system-prompt`。
- **项目信任**：副作用工具（bash/write/edit）在未信任目录需确认，`--approve` 一次性授权。
- **工具级准入**：`--allowed-tools` / `--disallowed-tools` 划定工具边界（黑名单优先、子 Agent 继承、`--approve` 不可绕过）。
- **技能与插件**：`~/.agents/skills` 下的 `/slash` 命令、`~/.pigo/plugins` 下的外部插件。
- **提示词模板**：`~/.pigo/prompts`、项目 `.pigo/prompts`（受信任时）、config `prompts`、`--prompt-template` 下的可复用 `/name` 模板，支持 `$1`/`$@`/`${1:-default}`/`${@:N}` 等参数语法。
- **上下文自动压缩**：接近上下文窗口上限时自动摘要，亦可 `/compact` 手动触发。
- **包管理**：`pigo install npm:<pkg>` 安装 pi 生态的 extension / skill / prompt / theme。
- **自更新**：无参 `pigo update` 将 pigo 二进制升级到最新 GitHub Release；进入 TUI 时后台检查新版本并在横幅提示。

---

## 架构总览

pigo 的运行时分层架构：请求路径从用户经 CLI、Agent 循环、Provider 层直达 LLM 网关；工具路径从循环经工具执行器与信任闸门抵达本地环境；辅以会话存储与上下文压缩，并标注信任边界与外部网络边界。

![pigo 架构总览](book/images/fig1-1.svg)

> 更多分层图解（事件骨架、统一 Provider、工具批量执行、子 Agent 委派等）见配套电子书。

### Agent 两层循环

运行时的核心是 `internal/runtime/loop.go` 的两层循环：**内层** turn 循环反复「流式回复 → 停止原因分派 → 执行工具 → 回填」，直到某次助手消息不再发起工具调用；**外层**在内层收敛后消费 `GetFollowUpMessages`，有后续消息则重跑内层，否则结束。所有终止路径（自然结束 / error / aborted / 停止钩子 / 无后续消息）都汇于唯一出口 `finish()`。

![pigo Agent 两层循环](book/images/agent-loop-flowchart.svg)

> 交互式版本（含摘要卡片）见 [`docs/agent-loop-flowchart.html`](docs/agent-loop-flowchart.html)。

---

## 安装与构建

需要 Go 1.27 或更高版本。

```bash
# 克隆仓库
git clone https://github.com/smallnest/pigo.git
cd pigo

# 构建二进制（生成 ./pigo）
go build ./cmd/pigo

# 或安装到 $GOPATH/bin
go install ./cmd/pigo

# 也可以不构建，直接运行
go run ./cmd/pigo -p "1+1=?"
```

构建后可查看版本信息（版本号在正式发布时由 goreleaser 注入，源码构建显示 `dev`）：

```bash
pigo --version
# pigo dev (commit none, built unknown)
```

### 一键安装脚本（Linux / macOS）

`install.sh` 会自动检测操作系统 / 架构，从 GitHub Releases 下载最新的预编译二进制并安装到常用的 PATH 目录：

```bash
curl -fsSL https://raw.githubusercontent.com/smallnest/pigo/master/install.sh | sh
```

可用环境变量覆盖默认行为：

| 变量 | 说明 |
|------|------|
| `PIGO_VERSION` | 指定安装版本（形如 `v0.2.0`），默认取最新 release |
| `PIGO_INSTALL_DIR` | 安装目录，默认 `/usr/local/bin`（无写权限时回退到 `~/.local/bin`） |
| `GITHUB_TOKEN` | 可选，用于提高 GitHub API 速率限制 |

```bash
# 指定版本与安装目录
PIGO_VERSION=v0.2.0 PIGO_INSTALL_DIR="$HOME/bin" \
  curl -fsSL https://raw.githubusercontent.com/smallnest/pigo/master/install.sh | sh
```

> Windows 请从 Releases 页面下载 `.zip` 手动解压。

### 下载预编译二进制

[Releases](https://github.com/smallnest/pigo/releases) 页面提供 Linux / macOS / Windows 的 amd64 与 arm64 预编译包（由 goreleaser 构建）。下载对应平台的压缩包解压即可使用。

---

## 快速开始

```bash
# 1. 配置默认 Provider（OpenRouter）的 API Key
export OPENROUTER_API_KEY=sk-or-...

# 2. 无头模式跑一个 prompt，打印最终回答
pigo -p "读取 README 并用三句话总结"

# 3. 进入交互式 REPL（不带 -p 且 stdout 是终端时自动进入）
pigo

# 4. 用本地 Ollama 模型，无需联网
pigo -m ollama/qwen2.5-coder -u http://localhost:11434/v1 -p "解释 main.go 做了什么"
```

---

## 命令行参数

| 长参数 | 短参数 | 默认值 | 说明 |
|--------|--------|--------|------|
| `--print` | `-p` | `""` | 无头打印模式的 prompt（也可用位置参数传入） |
| `--model` | `-m` | `openrouter/free` | 使用的模型 id |
| `--base-url` | `-u` | `""` | 覆盖 Provider 的 base URL（如本地 Ollama） |
| `--api-key` | `-k` | `""` | 指定 Provider 的 API Key（覆盖 env/config，否则读 `<PROVIDER>_API_KEY`） |
| `--protocol` | `-P` | `""` | 强制线路协议：`openai` \| `anthropic`（默认由 model id 推断） |
| `--output-format` | `-o` | `text` | 输出格式：`text` \| `stream-json` |
| `--no-tools` | `-n` | `false` | 禁用内置文件/shell 工具（同时跳过插件发现） |
| `--allowed-tools` | | `nil` | 工具白名单：只把这些工具交给模型；可重复、可逗号分隔、大小写不敏感；为空表示不限制 |
| `--disallowed-tools` | | `nil` | 工具黑名单：从模型的工具集中移除这些工具；同名冲突时**优先于** `--allowed-tools` |
| `--list-sessions` | `-l` | `false` | 列出已存储的会话并退出 |
| `--session-id` | | `""` | 为新会话指定 id（与 Claude Code / Pi 一致；不能和 `--resume` / `--continue` / `--fork-session` 同用） |
| `--resume` | `-r` | `""` | 续跑指定 id、名称或 JSONL 路径的会话；不带参数时列出当前项目会话供交互选择 |
| `--continue` | `-c` | `false` | 续跑当前项目最近更新的会话 |
| `--name` | | `""` | 命名当前会话（之后可用 `--resume <name>` 续跑） |
| `--fork-session` | | `false` | 配合 `--resume` / `--continue`：复制为新会话 id，原会话保持不变 |
| `--approve` | `-a` | `false` | 为本次运行信任工作目录：跳过首次信任提示，副作用工具免逐次确认 |
| `--no-skills` | | `false` | 禁用技能发现（不加载 `~/.agents/skills` 为 `/skill-name` 命令） |
| `--no-prompt-templates` | | `false` | 禁用提示词模板发现（不加载 `~/.pigo/{commands,prompts}`、`.pigo/prompts`、config `prompts`、`--prompt-template`）；内置斜杠命令不受影响 |
| `--prompt-template` | | `nil` | 从文件或目录（非递归）加载提示词模板；可重复（对标 pi `--prompt-template`） |
| `--system-prompt` | | `""` | 用自定义系统提示词替换默认的 coding-assistant 提示词 |
| `--append-system-prompt` | | `nil` | 向系统提示词末尾追加文本或文件内容；可重复 |
| `--version` | `-v` | `false` | 打印版本信息并退出 |

> `--subagent-rpc` 为内部参数（进程隔离子 Agent 的 JSON-RPC 服务端），不用于直接调用。

**使用例子：**

```bash
# 位置参数等价于 -p
pigo "把 utils.go 里的 getUserName 重命名为 getUsername"

# 指定模型
pigo -m anthropic/claude-3.5-sonnet -p "审查 foo.go 的并发安全性"

# 自定义系统提示词（替换默认）
pigo --system-prompt "你是一个只用中文回答的 Go 专家" -p "什么是 goroutine 泄漏"

# 追加系统提示词：可多次，值为文件路径则读取文件内容，否则作字面文本
pigo --append-system-prompt ./CONVENTIONS.md \
     --append-system-prompt "回答尽量简洁" \
     -p "为这个包补充单元测试"

# 一次性授权工作目录，让 bash/write/edit 免逐次确认
pigo -a -p "运行 go test ./... 并修复失败的用例"
```

---

## 模型与 Provider

模型 id 通过启发式规则映射到具体 Provider（`--protocol` 显式指定时优先级最高）：

1. **`--protocol`** 显式选择 → `openai`（需配合 `--base-url`）或 `anthropic`（默认公有 Anthropic API）。
2. **裸 Provider 名** → 视为该 Provider 的默认模型（取预置目录中该 Provider 的第一个预置 id，如 `zai` → `glm-4.7`、`deepseek` → `deepseek-v4-flash`）。`/model zai`、`pigo --model zai`、config.toml 的 `model = "zai"` 三种写法等价。
3. **预置目录命中** → 使用预置声明的 Provider（REPL 中可用 `/models` 查看、`/model <id>` 切换）。
4. **`ollama/` 前缀** 或 base URL 含 `11434` → 本地 Ollama。
5. **`nvidia/` 前缀** → NVIDIA NIM。
6. **按模型名推断** → 未设 `--provider`/`--protocol`/`--base-url` 时，从模型名的知名前缀推断其第一方内置 Provider（如 `-m claude-opus-4-8` 直连 Anthropic，无需再写 `--provider`）。
7. **其余** → OpenRouter（默认）。例外：裸 id 恰是内置 Provider 名但该 Provider 没有预置模型（如特殊认证网关）时，直接报错说明原因，而不是静默发往 OpenRouter。

> **优先级**：显式 flag（`--provider` > `--protocol`）> 预置目录 > `ollama/`/`nvidia/` 前缀 > 模型名推断 > OpenRouter 默认。显式 `--provider` 始终胜出；给了 `--base-url` 会被视为自定义端点信号，跳过第 6 步推断。

**凭证引用**：config.toml 可以只写凭据的**名字**而非明文——`credential = "deepseek-main"`，真实 key 存放在 `~/.pigo/.credentials.yaml`（权限应为 0600）：

```yaml
deepseek-main: sk-xxx
```

解析优先级：`--api-key` > config `api_key` > config `credential` 引用 > 环境变量。子进程（进程隔离子 Agent）默认继承**已清洗**的环境：凭证形态的变量（`*_API_KEY`/`*_TOKEN`/`*_SECRET` 等）与 `PIGO_*` 内部变量不会传给子进程。

**默认模型**：在 `~/.config/pigo/config.toml` 写 `model = "zai"`（裸 Provider 名，取其默认模型）或具体 id 如 `model = "glm-4.7"`，启动即生效；命令行 `--model` 仍可临时覆盖。对应 Provider 的 API Key 环境变量需提前设好（如智谱 `ZAI_API_KEY`、DeepSeek `DEEPSEEK_API_KEY`）。缺 Key 的报错会指明应设置的环境变量名。

**命名 Connection 配置**：推荐把每家厂商的模型、endpoint、协议、凭证和模型能力放在同一个 connection 下。connection 名称可用于顶层 `connection` 或 `--connection`。连接字段优先于顶层配置，命令行参数优先级最高：

```toml
connection = "company-gateway"

[connections.deepseek-main]
provider = "deepseek"
model = "deepseek-chat"
api_key_env = "DEEPSEEK_API_KEY"

[connections.company-gateway]
provider = "openai-chat"
model = "internal-coder"
base_url = "https://llm.example.com/v1"
protocol = "openai"
api_key_env = "COMPANY_LLM_API_KEY"

[connections.company-gateway.models.internal-coder]
context_window = 128000
max_output_tokens = 16384
reasoning_effort = "high"
service_tier = "default"
```

内置 provider 直接使用注册表里的默认 endpoint 和协议。自定义 connection 适用于 OpenAI 或 Anthropic 兼容网关，只需填写 `provider`、`model`、`base_url`、`protocol` 和 `api_key_env`。也可以用 `api_key` 或 `credential`，其中 `credential` 仍引用 `~/.pigo/.credentials.yaml`，避免把密钥写入配置文件。旧版 `[providers.<name>]` 仍兼容，并会自动映射为同名 connection。

连接管理命令会复用运行时的连接解析逻辑：

```text
pigo provider list
pigo provider status
pigo provider models company-gateway
pigo provider check company-gateway
```

`status` 只显示凭证是否已配置，不输出密钥。`models` 使用连接的模型发现接口，`check` 验证连接的模型端点是否可访问。

### 初始化与配置诊断

首次使用可以运行引导式初始化：

```bash
pigo init
pigo init --provider deepseek --model deepseek-chat
pigo init --provider custom --protocol openai --base-url https://llm.example.com/v1 --model internal-coder
```

`pigo init` 生成推荐的 `[connections.<name>]` 配置，默认保存 `api_key_env`，不会把 API key 写入配置文件。覆盖已有配置前会创建 `.bak` 备份，也可以使用 `--force` 跳过覆盖确认。

检查配置可以运行：

```bash
pigo doctor
pigo doctor --fix
```

`pigo doctor` 默认只读，检查 TOML、文件权限、连接、provider、协议、模型元数据和记忆相关参数。`--fix` 只修复可以确定判断的问题，并在重写配置前创建备份。损坏的 TOML、未知 provider、未知配置字段和缺失凭证需要人工处理。

自动会话 recap 默认开启：会话至少完成一轮、且该轮结束后静置超过防抖时长，pigo 会在后台生成 recap 并直接打印一行，无需终端失焦。可用 `~/.config/pigo/config.toml` 调整静置防抖时长（`idle_seconds`，默认 60 秒），或整体关闭自动 recap：

```toml
[recap]
enabled = false
idle_seconds = 60
```

`idle_seconds` 只控制「一轮结束后静置多久才发请求」，不影响生成速度；`enabled = false` 只关闭自动 recap。手动 `/recap` 始终可用。

TUI 底部状态栏默认使用内置 powerline 样式；也可以配置外部命令（与 Claude Code `statusLine` 的 stdin JSON 协议兼容），例如使用 `pigo-statusline`：

```toml
[status_line]
type = "command"
command = "~/.local/bin/pigo-statusline"
```

pigo 会把模型、工作目录、上下文用量、thinking/effort、session id、transcript path、session 时长和改动行数等 JSON 从 stdin 传给命令，并把 stdout 的输出（最多 6 行）作为底栏显示。默认每 2 秒刷新一次，一次调用最多等待 5 秒；可用 `refresh_ms` / `timeout_ms` 覆盖。未配置或命令执行失败时回退到内置状态栏。

为兼容 `claude-powerline` 等按 Claude Code 格式读取 transcript 的 statusline 命令，pigo 还会把当前会话镜像为 Claude JSONL 格式到 `$PIGO_HOME/statusline-claude/projects/pigo/<session-id>.jsonl`；未设置 `CLAUDE_CONFIG_DIR` 时会把该镜像目录传给外部命令。

TUI 可以在每轮回复完成后，结合当前上下文预测下一条用户提示词并预填到输入框中。该功能默认关闭，可在 `~/.config/pigo/config.toml` 开启：

```toml
predict_prompt = true
```

预测在后台独立请求中完成，不会修改会话历史；如果输入框已有内容、或者用户已经开始输入，则不会覆盖。也可以在 `/config` 中即时开关 `Predict next prompt`。

预测还会读取历史记忆来模仿使用者本人的说话风格：一方面从持久记忆库里取出与当前话题相关的 `user` / `feedback` 条目（这些条目往往记录了使用者明确的表达偏好），另一方面从同一项目的最近若干个历史会话里摘取使用者自己写过的提示词。两部分样本会去重、截断并按字符预算拼成 `<user_style>` 块交给模型，只约束“怎么说”（语言、措辞、详略、标点、语气），不改变“预测什么”。记忆库或会话库不可用、读取失败时自动降级为不带风格提示的普通预测；这次读取也不会更新记忆的召回统计。

**按模型名推断的前缀对照**（仅推断能唯一确定 Provider 的前缀；`llama-*`、`qwq-*`、`gemma-*`、`mixtral-*` 等被多家网关服务的家族，以及形如 `provider/model` 的 routed id，不推断，回落到 OpenRouter 默认）：

| 模型名前缀 | 推断的 Provider |
|-----------|-----------------|
| `claude-*` / `fable-*` | anthropic |
| `gpt-*` / `o1-*` / `o3-*` / `o4-*` | openai |
| `gemini-*` | google |
| `deepseek-*` | deepseek |
| `glm-*` | zai |
| `kimi-*` / `moonshot-*` | moonshotai |
| `qwen-*` | dashscope |
| `ernie-*` | qianfan |
| `doubao-*` | volcengine |
| `grok-*` | xai |
| `mistral-*` / `codestral-*` / `devstral-*` | mistral |
| `hunyuan-*` | hunyuan |
| `minimax-*` | minimax |
| `mimo-*` | xiaomi |

匹配大小写不敏感。推断命中后走与显式 `--provider` 相同的解析路径，使用该 Provider 的默认 base URL、协议与 `<PROVIDER>_API_KEY` 环境变量。


| Provider | 线路格式 | 默认 base URL | API Key 环境变量 |
|----------|----------|---------------|------------------|
| OpenRouter（默认） | OpenAI Chat Completions | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` |
| Ollama（本地） | OpenAI 兼容 | `http://localhost:11434/v1` | 无需（本地） |
| NVIDIA NIM | OpenAI 兼容 | `https://integrate.api.nvidia.com/v1` | `NVIDIA_API_KEY` / `NVIDIA_NIM_API_KEY` |
| OpenAI 兼容 | OpenAI Chat Completions | 需自行提供 `--base-url` | `OPENAI_API_KEY` |
| Anthropic | Anthropic Messages | `https://api.anthropic.com/v1` | `ANTHROPIC_API_KEY` / `CLAUDE_API_KEY` |

Key 解析顺序：OAuth token → `--api-key` → 环境变量 → 配置文件。其他 Provider（google/deepseek/xai/groq/mistral 等）遵循 `<PROVIDER>_API_KEY` 约定。

完整的内置 provider 列表可通过 `pigo --help` 查看。配置中使用 `[connections.<name>]` 可以为同一台机器保存多个厂商或同一厂商的多个 endpoint，切换时只需要修改 `connection` 或传入 `--connection <name>`。`[providers.<name>]` 继续作为兼容格式。

**使用例子：**

```bash
# 默认 OpenRouter
export OPENROUTER_API_KEY=sk-or-...
pigo -p "写一个快排"

# 任意 OpenAI 兼容端点，强制 openai 协议
pigo -P openai -u https://my-gateway.example.com/v1 -m my-model -k $MY_KEY -p "..."

# 公有 Anthropic API
export ANTHROPIC_API_KEY=sk-ant-...
pigo -P anthropic -m claude-3-5-sonnet-20241022 -p "..."
```

---

## 内置工具

工具集根植于当前工作目录，`--no-tools` 可整体禁用，`--allowed-tools` / `--disallowed-tools` 可做工具级准入（见下方[工具级准入](#工具级准入)）。

| 工具 | 说明 |
|------|------|
| `read` | 按路径读取文本文件，支持行 offset/limit，输出带行号，超大文件截断 |
| `write` | 创建或覆盖文件，按需创建父目录 |
| `edit` | 精确字符串替换（`old_string` 需唯一，除非 `replace_all`），返回 diff |
| `grep` | 正则检索文件内容，支持 glob 过滤，跳过 `.gitignore` 路径；系统有 `rg` 时优先使用 ripgrep，失败自动回退内置实现 |
| `find` | 按文件名 glob 查找文件，跳过 `.gitignore` 路径 |
| `bash` | 执行 shell 命令，流式 stdout/stderr，支持超时与取消；`run_in_background` 可转入后台 |
| `bash_output` | 读取后台 bash 任务的增量输出 |
| `kill_bash` | 终止后台 bash 任务 |
| `todo` | 记录/更新结构化任务清单，每次提交整份列表（pending/in_progress/completed） |
| `webfetch` | 抓取 URL 并转为精简 Markdown 正文，HTTP 自动升级 HTTPS |
| `websearch` | 联网搜索并返回标题/URL/摘要，按凭证自动选后端（`TAVILY_API_KEY`→Tavily，`BRAVE_API_KEY`→Brave，否则回落无 key 的 DuckDuckGo），支持 `allowed_domains`/`blocked_domains` 过滤 |
| `memory_search` | 检索持久化记忆（`memory.enabled = false` 或 `--no-tools` 时不注册） |
| `task` | 派发通用子 Agent，子 Agent 继承父级工具边界且不能再次派发 |

> `bash` / `write` / `edit` 属于"副作用工具"，在未信任目录下需确认（见[项目信任](#项目信任)）。

### 工具级准入

`--no-tools` 是全有或全无，`--allowed-tools` / `--disallowed-tools` 提供中间态：

```bash
# 只准读：白名单
pigo --allowed-tools read,grep -p "这个仓库的架构是什么"

# 什么都行，就是别碰 shell：黑名单
pigo --disallowed-tools bash,bash_output,kill_bash -p "帮我改下 README"

# 大小写不敏感，Claude Code 的写法直接可用
pigo --allowed-tools Read,Grep -p "..."

# 也可重复传参
pigo --allowed-tools read --allowed-tools grep -p "..."
```

语义要点：

- **黑名单优先。** 同一工具同时出现在两侧时被移除（fail-closed）。
- **白名单是硬边界，`--approve` 不能绕过。** 过滤发生在工具注册层，早于副作用确认门，所以边界外的工具从未被宣传给模型、也无法被调用。`--approve` 只免掉逐次确认，不放行边界外工具。
- **子 Agent 继承边界。** `task` 派发的子 Agent 同样受约束，否则"让子 Agent 去跑 bash"就是一条现成的逃逸路径。
- **拼错立即报错。** 未知工具名会打印全部可用名并以退出码 2 终止，绝不静默忽略——静默忽略会让你以为限制住了而其实没有。（注：`--no-tools` 已禁用全部工具，此时工具策略不生效也不校验，pigo 会打印一行提示。）
- **暂不支持参数级匹配。** `Bash(git log:*)`、`Read(src/**)` 这类 Claude Code 语法本期不支持，写成该形式会被当作未知工具名报错。
- 屏蔽 `read` 时系统提示不再注入 `<available_skills>`，因为模型需要 `read` 才能加载技能正文。

也可在 `config.toml` 中声明默认边界。命令行传入时**按 flag 整体替换**对应的文件值（而非合并）：`--allowed-tools` 覆盖 `allowed_tools`、`--disallowed-tools` 覆盖 `disallowed_tools`，彼此独立。因此 CLI `--allowed-tools` 能放宽文件里 `allowed_tools` 收窄的范围；但由于两个列表相互独立且**黑名单始终优先**，文件级 `disallowed_tools` 不会被 CLI `--allowed-tools` 解除——要重新放行被文件拉黑的工具，需在命令行覆盖 `--disallowed-tools`。

```toml
allowed_tools = ["read", "grep"]
disallowed_tools = ["bash"]
```

---

## 运行模式

```bash
# 无头打印模式：只输出最终回答文本
pigo -p "总结这个仓库的架构"

# stream-json：逐行 JSON 事件，首个事件带 session_id
pigo -p "列出所有 Go 文件" --output-format stream-json

# 交互式 REPL：不带 -p 且 stdout 为终端时进入
pigo

# 会话管理
pigo --list-sessions                     # 列出所有项目的会话
pigo --resume                            # 列出当前项目会话并交互选择
pigo --resume 20260720-1530-abcd         # 按 id 续跑（无头/REPL 均可）
pigo --resume auth-refactor              # 按名称续跑（先查当前项目）
pigo --resume ~/backup/session.jsonl     # 导入并续跑指定的 JSONL 文件
pigo --continue                          # 续跑当前项目最近更新的会话
pigo --name bugfix-123 -p "修复登录问题"   # 创建时命名会话
pigo --resume bugfix-123 --fork-session  # 从已有会话分叉出新会话
```

### Shell 逃逸（`!`）

在 REPL / TUI 的输入行里，以 `!` 开头的一行不会发给模型，而是剔除开头的 `!` 后直接在当前工作目录里用你的 shell 执行，输出原样打印到终端：

```text
pigo(gpt-5)> !git status --short
! git status --short
 M internal/cli/repl/repl.go
```

- 对标 Claude Code / Codex 的 `!` 快捷键：命令在这台机器上运行，**不经过 LLM**，输出也不会写进会话（既不持久化，也不进入上下文）。
- REPL 里命令的 stdout/stderr 实时流式打印；非零退出码会补一行 `(exit N)`。
- TUI 里命令在后台执行，完成后把输出作为一条系统块追加到 transcript，不会卡住界面。
- 执行期间按 `Ctrl-C`（REPL）会通过进程组结束整条命令。命令运行时（TUI）暂停接受新的输入，避免输出交错。
- 只输入一个 `!` 会打印用法提示。

### 独立验收与 CI（`pigo verify`）

在已有提交的可信 Git 项目中运行，默认无需模型、API Key 或会话。`-C` 指定项目目录。默认运行项目配置中的全部常规检查，未配置时根据项目清单和测试文件自动识别。`--base` 只筛选与指定提交相比发生变化的路径，包含本地已暂存、未暂存和未跟踪的修改。默认只执行当前版本的测试。需要复现修复前的失败时使用 `--regression` 或下文的 `fix:` 绑定。要比较同一任务前后的实际结果，请在会话里使用 `/verify --diff`。

```bash
pigo verify
pigo verify --deep --timeout 5m
pigo verify --base origin/main --strict --json
```

在启动目录创建 `.pigo/verify.toml` 即可接入其他语言或业务测试。下面的例子验证项目是否提供许可证文件，可直接在有 `sh` 的项目中试用。

```toml
version = 1

[[checks]]
name = "许可证"
command = ["sh", "-c", "if test -s LICENSE; then echo 'ok 1 - license'; else echo 'not ok 1 - license'; fi"]
report = "tap"
paths = ["LICENSE", "src/**"]
timeout_seconds = 10
```

- `command` 使用参数数组，默认不经过 shell。`dir` 默认为 `.`，只能指向项目内的目录。`deep = true` 表示只在深度模式运行。总时限默认 2 分钟，`timeout_seconds` 可以收紧单项时限。
- `paths` 相对启动目录，`*` 匹配单层，`**` 可跨零层或多层。省略时匹配所有改动。`--base`、`/verify` 和自动验收选择所有命中项，未匹配的源码仍使用内置检查。修改配置会选中全部适用项。无 `--base` 的全量模式以配置为准，请把需要的常规测试也列入配置。
- `report` 可选 `tap`（扁平 TAP）、`junit`（标准输出中的 XML，或 Maven、Gradle 标准目录新生成的 JUnit XML）、`json`（标准输出形如 `{"tests":[{"name":"license","status":"passed"}]}`）。JSON 用例名须唯一，状态为 `passed`、`failed`、`skipped`。诊断日志写到标准错误。测试失败或非零退出会影响结论，空报告、跳过和无法解析的成功输出无法证明通过。
- 首次使用和配置变化后，先检查配置及其调用的脚本。在已信任的项目运行 `pigo verify --trust-config` 保存这份配置的授权并验收，`/verify` 和自动验收也会读取授权。授权只绑定目录和 TOML 内容，不包含被调用的脚本或依赖。`--approve` 仅在本次调用中信任项目和配置。请勿对不可信的外部 PR 直接使用它。工作树不提供主机或网络沙箱。

在隔离且代码可信的 CI 环境中，可用 `pigo verify --approve --strict --json`。`--json` 输出版本 1 的单个对象，含 `verdict`、`passed`、`base_commit`、`candidate`、`checks` 和可选的 `gaps`。每项证据包含命令、相对目录、状态和可用的测试明细。避免在命令参数或用例名称中放入秘密。退出码 `0` 表示没有阻断项，`1` 表示验收失败，`2` 表示参数、授权、配置或整体运行错误。**非严格模式下 `unknown` 也可能返回 0，CI 建议始终启用 `--strict`。**

### 交互式验收（`/verify`）

在受信任且已有提交的 Git 仓库或项目子目录启动 Pigo，保留内置 `bash` 工具。让 Agent 完成一次代码修改后，在 TUI 或 REPL 里输入以下命令。手动验收只返回报告，不会自动修复。只有显式指定 `--agent` 才会请求验收模型。

| 命令 | 检查范围 |
|---|---|
| `/verify` | 按最近一次代码任务的改动文件就近查找项目，分别运行检查。一个模块失败后继续检查其他模块。 |
| `/verify --deep` | 按项目增加竞态检测、类型检查或更全面的测试，详见下表。 |
| `/verify --deep --agent reviewer` | 通过用户配置里的 `reviewer` 连接寻找遗漏场景，运行临时测试。 |
| `/verify --diff` | 比较任务开始时的工作区和当前候选，包括当时已有的未提交修改。按测试名称显示结果变化。 |
| `/verify --last` | 只读查看当前会话最近的验收报告，文件或检查环境变化时标记 `STALE`。 |
| `/verify --status` | 查看会话自动验收是否开启、默认检查级别、是否按风险和项目经验调整检查，以及权限或计划模式是否阻止执行。 |

#### 开启交付前自动验收

自动验收默认关闭。只想在当前会话试用，可以在终端运行 `pigo --review`。要长期启用，在 `~/.config/pigo/config.toml` 中添加下面这段。设置过 `XDG_CONFIG_HOME` 时，文件位于 `$XDG_CONFIG_HOME/pigo/config.toml`。已有 `[review]` 就在原段内修改。

```toml
[review]
enabled = true
level = "standard"
adaptive = true
learn = true
```

- 只设 `enabled = true` 就能让 Pigo 在代码任务和 `/goal` 交付前验收。纯问答和只读规划不会自动执行测试。
- `level` 可选 `minimal`、`standard`（默认）或 `thorough`。使用 `standard` 时，`adaptive = true` 允许按风险加深本地检查。`learn = true` 还会记录并参考本项目同类任务的结果，需要同时开启 `adaptive`。在会话里输入 `/auto history` 查看记录。
- 想每次都做深度检查，把 `level` 改为 `"thorough"`。若还要让独立模型补充测试场景，参见[独立验收 Agent](#独立验收-agentv23)。

保存并重新启动 Pigo。在会话里输入 `/verify --status` 或“查看自动验收配置”。以上面的配置为例，第一行会显示四个设置。

```text
[review] enabled=true level=standard adaptive=true learn=true
```

若另有暂停或权限提示，请退出只读规划模式，确认项目可信且允许内置 `bash`。手动斜杠命令和下表的中文指令无需开启自动验收。比较多个候选、导出补丁、回放历史和恢复检查点都需要单独发起。

### 直接说出要检查的行为

在 TUI 或 REPL 中，可以把具体的输入和期望结果写进修复需求。例如在有常规测试的商城项目里输入一句话。

```text
修复负数价格，Price(-2) 应该返回 0，Price(1) 仍然返回 1。
```

Pigo 在任务开始时记下这两个例子。开启自动验收后，交付前会在临时工作树分别检查新旧代码。未开启时，可在修改完成后输入 `/verify`。报告逐项列出结果。第一个例子若从失败变成通过，可以作为复现和修复的证据。“仍然”要求两次都通过。即使常规测试全绿，第二个例子失败也会阻止验收通过。

目前每次最多运行四个例子。支持修改文件中可唯一定位的 Go、Python、JavaScript 或 TypeScript 顶层函数，示例使用单个整数参数和整数返回值。用逗号、分号、句号或换行分隔例子。目标不明确、超出数量限制或执行结果不完整时，相关检查会列为未知。请只对可信且无外部副作用的函数使用。复杂场景可继续指定具名测试或行为契约。

以下独立指令会直接调用本地检查，报告会显示对应的斜杠命令。普通问句和未识别的表达仍走原有对话流程。

| 在对话框里说 | Pigo 的操作 |
|---|---|
| 帮我验收刚才的改动 | `/verify` |
| 对比修改前后的测试结果 | `/verify --diff` |
| 查看上次验收报告 | `/verify --last` |
| 查看自动验收配置 | `/verify --status` |
| 预览本次验收计划 | `/auto plan`，查看当前改动的计划 |
| 查看验收历史 | `/auto history` |
| 比较 main 和 feature/shop 这两个分支 | `/behavior diff main feature/shop` |
| 帮我比较 fix 和 free，用 cases.json 验收，挑出更好的实现 | `/behavior compete`，以两个分支唯一的共同合并基准出题 |
| 分析哪些改动修复了问题 | `/cause analyze` |
| 把 base 到 fix 的改动精简成 small.patch，用 cases.json 验收 | `/cause minimize base fix --contract cases.json --out small.patch` |
| 回放最近 30 组历史改动 | `/bench --count 30`，最多选取 30 组符合条件的 Go 提交 |
| 验收任务 修复负数价格，文件是 price.go，保存检查点 price | `/auto run 修复负数价格 --file price.go --checkpoint price` |
| 从检查点 price 继续修复负数价格，文件是 price.go | `/auto resume 修复负数价格 --file price.go --checkpoint price` |

若两个版本有直接祖先关系，可明确说“以 base 为基准，比较 fix 和 free，挑出更好的实现”。比较不会合并分支、写入补丁或选取新模型。无法确定唯一胜者时保留比较结果。

也可以说“把这次修复精简成 small.patch”，检查当前工作区相对 HEAD 的改动。精简成功后只新建补丁，已有同名文件会报错。回放数量可指定 1 到 100。恢复时要沿用原任务、文件、检查点和代码状态。若保存时还指定了候选、契约等参数，请用带原参数的 `/auto resume`。

**换个说法试试**。精简补丁、历史回放、恢复检查点这三项还支持以“验收助手，”开头的单独请求。例如“验收助手，把最近的 12 组历史改动再跑一遍”。本地能识别时直接执行。需要模型协助时，只把本次指令发给当前模型一次，不附带源码、聊天记录或工具，限时 15 秒，最多 256 个输出 token。模型只提取操作和参数，Pigo 在本地核对原文，按原有项目权限执行并回显命令。识别失败或参数不符时停止。普通聊天不会触发这次额外调用。

### 在会话里比较改法和导出补丁

平时修 bug 可以直接提需求。开启自动验收后，Pigo 会在交付前检查改动。想单独比较几份代码，可以在 TUI 或 REPL 中输入下面的斜杠命令。单独输入命令名查看用法。结果显示在会话里，不会覆盖 `/verify --last` 的报告。

| 我想做什么 | 在会话里输入 |
|---|---|
| 预览检查计划，不执行项目测试或调用模型 | `/auto plan 修复负数价格 --file price.go` |
| 检验工作区相对 HEAD 的改动，保存检查点 | `/auto run 修复负数价格 --file price.go --checkpoint price` |
| 按同一组输入恢复并重新检查 | `/auto resume 修复负数价格 --file price.go --checkpoint price` |
| 查看当前项目的验收记录 | `/auto history` |
| 比较两个提交，定位或缩小回归 | `/behavior diff base free`，也支持 `distinguish`、`bisect` 和 `shrink` |
| 用相同的题比较不同改法 | `/behavior compete base fix free --contract cases.json` |
| 分析哪些修改起作用，或导出精简补丁 | `/cause analyze base fix`、`/cause minimize base fix --out small.patch` |
| 回放 Go 项目的历史提交 | `/bench --count 5` |

例如，已把原版和两种改法分别标为 Git 标签 `base`、`fix`、`free`，且已备好行为契约 `cases.json`。要一次完成比较、精简和复测，在会话里输入一行。

```text
/auto run 修复负数价格 --base base --candidate fix --candidate free --contract cases.json --out repair.patch
```

任务描述也可写为 `--task '修复负数价格'`。没有唯一胜者时停止，成功时新建补丁，保留工作区原样。只在确认要删除当前项目的经验记录时使用 `/auto history --clear`。

这些命令使用会话启动目录，路径写相对路径，不接受 `-C`。执行前须信任项目并允许内置 bash 工具，`--approve` 不能绕过会话权限。只读计划模式可查看 `/verify --last`、`/verify --status`、`/auto plan` 和 `/auto history`。使用生成候选功能需明确指定连接和 `--allow-generated`，会向该连接发送所选源码。CI、离线报告处理和契约管理仍可用下文的终端子命令。

#### 各类项目的验收范围

识别范围限于启动目录及其子目录。例如同时改动 `web/src/page.ts` 和 `api/value.py`，报告会分别列出 `node@web` 和 `python@api` 的命令与结果。未改动的模块和下游依赖不会自动全量回归。

| 项目 | 常规检查 | 深度检查 |
|---|---|---|
| Go | 受影响包的构建、测试及测试弱化分析 | 追加 `go test -race` |
| Python | 识别 pytest 配置或依赖声明，否则用 unittest 发现测试 | 编译检查、开发模式及警告转错误 |
| JavaScript / TypeScript | 用 npm、pnpm、Yarn 或 Bun 执行 test 脚本，缺省尝试 Node 内置测试 | 追加项目已有的 typecheck、lint、build 脚本 |
| Java / Kotlin | Maven 或 Gradle 的 test，读取 JUnit XML | Maven verify 或 Gradle check |
| Rust | `cargo test --offline` | 增加所有目标和特性 |
| 其他常见源码 | 找不到专用项目清单时尝试已有的 `make test`，建议输出 TAP | 同常规检查 |

请先准备本机工具链和依赖。Node 验收复制已安装的 `node_modules`，Python 优先使用项目的 `.venv/bin/python`。Maven、Gradle 和 Cargo 使用离线参数，包装脚本和项目代码仍可能访问网络。验收只识别部分测试输出，包括 unittest、pytest、TAP、Node 内置测试、Cargo 和标准目录中的 JUnit XML。Jest 和 Vitest 的全数通过摘要可用于普通验收，缺少具名结果时 `--diff` 会提示无法逐项对比。命令返回 0 但无法识别测试结果时报告 `unknown`。历史报告无法感知所有外部依赖变化，环境更新后请重跑。更多示例见[验收与架构说明](docs/pigo-2077.html)。

#### 验收契约和反例验证（V2.2）

在任务或已批准的计划中写明验收条件。会话开始执行时，Pigo 把条件、项目配置摘要和工作区基线绑定。自动修复和同进程内恢复同一 `/goal` 时沿用这份契约。修改 `.pigo/verify.toml` 后需要审查配置并开启新任务，避免新配置悄悄替换旧要求。

```text
修复取消订单后重复归还库存的问题
- [ ] 重复取消只恢复一次 => fix:TestCancelTwice
- [ ] 正常下单仍扣减库存 => TestPlaceOrder
- [ ] 人工核对取消后的提示文案
```

`=>` 右侧是测试名称。`fix:` 要求同一用例在基线上失败、在当前候选上通过。普通绑定只要求当前候选通过。也可在 `[[checks]]` 下写 `requirements = ["取整只发生一次 => fix:round_once"]`，只在该检查选中时生效。用例名称重复时可指定报告里的完整路径。

```bash
# 对指定测试验证修复，其他检查照常执行
pigo verify --base origin/main --strict --json \
  --require '重复取消只恢复一次 => fix:TestCancelTwice' \
  --require '正常下单仍扣减库存 => TestPlaceOrder'

# 自动寻找至少一条先失败、后通过的具名用例
pigo verify --regression --base HEAD --strict
```

`--require` 可以重复。`--regression` 将命令行指定的测试都作为修复项，没有指定用例时自动寻找反例。独立命令的基线默认是 HEAD，`--base` 可指定其他提交。会话内则保留任务开始时已有的未提交改动。两侧分别在临时工作树运行，新增或仅在末尾追加的常规 Go、Python、JS/TS、Java/Kotlin 测试文件及 Rust 集成测试会按相同内容放入基线副本。覆盖已有测试、改动测试入口、编译失败或只有汇总数字时，无法据此确认修复。基线代码和测试脚本也必须可信。

解析采用本地规则，支持 Markdown 待办、验收标准列表、常见的“确保”“必须”约束和 `TestXxx`、`test_xxx` 等测试名。以“修复”或 `fix` 开头的任务会自动要求反例。若没有明确绑定，`inferred` 只说明发现了一个从失败变为通过的用例，不能证明它与业务需求必然相关。关键条件请显式绑定，未绑定的人工项保留为 `unknown`。规则无法穷尽自然语言中的隐含要求。

JSON 报告新增 `contract_id`、`requirements`、`coverage`、`baseline_checks`、`replayed_tests`。覆盖数为通过项加失败项，未知项不计入覆盖。没有识别到要求时省略覆盖数据。`satisfied` 仅表示列出的要求和执行的检查通过。

在固定测试场景中使用 `t.Logf("PIGO_OBSERVE code=%s calls=%d", code, calls)` 记录稳定的观察值。`--diff` 会按顺序展示这些值的变化。两边测试都通过但观察值不同，需要人工确认，报告为 `unknown`。请勿记录敏感信息。

自动验收明确失败且任务允许修改代码时，最多发起两轮修复。候选没有改变时不会重复请求。临时 Git 工作树隔离文件改动，不能限制进程的网络或主机访问。只对可信代码执行测试，参见[沙箱说明](docs/sandboxing.md)。基线和最近报告保存在当前进程内，恢复历史对话不会从磁盘恢复验收证据。

#### 独立验收 Agent（V2.3）

假设已在用户的 `config.toml` 配置 `[connections.reviewer]`，可将 `reviewer` 换成其他已配置的连接名。会话中输入 `/verify --deep --agent reviewer`。CI 可执行以下命令，用指定提交做对照。省略 `--base` 时，独立验收对比 HEAD 和工作区的改动。

```bash
pigo verify --deep --agent reviewer --base origin/main --strict --json
```

需要在交付前自动请求独立验收模型时，在原有 `[review]` 段中将 `level` 改为 `"thorough"`，再填入已配置的连接名。下面的完整示例保留了项目经验记录。只开启本地深度检查时，省略 `agent_connection`。

```toml
[review]
enabled = true
level = "thorough"
agent_connection = "reviewer"
adaptive = true
learn = true
```

此时 `/verify --status` 会显示 `level=thorough`，不会测试模型连接。按风险临时加深检查、手动运行 `/verify --deep` 或配置项目的 `.pigo/verify.toml` 都不会自动调用独立验收模型。

- 验收连接会收到任务、验收要求、已执行的测试名和最多 6 个变更源文件的前后片段。仅做常见凭据过滤，可能残留敏感内容。仅在允许发送这些数据时启用。请求不带工具、原对话和测试日志，限时 25 秒，请求最多 1024 个输出 token。自动重试复用初次提案，`/goal` 计入提供方返回的输出用量。
- 模型最多提出 3 个场景，只能选函数编号，提供布尔值、整数或短字符串形式的输入和预期。Pigo 生成固定模板，在独立工作树分别运行。支持 Go 简单单返回函数、Python 顶层函数、Node 可直接加载的 JS/TS 具名导出。Java、Kotlin、Rust 可提风险建议。未覆盖复杂类型、类方法或需要专门构建的模块。测试会执行项目代码，工作树无法阻止函数访问主机或网络。
- `independent_review` 单列模型、建议、场景、两侧结果与执行证据。临时测试不会代替契约绑定的测试或增加契约覆盖率。候选断言通过只证明该场景通过。基线通过而候选明确不匹配时记为 `violated`，自动模式可请求修复。有意改变旧行为时需核对原始要求。双方都失败、候选抛异常、无可执行场景或模型不可用记为 `unknown`。常规检查的失败始终优先。

### 跨版本行为对比（V3）

用 `pigo behavior diff BASE TARGET` 比较两个本地 Git 引用。两端都固定到具体提交，在临时工作树中运行，不包含当前工作区的未提交源码。比较本次会话的修改仍用 `/verify --diff`。行为对比和契约导出均不请求模型。

```bash
pigo behavior diff HEAD~1 HEAD
pigo behavior diff origin/main HEAD --strict --json
pigo behavior diff v1.0 v2.0 -C api --deep --timeout 5m
```

- 默认执行基线提交的整套常规检查。优先读取基线的 `.pigo/verify.toml`，否则按基线项目清单与测试文件识别。两端使用相同命令。只在已审查两个版本的可信仓库运行。基线配置须已有对应内容的授权，或用 `--approve` 单次批准两个版本及基线配置。工作树无法隔离网络、主机或外部副作用。依赖与工具链来自本机，Node 会复制本地安装的依赖。
- `--json` 返回版本 1 报告，包含两个提交、计划标识、两侧检查证据、逐项 `deltas` 和证据缺口 `gaps`。检查耗时 `timings` 是单次命令的墙钟时间，含构建和缓存影响，仅供参考。输出、错误类别、写入次数等业务结果需要测试显式记录。
- 新回归 `regression` 和违反显式契约 `contract_violation` 退出 1。修复 `fixed`、保持通过 `unchanged` 和契约允许的变化 `accepted` 可通过。两版都失败、用例新增或缺失、观察值发生未批准的变化、检测到测试定义或执行脚本改变、缺少可比证据等记为 `unknown`。默认允许未知，CI 使用 `--strict` 使未知也退出 1。参数、权限、引用或执行错误退出 2。

#### 保存并回放行为契约

普通 `pigo verify --json` 可以导出已通过用例的具名观察值。Go 使用 `t.Log("PIGO_OBSERVE calls=1")`，任意语言都可以通过 `report = "json"` 的检查输出有序字符串数组。示例输出如下。

```json
{"tests":[{"name":"refund","status":"passed","observations":["code=ok","calls=1"]}]}
```

```bash
pigo verify --json > report.json
pigo behavior capture report.json > cases.json
# 审查场景、输入和预期后，再将 cases.json 纳入版本管理
pigo behavior diff origin/main HEAD --contract cases.json --strict
```

`capture -` 从标准输入读取。普通报告生成 `observations` 契约，按检查 ID、用例全名和顺序匹配观察值。若报告含 V2.3 的 `independent_review`，生成 `cases` 契约，只保留至少一侧实际匹配的函数场景。也可直接编写以下 JSON。

```json
{"version":1,"cases":[{"path":"price.py","function":"discount","args":[0],"expected":0}]}
```

每份文件仅使用一种契约。函数场景最多 32 个，沿用 V2.3 的类型与工具链限制。观察规则最多 1024 条，运行对应的整项检查，只比较所选用例。`--contract` 路径相对 `-C` 的启动目录，读取本地审阅过的文件，不能和 `--deep` 同用。旧报告只提供草案，每次对比都会重新执行。契约可能包含输入和输出中的敏感内容，保存前请检查。完整示例见 [Pigo 2077](docs/pigo-2077.html#behavior)。

#### 找到第一次回归（V3.1）

```bash
pigo behavior bisect v1.0 HEAD --contract cases.json --strict
pigo behavior bisect v1.0 HEAD --max-steps 80 --timeout 10m --json
```

`bisect` 沿目标提交的第一父链定位回归。基线必须是这条链上更早的提交。合并引入的回归会定位到合并提交。只追查基线满足且目标仍违反的场景，其他测试的偶发失败不改变搜索方向。可省略契约，改用基线的具名测试。三个命令 `diff`、`bisect`、`shrink` 都可用 `--contract FILE --rule ID` 选中一条有效规则。

先二分收窄范围，再复查更早的提交，以识别修复后再次出现的故障。最坏情况下需要线性次数的比较。`--max-steps` 默认 64 次，含目标版本。只有更早的版本都已排除，才输出 `first_bad`、提交标题、变更文件、前 200 个文本变更块的行号和查看补丁的命令。`hunks` 中的 `-旧起点,行数 +新起点,行数` 标记该提交的变更范围，根因仍需对照代码判断。若中间存在未知结果或预算用尽，报告 `last_verified_good` 到 `first_known_bad` 的可疑区间，裁决为 `unknown`。不会修改分支、索引或 Git 的 bisect 状态。

#### 自动缩减反例（V3.2）

```bash
pigo behavior shrink v1.0 HEAD --contract cases.json --out small.json
pigo behavior bisect v1.0 HEAD --contract cases.json --shrink --out first.json --json
```

单独执行 `shrink` 时比较指定的两个版本。联用 `bisect --shrink` 时比较首个回归提交及其第一父提交。默认选取文件顺序中第一条确认回归的规则。函数参数保持类型、数量和预期值，尝试让整数趋近零、删除 Unicode 字符片段、将布尔值改为 false。具名观察规则仅提取失败用例，保留原始观察序列。每轮重跑两端，最后独立复测。只有基线仍通过、候选仍明确违反预期时，才输出可复用的单条契约。异常和缺失结果不会当作反例。

`--max-runs` 默认 48 次对照，至少 2 次，包含首次检测和最终确认。结果为已验证的局部缩减，耗尽预算时标记 `budget_exhausted`，不保证全局最小。`--out` 相对 `-C`，只创建新文件。找到回归时即使成功写出反例也退出 1。未复现或证据不足时不会写出反例。以上命令共享 `--timeout` 总时限（默认 2 分钟），`--strict` 把未知也计为 1。仅对信任整个历史区间及其测试的项目使用 `--approve`。测试可能反复调用项目函数，涉及外部写入时请在隔离环境中使用模拟服务。

#### 契约演进、兼容性与退役（V3.3）

```bash
pigo behavior contract list cases.json --json
pigo behavior contract evolve cases.json draft.json --reason '增加零折扣场景' --out r2.json
pigo behavior contract diff cases.json r2.json
pigo behavior contract list r2.json
# RULE 和 SUCCESSOR 使用 list 输出中的规则 ID
pigo behavior contract deprecate r2.json "$RULE" --replacement "$SUCCESSOR" --reason '旧客户端迁移中' --out r3.json
pigo behavior contract retire r3.json "$RULE" --reason '迁移完成' --out r4.json
pigo behavior contract diff r3.json r4.json --json
```

契约管理命令只读写本地 JSON，不运行项目代码。编辑命令默认把新文档写到标准输出，指定 `--out` 时拒绝覆盖已有文件。`version` 是文件格式版本，旧文件的 `revision` 默认为 1。规则 ID 由目标和输入或检查 ID 与用例名确定，改变预期后 ID 保持不变。`evolve` 合入同类型、无历史的草案，保留未提及的规则，记录原因和旧预期。历史保存在文档里，建议在 Git 中审阅并保存每次变更。

| 状态 | 运行时行为 | 兼容性 |
|---|---|---|
| `active` | 默认执行 | 新增规则兼容，修改预期破坏兼容性 |
| `deprecated` | 仍然执行，可注明替代规则 | 弃用兼容 |
| `retired` | 保留记录，跳过执行。全部退役时为未知 | 须先弃用。退役属于破坏性变化 |

`contract diff OLD NEW` 判断新版是否保留旧约定。兼容退出 0，改写已有历史、删除规则、修改预期或退役退出 1，参数或文件错误退出 2。它不会检查实现是否符合契约，实际回放仍用 `behavior diff`。参见 [V3 交互示例](docs/pigo-2077.html#regression)。

### 多候选实现竞争与独立裁决（V4）

`pigo behavior compete` 默认显式比较 2–4 份实现。普通会话、`/verify`、`pigo verify` 和 `behavior diff` 不会启动竞争。已有分支可直接比较，无需模型或 API Key。在可信仓库中，把下面的引用换成同一基线及其两个后代提交。

```bash
pigo behavior compete main fix-a fix-b --contract cases.json --out winner.patch
pigo behavior compete main fix-a fix-b --deep --json --patch-dir candidates
```

也可以给每个候选指定一个用户配置的 `[connections.NAME]`。下例中的 `alpha` 和 `beta` 是连接名。可以重复同一连接尝试不同策略，也可以把其中一个 `--model NAME` 换成 Git 引用。用 `-C` 指定项目时，文件、契约和导出位置均相对此目录。

```bash
pigo behavior compete HEAD --model alpha --model beta \
  --task '负数价格归零，保留非负数' --file price.py \
  --contract cases.json --allow-generated --out winner.patch
```

**执行权限**　只在审查过的仓库和版本上运行。`--approve` 单次信任所选版本及基线检查。模型模式还须显式加 `--allow-generated`，允许发送任务、策略和所选基线源码，并直接运行未经人工审查的生成代码。敏感信息检测只能识别部分模式。请事先核对输入，在无凭据、限制联网的隔离环境中运行。临时 Git 工作树共享主机和 Git 对象库，无法阻止恶意代码访问外部资源、篡改进程或伪造输出。

**输入与预算**

- 基线和 Git 候选均固定到提交，忽略未提交源码。只接受项目内常见语言的普通非可执行源码新增或修改，最多 64 个文件、2 MiB 文本补丁。拒绝检测到的测试、清单、配置、直接指定的检查脚本、符号链接和越界改动。路径识别无法覆盖嵌入式测试和间接加载的脚本，建议用 `--file` 进一步限制所有候选。
- 模型只能编辑 `--file` 显式选中的基线已有文件，可重复指定，最多 16 个、合计 64 KiB。`--model` 每份候选独立请求一次，无工具、会话历史、隐藏契约和其他候选结果。仅接受文件编号和可唯一定位的 JSON 替换操作。`--max-tokens` 默认 8192，作为请求输出上限均分，实际计费取决于服务商。`--parallel` 默认 2，范围 1–4。`--timeout` 默认 5 分钟，生成阶段最多用掉当时剩余时间的一半。
- 基线运行一次，按基线项目或 `.pigo/verify.toml` 冻结命令。`--deep` 加入深度检查。`--contract` **追加** V3 场景，保留其余检查，继续执行弃用规则，跳过退役规则。未发现项目检查时可单独运行函数契约。已选检查没有具名结果、用例缺失、跳过、未批准的观察变化或模型生成失败会留下未知项。候选仍有明确失败的断言即判违约。

| 总裁决 | 含义 | 退出码 |
|---|---|---|
| `winner` | 唯一通过或按显式策略唯一胜出 | 0 |
| `tie` | 至少两个通过，保留给人审阅 | 1 |
| `no_winner` | 所有候选都违约或被拒 | 1 |
| `unknown` | 证据不足以确定胜负，或相同补丁跑出冲突结果 | 1 |

参数、授权、整体超时和执行错误退出 2。裁决只适用于冻结的检查，无法推断未测需求。模型自评、完成顺序和通过数量不参与排名。只有用户选择工程指标时才比较这些指标。`--json` 提供计划 ID、基线证据和每份实现的快照、补丁 SHA-256、文件、逐项行为差异和证据缺口。`--out` 仅在唯一胜出时新建补丁，`--patch-dir` 则新建目录保存全部获准参评的补丁，两者互斥。补丁以基线为起点，人工审阅后再合入，命令不会自动应用。参见 [V4 离线演示](docs/pigo-2077.html#competition)。

#### V4.1　用反例区分实现

```bash
pigo behavior distinguish fix-a fix-b
pigo behavior distinguish fix-a fix-b --target price.py:price --expect-from right --out draft.json
pigo behavior compete main fix-a fix-b --challenge --target price.py:price \
  --property clamp-zero --draft witness.json --out winner.patch
```

- 只对可信、确定、无副作用的函数使用。`distinguish` 单独对比两个提交。`compete --challenge` 在通过原检查的候选之间探测分歧。只剩一份时仍会验证指定的性质。默认在最多 64 个改动文件中选择一个共同支持的函数，优先考虑实现不同的声明。推荐用 `--target 文件:函数` 明确目标。
- 支持 Go、Python、Node.js 及本机 Node 能直接加载的 TypeScript 简单函数，最多 5 个整数、布尔或短字符串参数，输出也须为标量。动态语言优先采用函数契约的参数类型，其次读取简单注解，无类型时默认尝试整数。Go 和 Python 的整数契约支持有符号 64 位，Node 只用安全整数。异常、不可比结果和复测失败均不能证明某个值正确。
- 自动组合边界、源码中的数值常量及其邻值和契约输入，逐参数缩减并用新工作树单独复测。`--max-inputs` 默认每批 48，范围 4–256，缩减和确认会增加执行次数。仅承诺找到可复现的较小反例。`no_difference` 表示当前样本没有观察到差异，退出 0。`different`、`violated`、`unknown` 退出 1，执行错误退出 2。
- `--property abs|clamp-zero|identity` 分别指定绝对值、负数归零或原样返回，须配合 `--target`。`--contract` 内的预期只适用于对应的精确输入。没有项目检查时，明确指定的性质可以独立验收。没有预期的输出差异会保留给人判断，工程偏好不能覆盖这类分歧。
- `distinguish --out` 和 `compete --draft` 只为有预期且能复现的反例新建 V3 契约草案。缺少预期时可以先审阅结果，再单独运行 `distinguish --expect-from left|right --out FILE` 明确选择参考实现。不自动修改现有契约。

#### V4.2　独立开发 Agent

```bash
pigo behavior compete HEAD --agent alpha --agent beta --turns 4 \
  --task '修复负数价格' --file price.py --allow-generated --contract cases.json
```

`--agent` 可与提交和 `--model` 混用。每个 Agent 有私有文件快照、工具记录及独立预算。模型每轮可请求读取文件、文本搜索、精确替换、试跑项目检查或结束，无法指定任意命令。每次编辑后自动在临时工作树试跑，只反馈各检查的状态，不发送测试日志、用例名或隐藏契约。默认 4 轮，可设 1–12 轮。轮数耗尽时提交最后一份有效修改。独立裁判重新执行验收，开发阶段的通过记录不计入验收。

#### V4.3　按工程约束筛选

```bash
pigo behavior compete main fix-a fix-b --pareto --prefer latency \
  --samples 5 --max-memory 256MiB --no-new-dependencies --json
```

`--prefer` 支持 `latency`、`memory`、`maintenance`、`dependencies`、`security` 和 `compatibility`。只比较已通过全部行为检查的候选。`--pareto` 保留没有被其他实现在全部指标上持平或更好、且至少一项严格超越的候选。可继续按单一偏好筛选，同值平局。独立检查未完成时不能靠偏好获胜。

- 时间和内存指标按候选串行复跑完整检查。`--samples` 默认 3 次，可选 2–100。P99 为每轮检查命令累计墙钟耗时的经验分位数，少量样本时通常是最大值。包含构建、工具启动和缓存影响，不能推断线上请求延迟。内存使用 Linux/macOS 报告的验证命令峰值 RSS，取最大值，不对多进程同时占用求和。`--max-memory` 是测量后的准入门槛，不会限制进程分配。平台缺少所需数据或复跑结果不稳定时记为未知。
- 维护成本参考改动行数和文件数。安全与兼容性检查使用敏感内容、风险调用、导出接口变化等静态信号。`--no-new-dependencies` 限制检测到的新增导入，Go 使用语法树，Python、Node、JVM 使用语法模式，其他语言在需要导入指标时返回未知。动态导入、传递依赖和业务兼容性仍需人工审阅。

#### V4.4　融合候选并重新验收

```bash
pigo behavior compete main fix-a fix-b --fuse --patch-dir review-patches
pigo behavior compete main fix-a fix-b --fuse-model gamma \
  --task '保留两份修复' --file price.py --allow-generated --out combined.patch
```

`--fuse` 以基线为共同祖先，合并可兼容的改动，冲突时保留原候选并报告原因。`--fuse-model` 额外授权向指定连接发送所选文件的基线内容及各候选版本，由模型提出新的组合。融合结果最多增加一份候选，记录父候选 ID，使用全新快照重新执行所有检查。重复补丁不重复参赛。`--out` 导出最终胜者，可能是原候选。

#### V4.5　自适应调度

```bash
pigo behavior compete HEAD --adaptive --agent alpha --file cache.go \
  --task '修复并发读写问题' --allow-generated --max-tokens 8192 --timeout 5m --json
```

仅显式传入 `--adaptive` 时启用。调度器根据任务和文件名关键词、文件数量、契约、深度检查、基线失败、时限和 token 预算决定初始候选数。局部任务从 1 路开始，接口或跨文件变更通常 2 路，并发、鉴权、迁移等高风险任务通常 3 路。所有显式 Git 候选均保留。只有一个连接时可用不同策略复用该连接，提供多个连接时按 `--model` 后接 `--agent` 的顺序组成可用池。首批没有通过原检查的候选且预算允许时追加 1 路，融合前最多 4 路。不会因某一路先结束就取消同批其他候选。`schedule` 报告风险、原因、初始数量、预算上限和追加情况。单路通过只表示该实现通过了本轮验收。

详见 [V4.1–V4.5 离线推演](docs/pigo-2077.html#advanced-competition)。

### 定位有效修改与缩减修复（V5 P0、P1）

`pigo cause` 针对一个已有修复做对照实验。它先复现基线失败，再验证完整修改，随后在独立工作树中尝试不同改动组合。无需模型或 API Key。

```bash
# 分析相对 HEAD 的本地源码修改，保存完整运行证据
pigo cause analyze --file price.py --report analysis.json
pigo cause explain analysis.json

# 比较两个提交，把复测通过的修复子集导出到新文件
pigo cause minimize HEAD~1 HEAD --granularity line \
  --contract cases.json --out repair.patch --report proof.json
pigo cause explain proof.json
```

| 命令 | 问题 | 输出 |
|---|---|---|
| `analyze [BASE [TARGET]]` | 从完整修改中撤销一组会怎样？只保留这一组又会怎样？ | 每组的路径、行号、撤销和单独保留时的试验编号、失败用例与证据缺口 |
| `minimize [BASE [TARGET]]` | 哪些改动可以一起去掉，且剩余每一组都有必要保留？ | 已验证的保留组与移除组，指定 `--out` 时新建相对于 BASE 的补丁 |
| `explain [REPORT.json]` | 哪次实验支持这个判断？ | 离线解释已保存的报告，省略路径或用 `-` 从标准输入读取，不运行仓库代码 |

**选择输入**　默认基线是 `HEAD`。省略 TARGET 时，使用当前工作树的最终内容，包含已暂存、未暂存和未跟踪的源码。同一文件的暂存和未暂存修改合并计算。指定两个提交时忽略本地未提交改动。默认要求所有变更都是 `-C` 范围内受支持的普通源码新增或修改，最多 64 个文件、每个 512 KiB。遇到测试、清单、检查脚本、非源码、删除、重命名、符号链接或范围外改动，请重复指定 `--file` 选择参与实验的实现文件。此时其他文件均取自基线，结论也只覆盖选中的修改。分析本地修改时建议用 `--report` 或把标准输出重定向到仓库外，避免输出文件混入输入。

**实验粒度**　`--granularity hunk` 默认以零上下文 Git 差异块分组。`file` 按文件分组。`line` 还会拆分纯插入、纯删除和行数相同的替换。新增文件和行数不等的替换整体处理。最多 512 组。每次都从冻结的基线字节重建候选，并先确认全部组能还原原始改动。

**如何读证据**　`analyze` 中的 `required` 表示撤销此组后至少一个具名断言或契约失败，`removable` 表示单独撤销它时仍通过。`alone` 通过说明该组单独就能满足本轮检查。两组改动可能互为替代，不能直接删除所有 `removable` 组。`minimize` 每次只接受整套检查通过的缩减，再以新的保留集合继续试验。最后复测基线、完整修改、逐组撤销后的失败和保留组合。`minimal` 表示在当前分组、检查和环境下，再删除任何一组都会出现明确失败。可能存在更小的其他组合，也无法由此证明所有未测行为都不受影响。

**执行与退出码**　复用基线项目检查，`--deep` 加入深度检查，`--contract` 叠加审阅过的 V3 函数或观察契约。`--max-runs` 默认 48，范围 5–512，按快照计算，包含对照和复测，每次可能运行多条命令。`--timeout` 默认 5 分钟。`--json` 输出版本 1 报告，`--report` 和 `--out` 只新建文件，路径相对 `-C`。报告包含快照、补丁摘要、检查命令和具名运行证据，分享前请核对敏感信息。`explain` 检查内部引用并展示结果，不为外部报告的真实性背书。

- `analyzed`、`minimal` 退出 0。`explain` 成功读出报告也退出 0。
- `no_failure` 表示基线已通过，`not_fixed` 表示完整修改仍失败，`unknown` 表示证据不足，均退出 1。编译错误、缺失用例、复测不一致和预算耗尽不能证明必要性。只有 `minimal` 可以写补丁。
- 参数、授权、整体超时、文件和执行错误退出 2。仅在可信仓库运行，`--approve` 对本次版本、检查及中间组合授权。临时工作树无法隔离主机与网络。命令不会自动应用补丁、改动工作区源码或暂存区。

参见 [V5 交互实验](docs/pigo-2077.html#cause)。

### 历史变更配对评测（V5.5）

在可信的 Git 仓库里运行 `pigo bench --ref HEAD --count 30 --approve --json`。它从指定提交沿第一父链查找最近至多 1000 个非合并提交，每个提交选一个有常规 Go 源文件修改、且测试差异中至少有两个新增 `Test…` 声明的包。按名称排序后交替分成公开组和留出组。用 `--ref` 固定样本起点。快照可能运行历史版本的任意代码，临时工作树无法隔离主机和网络。

- 单候选将提交中选定的一个实现文件恢复成父版本，保留当时的其余实现与测试。切换策略复用同一次首轮观察，仅在公开测试失败或证据不足且仍有预算时改试该提交的完整实现。两组都用 `--timeout` 限制策略时间，默认 1 分钟。留出组另行计时，选定候选后才运行。
- 公开和留出测试都通过才计成功。公开通过且留出失败计误交付。公开明确失败计拒绝，未能判断的情况单列。完整采样退出 0，样本数不足退出 1，无样本或执行错误退出 2。退出码表示评测运行状态。
- [30 组实测数据](docs/pigo-bench-2a1da98.json)基于 `2a1da98`。单候选通过 7 组，切换后通过 27 组，均有 2 组误交付。第二候选已有历史完整实现可用，此实验只测给定候选的选择策略，不能推算模型修复率。没有调用模型。

跨语言或真实模型实验可以用 `pigo bench --pairs pairs.json` 离线比较。每项记录共用任务编号、基线、模型和预算。调用方负责提供独立评测结果。以下为格式示例。

```json
[{
  "id":"refund-1", "base":"abc123", "model":"local", "budget":"5m/4096",
  "control":{"verdict":"satisfied","independent":"violated","ms":1400,"tokens":500,"cost_usd":0.01,"regressions":1,"detected":0},
  "trial":{"verdict":"satisfied","independent":"satisfied","ms":2100,"tokens":800,"cost_usd":0.02,"regressions":1,"detected":1,"groups":3,"removed":2}
}]
```

两种判定字段都使用 `satisfied`、`violated` 或 `unknown`。输出包含通过、误交付和未知占比，平均用时和 Token，每成功任务成本，回归发现率、移除组占比及两种策略各自独有的成功数。组移除比例只描述本次验收能删去的修改。缺少用量、价格或有效分母时相应指标为 `null`。导入数据不会影响项目经验或交付结论。

### 自主工程决策与项目经验（V6、V7）

```bash
# 先查看风险与资源计划，不执行项目代码，也不调用模型
pigo auto plan --task '修复退款金额' --file price.py

# 验收相对于 HEAD 的本地修改，只操作临时工作树
pigo auto run --task '修复退款金额' --file price.py --granularity line --checkpoint refund --report decision.json --out repair.patch

# 同样的任务、输入和契约，允许更换本次时间与试验预算
pigo auto resume --task '修复退款金额' --file price.py --granularity line --checkpoint refund --timeout 10m

# 自动裁决两个提交，再复核胜出实现
pigo auto run --task '修复退款金额' --base main --candidate fix-a --candidate fix-b --contract cases.json

# 只有明确指定连接、文件和授权时才会外发指定源码与任务
pigo auto run --task '修复退款金额' --agent dev --allow-generated --file price.py --max-tokens 4096 --output-price 0.01 --max-output-usd 0.04 --out fix.patch
```

**如何决策**　默认使用本地修改。一个 `--candidate` 选择指定提交，多个候选或指定 `--agent` 时进入 V4 独立裁决，最多四个输入。生成从 `--base`（默认 HEAD）的文件出发，忽略未提交修改。按任务和文件路径识别资金、并发、权限和数据风险，高风险启用深度检查。一般任务、跨文件或接口任务、高风险任务分别计划 1、2、3 个开发者，受连接、时间和 Token 限制。单连接可使用不同策略多次调用。开发期间只回传检查状态。首轮无可用解且仍有额度时尝试另一个策略。存在函数契约且多份实现通过时，尝试用反例解释差异。平局或证据不足不导出胜者。

**验收范围**　对源码改动使用基线检查和可选 V3 契约。复现失败后进入 V5 缩减。若基线本就通过，修复任务返回 `unknown`，其他任务复测两边后可导出完整修改。可用 `--repair` 强制要求故障复现。本地改动含测试且未设 `--file` 和 `--contract` 时，走项目验收和修复测试回放，保留测试修改，无法单独导出源码补丁。其余输入遵循上面的 V5 文件限制。`--file` 只选实现文件，其他内容取自基线。没有改动时请指定候选或开发连接。

**预算与恢复**　`--timeout` 默认 5 分钟，候选竞争分配剩余时间的三分之二。`--max-runs` 默认上限 48，约束选定实现后的快照实验。`--max-tokens` 默认上限 8192，按风险分配，按请求的最大输出量预留。`--output-price` 是每千输出 Token 的美元单价，`--max-output-usd` 只限制按该价格估算的输出费用。输入、缓存和其他服务费另计。没有供应商用量时报告的输出计数可能为零。

`--checkpoint NAME` 只新建，名称限 1–64 位英数、下划线和短横线。恢复时重新计算策略、重新运行检查，并优先复测上次可通过的缩减组合。恢复运行可使用完整的 `--max-runs` 上限。基线、任务、选定修改或契约改变会拒绝恢复。已选中的生成候选可从本地恢复，无须再请求模型。模型调用中断且尚未保存胜者时，需显式新开一次运行。只在可信仓库执行，`--approve` 仅为本次授权。`--out` 和 `--report` 只新建，路径相对于 `-C`，建议存到仓库外或用 `--file` 限制输入。成功或计划退出 0，未通过或未知退出 1，参数与执行错误退出 2。

**项目经验**　`auto` 默认开启，可用 `--learn=false` 禁止读取和写入。`pigo auto history` 查看，`pigo auto history --clear` 清除当前目录的经验。记录按规范化的启动目录分开，保留最近 90 天内最多 128 条，同一验收输入重复运行会更新记录。只存摘要编号、类别、风险、策略、结论、是否耗尽预算、移除数和时间。最近 12 条同类样本中至少有 3 条，明确失败至少 2 次且占一半以上时，下一次加深检查并增加候选需求。至少两次用尽试验预算会提高计划次数，始终遵守本次上限。旧记录不能覆盖当前证据或授权。

状态位于 `$XDG_STATE_HOME/pigo/engineering/<目录摘要>/`，未设置时使用 `~/.local/state`。`outcomes/` 保存经验。显式开启的 `runs/` 检查点可能包含胜出实现的源码，独立于经验，需妥善保存并在不再使用时删除。完整报告也可能含敏感信息。

在 `config.toml` 的 `[review]` 下设置 `enabled = true`、`adaptive = true`、`learn = true`，可让 REPL、TUI、`/goal` 和非交互自动验收使用相同风险与经验规则。后两个选项默认关闭。会话只调整本地检查深度，继续使用原有失败修复机制，不会因自动升级而开启模型连接。

### 会话模型

会话保存在 `~/.pigo/sessions/<session-id>.jsonl`。文件头（`SessionHeader`）记录会话名称、工作目录、模型、Provider、命名连接、base URL、协议、推理强度、系统提示词以及当前活动分支（active leaf）。续跑时按以下优先级恢复运行配置：**显式 CLI 参数 > 恢复会话中保存的配置 > `config.toml` > 默认值**。API Key 等密钥不会写入会话文件。

会话按项目归属：使用 `sha256(abs cwd)` 的前 12 位十六进制作为项目 id（与记忆/dream 规则一致），因此同一目录下 `--continue` 和 `/resume` 默认只列出本项目会话；需要跨项目查找时使用 `--resume <id|name>` 或 `/resume --all`。同名会话在项目内优先，重名时会报错并列出候选，而不是静默选择。

交互模式（REPL 与 TUI）中的会话命令：

| 命令 | 说明 |
|------|------|
| `/resume` | 列出当前项目会话（最近更新在前）；`/resume --all` 列出全部；`/resume <n\|id\|name>` 切换 |
| `/rename [name]` | 查看或设置当前会话名称（不改变更新时间） |
| `/branch [name]` | 从当前活动分支复制并切换到一个新会话，原会话保持不变 |
| `/clear [name]` | 保存当前会话并打开一个空白新会话；带参数时把该名称留在旧会话，不带参数时把当前名称移到新会话 |

切换会话时会同步恢复上下文、活动分支、模型/连接配置、hook 绑定与遥测状态；TUI 的 transcript、工具卡片、子 Agent 面板和 recap 状态不会串到新会话。

### GitHub PR Review Webhook

```
export PIGO_GITHUB_WEBHOOK_SECRET="$(openssl rand -hex 32)"
pigo --github-review --github-webhook-repo smallnest/pigo
```

Opt-in 模式：GitHub webhook 收到 PR `ready_for_review` 事件后，自动创建一个**只读 review 会话**（仅 read/grep/find 工具，不能写文件、不能执行命令）并运行 review。部署前置条件：

- 监听地址默认 `127.0.0.1:3081`，端点是**纯 HTTP**，必须放在 TLS 反向代理或隧道（如 ngrok、cloudflared、Caddy）之后才能暴露公网；
- webhook secret 通过**环境变量名间接引用**（`--github-webhook-secret-env`），高熵值（`openssl rand -hex 32`），与 GitHub webhook 配置中的 secret 一致；
- 事件验签（HMAC-SHA256）、按 delivery id 去重防重放；只处理 `pull_request` 的 `ready_for_review` action，其余事件 202 忽略。

REPL 中的内置斜杠命令包括 `/model`、`/models`、`/think`、`/plan`、`/goal`、`/verify`、`/steer`、`/help`、`/compact`、`/fork`、`/clone`、`/tree`、`/rewind`、`/export`、`/import`、`/copy`、`/session`、`/resume`、`/rename`、`/branch`、`/clear`、`/recap`、`/status`、`/exit` 等。其中 `/think [off|minimal|low|medium|high|xhigh|max]` 可在运行时查看或切换推理强度（reasoning effort），空参展示当前级别，切换后自下一轮生效。`/plan [<task>|on|off|status|proceed|goal]` 对标 Antigravity 的只读规划模式：隐藏并拦截 `write`/`edit`/`bash`/`task`/`swarm` 等修改类工具，先调研并产出可评审的实现计划（TUI 中也可用 `Shift+Tab` 切换），评审通过后执行 `/plan proceed` 直接落地或 `/plan goal` 转交自主目标模式。`/goal [--tokens N] <objective> | pause | resume | cancel | clear` 持续自主推进直到每个交付项经证据验证并调用 `goal_complete`（或被阻塞/取消/触发安全阀）。`/steer <instructions>` 用于在不打断或重启当前任务的前提下补充引导或修正约束（在 TUI 中运行期间也会排入队列并在下一轮边界自动注入，支持 `/steer clear` 清空待生效队列）。`/rewind [n]` 是编辑回滚（对标 Claude Code 的 Esc-Esc）：空参列出各轮产生的还原点，`/rewind n` 会把 write/edit 工具改动的文件恢复到该轮之前的内容，并同时把对话回退到那一轮之前（暂不含 bash 改动的文件）。`/resume`、`/rename`、`/branch`、`/clear` 的语义见[会话模型](#会话模型)。`/recap` 会调用当前模型生成一条不超过 400 字符的单行会话概况，且不会修改对话历史或写入会话文件；TUI 默认在每轮结束、至少完成 1 轮后，再经过 `[recap] idle_seconds`（默认 60 秒）自动生成并显示。`/status` 一次性展示运行时模型配置、上下文占用与压缩、项目环境（信任 / 技能 / 插件）、凭据连通性，以及遥测数据（累计与最近一次 run 的轮次、工具耗时、上下文利用率）。

在交互终端输入时，pigo 会用灰色文字提示最近匹配的输入或斜杠命令；
输入 `/model ` 时还会从最近使用的模型和内置模型目录中匹配。按 `Tab`
或右方向键接受当前提示；当有多个匹配时，按上/下方向键可在候选提示之间
循环选择上一个或下一个，继续输入则会实时缩小匹配范围。

---

## 作为 SDK 嵌入

除命令行外，pigo 也提供一个公共、可导入的 SDK 包，方便把编码智能体嵌入到你自己的 Go 程序中（issue [#554](https://github.com/smallnest/pigo/issues/554)）。

pigo 的实现代码全部位于 `internal/` 下，Go 禁止外部模块导入；`agent` 包是官方支持的接口层，所有导出类型都是 Go 基本类型（`string`、`[]string`、`bool`、`func`），因此你的代码不会依赖任何 pigo 内部类型。

```go
import "github.com/smallnest/pigo/agent"

sess, err := agent.New(
    agent.WithModel("claude-opus-4-8"),
    agent.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")),
)
if err != nil {
    log.Fatal(err)
}
defer sess.Close()

reply, err := sess.Prompt(context.Background(), "用一句话介绍什么是编码智能体")
fmt.Println(reply)
```

- **默认启用工具且自动执行**：会话默认拥有全部内置工具，并且不经确认即执行（等价于 CLI 的 `--approve`）。可用 `WithTools`（白名单）、`WithDisallowedTools`（黑名单，始终优先）或 `WithoutTools`（不启用工具）加以约束。
- **技能与记忆默认关闭**：保持嵌入式会话“隔离”，不读写本机共享状态，可用 `WithSkills` / `WithMemory` 开启。
- **多轮对话**：同一个 `Session` 会跨调用保留历史；`Reset` 可清空历史。`Session` 非并发安全。

完整的可运行示例（01~07：最小调用、流式输出、模型与推理强度、系统提示词、工具策略、多轮对话、自定义 Provider）见 [`examples/sdk/`](examples/sdk/)，API 文档见 `go doc github.com/smallnest/pigo/agent`。

---

## 系统提示词组装

系统提示词按三层顺序拼装（`internal/runtime/prompt.go`）：

1. **base 指令**：默认的 coding-assistant 提示词，可用 `--system-prompt` 整体替换。
2. **环境块**：工作目录、OS/架构、当前日期。
3. **`AGENTS.md` 注入**：从仓库根目录到当前工作目录，**由通用到具体**依次拼接——越靠近工作目录（越具体）的 `AGENTS.md` 排在越后，优先级更高。

`--append-system-prompt` 的内容追加在最后，按参数顺序排列；每个值若为存在的普通文件则读取文件内容，否则作为字面文本，空条目跳过。

---

## 项目信任

副作用工具（`bash` / `write` / `edit`）在**未信任**或**未决定**的目录下需要逐次确认。信任状态按目录三态（Trusted / Untrusted / Undecided）持久化为 JSON。

- 首次在某目录启动 REPL 时会提示是否信任。
- `--approve` / `-a` 为本次运行一次性授予会话级信任，跳过首次提示并免逐次确认。
- `--approve` **只免掉确认，不放大权限**：`--allowed-tools` / `--disallowed-tools` 划定的边界是硬边界（见[工具级准入](#工具级准入)），边界外的工具不在工具集中，`-a` 也无法调用。

---

## 提示词模板

提示词模板是可复用的 Markdown 片段，在 REPL 中输入 `/name` 即可展开为完整 prompt（对标 [pi prompt templates](https://pi.dev/docs/latest/prompt-templates)）。模板可带 YAML frontmatter，支持位置参数、默认值与切片。

### 发现来源与优先级

pigo 从以下来源非递归加载 `*.md` 模板（文件名去掉 `.md` 即命令名）：

| 来源 | 路径 / 配置 | 优先级 tier |
|------|-------------|-------------|
| 项目级（受信任时） | `.pigo/prompts/*.md`（仅当项目受信任） | project |
| 全局 | `~/.pigo/prompts/*.md` 与 legacy `~/.pigo/commands/*.md` | global |
| 包安装 | `pigo install` 安装到 `~/.pigo/prompts` | global（并入全局） |
| 配置 | `~/.config/pigo/config.toml` 的 `prompts = ["./my-prompts", "/abs/x.md"]` | settings |
| CLI | `--prompt-template <path>`（可重复，文件或目录） | cli |

同名模板按 tier 解析：**project > global > settings > cli**，败者丢弃并在启动时报告；built-in 斜杠命令始终胜出。`--no-prompt-templates` 关闭全部模板发现（内置命令与技能不受影响，与 `--no-skills` 互相独立）。

### 模板格式

````markdown
---
description: Review PRs from URLs with structured issue and code analysis
argument-hint: "<PR-URL>"
---
Review the PR at $1. Focus on:
- Bugs and logic errors
- Security issues
- Error handling gaps
````

- `description`：可选；缺省时回退为正文首个非空行。
- `argument-hint`：可选；在 Tab 补全与 `/help` 中以 `name <hint> - description` 形式展示。用 `<angle>` 表示必选参数、`[square]` 表示可选。
- 正文是 prompt 模板，支持下面的参数语法。

### 参数语法

| 语法 | 含义 |
|------|------|
| `$1`、`$2`、… `$N` | 第 N 个位置参数（1-indexed；越界为空） |
| `$@` / `$ARGUMENTS` | 全部参数以单空格连接 |
| `${1:-default}` | arg1 存在且非空则用 arg1，否则用 `default` |
| `${@:-default}` / `${ARGUMENTS:-default}` | 全部参数非空则用之，否则 `default` |
| `${@:N}` | 从第 N 个起的所有参数 |
| `${@:N:L}` | 从第 N 个起的 L 个参数 |

调用示例：

```
/review https://github.com/owner/repo/pull/123
/component Button "onClick handler" "disabled support"
/summarize            # 模板用 ${1:-7} 时回退为 7 条要点
```

> 分词遵循 shell 引号规则：`Button "click handler"` 被切分为 `["Button", "click handler"]`。未闭合引号会回退为把原始串整体作为 `$ARGUMENTS`，保证可用。

## 技能 Skills

技能是带 YAML frontmatter（`name`、`description`，可选 `allowed-tools`、`model`、`disable-model-invocation`）的 Markdown 文件，位于 `~/.agents/skills`（可用 `PIGO_SKILLS_DIR` 覆盖）：

- 支持扁平的 `*.md` 与嵌套的 `<name>/SKILL.md`。
- 每个技能在 REPL 中暴露为 `/skill-name` 斜杠命令（展开正文为 prompt，支持 `$ARGUMENTS` 替换），也可作为子 Agent 工具运行。
- `--no-skills` 禁用技能发现；格式错误的技能会被非致命地跳过。

### 模型自动调用（渐进式披露）

除了手动的 `/skill-name` 调用，技能还可被模型**自动调用**。pigo 采用两级渐进式披露：系统提示的 `<available_skills>` 块里每个技能只占一行——`name`、截断到 80 字符的 `description` 摘要、以及 `SKILL.md` 的绝对路径；模型在任务匹配某技能的摘要时，用 `read` 工具按需加载该文件，拿到**完整描述**和技能正文。所以技能数量再多，上下文开销也是线性且很小的（实测 66 个技能约占 3,000 token，而全量注入描述约 8,400 token）。

- **仅当 `read` 工具可用时**自动调用才生效（`--no-tools` 或屏蔽 `read` 时不注入 `<available_skills>`），因为模型需要 `read` 才能加载技能正文。
- 在 frontmatter 中设置 `disable-model-invocation: true` 可将某技能排除出 `<available_skills>`（模型不会自动调用它），但它仍可通过 `/skill-name` 斜杠命令显式调用。

---

## 插件

外部插件从 `$PIGO_HOME/plugins`（默认 `~/.pigo/plugins`）发现：

- 容错发现——启动失败的插件会被记录并跳过。
- 插件可提供额外工具，并订阅 Agent 生命周期事件。
- 插件可在工具执行期间通过 `ui/ask` 反向请求用户回答问题：TUI 显示全屏问答框，`--no-tui` 的 REPL 在终端提示输入；`-p` 无头模式没有交互界面，会返回错误。
- `--no-tools` 会整体跳过插件发现。

---

## Hooks

Hooks 让你在 Agent 生命周期的关键节点运行**自定义 shell 命令**或让**模型来做判断**，无需写 Go 或编译插件即可拦截、注入或观察 Agent 行为（对标 Claude Code 的 hooks）。`command` 类型以你**当前用户身份**执行命令，通过 stdin 收到一份 JSON、通过退出码与 stdout JSON 影响 Agent；`prompt` / `agent` 类型把同样的事件 JSON 交给模型（可选使用工具）并解析其 JSON 决定。

### Hook 点一览（9 个）

| 事件 | 触发时机 | 能否阻断 | 关键输入字段 |
|------|---------|:-------:|-------------|
| `PreToolUse` | 工具执行前 | ✅ | `tool_name`, `tool_input` |
| `PostToolUse` | 工具执行后 | 反馈 | `tool_name`, `tool_input`, `tool_response` |
| `UserPromptSubmit` | 用户提交 prompt 后、进入模型前 | ✅ | `prompt` |
| `Stop` | 主 Agent 一轮自然结束时 | ✅（要求继续） | `stop_reason` |
| `SubagentStop` | 子 Agent 结束时 | ✅（要求继续） | `stop_reason` |
| `SessionStart` | 会话开始 / 恢复 | 注入 | `source`（`startup`/`resume`） |
| `SessionEnd` | 会话结束 | 观察 | `stop_reason` |
| `PreCompact` | 上下文压缩前 | 观察 | `trigger`（`manual`/`auto`） |
| `Notification` | Agent 发出通知时 | 观察 | `message` |

### 输入 JSON（写入 hook 的 stdin）

pigo 向 hook 命令的 stdin 写入**单行 JSON**。只包含可观察、非敏感字段，**绝不包含 API Key 或任何凭证**。按事件类型只携带相关字段：

```json
{
  "event_type": "PreToolUse",
  "session_id": "0f9d…",
  "project_dir": "/path/to/repo",
  "transcript_path": "/Users/me/.pigo/sessions/0f9d….jsonl",
  "tool_name": "bash",
  "tool_input": { "command": "rm -rf /" }
}
```

| 字段 | 说明 |
|------|------|
| `event_type` | 事件名（见上表） |
| `session_id` | 会话 id（子 Agent 无会话时省略） |
| `project_dir` | 当前工作目录 |
| `transcript_path` | 会话 JSONL 文件路径（可用于审计或外部工具读取完整转录） |
| `tool_name` / `tool_input` | 工具名与入参（Pre/PostToolUse） |
| `tool_response` | 工具返回（PostToolUse） |
| `prompt` | 用户输入（UserPromptSubmit） |
| `stop_reason` | 结束原因（Stop/SessionEnd） |
| `last_assistant_message` | 最后一条 assistant 消息的文本（Stop/SubagentStop） |
| `source` | `startup` 或 `resume`（SessionStart） |
| `trigger` | `manual` 或 `auto`（PreCompact） |
| `message` | 通知内容（Notification） |

### 输出协议（退出码 + stdout JSON）

hook 通过**退出码**给出决定：

- **`0`**：放行。若 stdout 是合法 JSON，则按下表解析；非 JSON 视为无操作。
- **`2`**：阻断。stderr 作为阻断原因（等价于 stdout 输出 `{"decision":"block"}`）。
- **其它非 0**：执行失败，记录警告并对阻断型 hook **fail-open**（不阻断 Agent）。

退出码 0 时，可选地在 stdout 打印 JSON 精细控制：

| 字段 | 类型 | 作用 |
|------|------|------|
| `decision` | string | `"block"` 阻断；`"approve"` 或空放行 |
| `reason` | string | 阻断原因 / 反馈文本 |
| `additionalContext` | string | 注入给模型的额外上下文（UserPromptSubmit / SessionStart） |
| `continue` | bool | `false` 等价于阻断 |
| `updatedInput` | object | 仅 PreToolUse：改写工具入参后再执行 |

多个 hook 命中同一事件时：任一阻断即阻断；`additionalContext` 按顺序累加；`updatedInput` 以最后一个为准。每个 hook 默认 60s 超时（`timeout` 字段可覆盖），超时按失败处理。

### Hook 类型

| 类型 | 执行方式 | 需要的字段 |
|------|---------|-----------|
| `command`（默认） | 以当前用户身份执行 shell 命令，按上面的退出码 + stdout JSON 协议 | `command` |
| `prompt` | 用当前会话模型做一次**无工具**的隔离补全，把事件 JSON 交给模型，解析其回答中的 JSON 决定 | `prompt`（给模型的指令） |
| `agent` | 起一个**子 Agent**（可用当前会话的工具）调查后再给决定，同样解析 JSON | `prompt`（给子 Agent 的指令） |

`prompt` / `agent` 的模型回答必须是一个 JSON 对象，字段与上面的输出 JSON 相同（`decision` / `reason` / `additionalContext` / `updatedInput`）。模型输出被 ```json 代码块或多余文字包裹也能解析；无法解析或模型调用失败按**失败处理（fail-open）**——记录警告并跳过，不会阻断 Agent。模型使用当前会话的 live 模型，`/model` 切换对下一次 hook 评估立即生效。

```jsonc
// ~/.pigo/config.json —— prompt 型 hook：让模型判断这条用户请求是否越界
{
  "hooks": {
    "UserPromptSubmit": [
      { "hooks": [{ "type": "prompt", "prompt": "如果用户要求删除整个仓库或泄露密钥，返回 {\"decision\":\"block\",\"reason\":\"...\"}；否则 {\"decision\":\"approve\"}", "timeout": 30 }] }
    ]
  }
}
```

### Matcher 规则

`matcher` 仅对带工具名的事件（Pre/PostToolUse）生效，语义对标 Claude Code：

- 空或 `"*"`：匹配所有工具。
- 精确工具名（如 `bash`）：只匹配该工具。
- `"|"` 分隔列表（如 `bash|write|edit`）：匹配其中任一。
- 其它：作为 **Go 正则**对工具名求值（如 `"Notebook.*"`）。

不带工具名的事件（UserPromptSubmit、Stop、SessionStart 等）忽略 matcher，全部 hook 触发。

### 分层配置

hook 配置既可写在 `config.json` 的 `hooks` 字段，也可写在 `config.toml` 的 `[hooks]` 表，结构都是 `event → [{matcher, hooks}]`。多层配置**按事件追加合并**（全局 `config.json` < 全局 `config.toml` < 项目 `config.json`），优先级低的先执行：

- **全局 `config.json`**：`$PIGO_HOME/config.json`（默认 `~/.pigo/config.json`），对所有项目生效。
- **全局 `config.toml`**：`$XDG_CONFIG_HOME/pigo/config.toml`（默认 `~/.config/pigo/config.toml`）里的 `[hooks]`，是你自己的用户级文件，始终生效。
- **项目**：`./.pigo/config.json`，**仅当项目被信任时加载**（见下方安全须知）。

```jsonc
// ~/.pigo/config.json —— 全局：所有会话都注入 git 分支
{
  "hooks": {
    "UserPromptSubmit": [
      { "hooks": [{ "type": "command", "command": "~/.pigo/hooks/inject-branch.sh" }] }
    ]
  }
}
```

```toml
# ~/.config/pigo/config.toml —— 等价的 TOML 写法
[hooks]
[[hooks.UserPromptSubmit]]
[[hooks.UserPromptSubmit.hooks]]
type = "command"
command = "~/.pigo/hooks/inject-branch.sh"
```

```jsonc
// ./.pigo/config.json —— 项目级：仅本仓库拦截危险命令、写文件后跑格式化
{
  "hooks": {
    "PreToolUse": [
      { "matcher": "bash", "hooks": [{ "type": "command", "command": "./.pigo/hooks/block-rm-rf.sh" }] }
    ],
    "PostToolUse": [
      { "matcher": "write|edit", "hooks": [{ "type": "command", "command": "./.pigo/hooks/gofmt.sh", "timeout": 30 }] }
    ]
  }
}
```

单个 hook 条目字段：`type`（`"command"`（可省略）/ `"prompt"` / `"agent"`）、`command`（`command` 类型的 shell 命令）、`prompt`（`prompt` / `agent` 类型给模型的指令）、`timeout`（秒，默认 60，非正数忽略）。

### 查看当前生效的 hooks

交互模式下用 `/hooks` 列出当前会话实际生效的 hook（含 matcher、类型、命令/指令摘要、超时与来源文件），以及过滤：

```
/hooks              # 列出全部生效 hook
/hooks PreToolUse   # 只看某个事件
/hooks gofmt        # 按事件名 / 命令 / prompt / 来源等文本过滤
```

项目层 hook 仅在受信任目录里出现；`/hooks` 与运行时使用同一套解析逻辑，所以看到的就是会真正执行的。

### 可运行示例

以下脚本记得 `chmod +x`。

**1. PreToolUse — 拦截 `rm -rf`**（退出码 2 阻断，stderr 作为原因）：

```bash
#!/usr/bin/env bash
# ~/.pigo/hooks/block-rm-rf.sh
payload=$(cat)
cmd=$(printf '%s' "$payload" | jq -r '.tool_input.command // ""')
if printf '%s' "$cmd" | grep -Eq 'rm[[:space:]]+(-[a-zA-Z]*r[a-zA-Z]*[[:space:]]+)*-?[a-zA-Z]*f'; then
  echo "blocked: 'rm -rf' is not allowed by project policy" >&2
  exit 2
fi
exit 0
```

**2. UserPromptSubmit — 注入当前 git 分支**（退出码 0 + stdout JSON 的 `additionalContext`）：

```bash
#!/usr/bin/env bash
# ~/.pigo/hooks/inject-branch.sh
branch=$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "no-git")
printf '{"additionalContext": "Current git branch: %s"}\n' "$branch"
exit 0
```

**3. PostToolUse — 写文件后跑格式化**（观察型，读 `tool_input` 里的路径）：

```bash
#!/usr/bin/env bash
# ~/.pigo/hooks/gofmt.sh
payload=$(cat)
path=$(printf '%s' "$payload" | jq -r '.tool_input.path // .tool_input.file_path // ""')
case "$path" in
  *.go) [ -f "$path" ] && gofmt -w "$path" ;;
esac
exit 0
```

### 安全须知

- **以当前用户身份执行**：hook 就是普通 shell 命令，拥有你本人的全部权限。只配置你信任的命令，谨慎对待第三方脚本。
- **payload 不含凭证**：写入 hook stdin 的 JSON 只有可观察的非敏感字段，**绝不包含 API Key 或任何凭证**。
- **项目级 hook 仅受信任项目启用**：`./.pigo/config.json` 里的 hook 只有当项目被信任（`--approve` 或信任存储记录）时才加载；不受信任的目录一律忽略项目级 hook，避免克隆仓库即执行任意命令（fail-closed）。

---

## 包管理

安装 pi 生态的包（extension / skill / prompt / theme）。`install` 需要 PATH 上有 `npm`。

```bash
# 安装（仅支持 npm: 源，支持 scoped 包与指定版本）
pigo install npm:pi-mcp-adapter
pigo install npm:@scope/name@1.2.3

# 列出已安装的包
pigo list

# 更新指定包到 npm 最新版本（可多个）
pigo update pi-mcp-adapter

# 卸载
pigo uninstall pi-mcp-adapter
```

> 注意：不带包名的 `pigo update`（以及 `pigo update --check` 等仅带标志的调用）**不再更新全部已装包**，而是自更新 pigo 二进制本身（见下文「自更新」）。更新全部包请逐个执行 `pigo update <包名>`。

包类型（`extension` / `skill` / `prompt` / `theme`）会分别分发到对应目录，安装记录写入 lockfile。

---

## 自更新

`pigo` 可以把自身二进制升级到 GitHub Release 上的最新版本。无参数的 `pigo update`（或仅带标志的调用，如 `pigo update --check`）会走自更新路径；带包名时才是包更新。

```bash
# 检查并自更新 pigo 二进制到最新 Release
pigo update
```

- 与包更新的路由区分完全由参数决定：任一不以 `-` 开头的参数视为包名 → 包更新；否则（无参数或仅标志）→ 自更新。
- 进入交互式 TUI 时，pigo 会在后台异步检查最新 Release（24h 缓存于 `$PIGO_HOME/update-check.json`），有新版本时在启动横幅提示 `Run pigo update to upgrade`；`dev` 构建不检查。
- 自更新会下载对应平台的最新二进制并原地替换当前可执行文件；若目标路径需要更高权限，会提示改用 `sudo` 重试。

---

## 发布（Release）

使用 [goreleaser](https://goreleaser.com) 构建跨平台二进制并发布到 GitHub Release。

```bash
# 校验配置
goreleaser check

# 本地试跑（快照，不发布）
goreleaser release --snapshot --clean

# 正式发布：打 tag 并推送，GitHub Actions 自动触发
git tag -a v0.2.0 -m "v0.2.0"
git push origin v0.2.0
```

推送 `v*` tag 会触发 `.github/workflows/release.yml`，由 goreleaser 构建 Linux/macOS/Windows × amd64/arm64 的归档包、生成 checksums 并创建 Release。版本号 / commit / 构建时间通过 `-ldflags` 注入 `main` 包，可用 `pigo --version` 查看。

---

## 目录与环境变量

| 变量 / 路径 | 用途 |
|-------------|------|
| `PIGO_HOME` | 覆盖 `~/.pigo` 基础目录（影响 plugins、commands、prompts） |
| `PIGO_SKILLS_DIR` | 覆盖技能目录（默认 `~/.agents/skills`） |
| `~/.pigo/sessions` | 会话存储（JSONL） |
| `~/.pigo/plugins` | 外部插件 |
| `~/.pigo/prompts` | 提示词模板（pi 对齐；`pigo install` 的安装目标） |
| `~/.pigo/commands` | 用户自定义命令模板（legacy，仍加载） |
| `.pigo/prompts` | 项目级提示词模板（仅当项目受信任时加载） |
| `~/.config/pigo/config.toml` 的 `prompts` | 配置追加的模板来源（settings tier） |
| `--prompt-template <path>` | CLI 追加的模板来源（cli tier，可重复） |
| `<PROVIDER>_API_KEY` | 各 Provider 的 API Key（见[模型与 Provider](#模型与-provider)） |

### 内置 Provider 一览（`--provider`）

`--provider <name>` 直接选中某个内置 Provider，使用其默认 base URL、协议与 API Key 环境变量（可用 `--base-url` 或 `<PROVIDER>_BASE_URL` 覆盖，`--api-key` 或对应环境变量提供 Key）。下表与注册表 `internal/provider/registry.go` 保持一致，`pigo --help` 也会列出同样的清单。

| provider | 环境变量（按优先级） | 默认 base_url | 协议 |
|----------|----------------------|---------------|------|
| `anthropic` | `ANTHROPIC_OAUTH_TOKEN` / `ANTHROPIC_API_KEY` / `CLAUDE_API_KEY` | `https://api.anthropic.com/v1` | anthropic |
| `openai` | `OPENAI_API_KEY` | `https://api.openai.com/v1` | openai |
| `ant-ling` | `ANT_LING_API_KEY` | `https://api.ant-ling.com/v1` | openai |
| `deepseek` | `DEEPSEEK_API_KEY` | `https://api.deepseek.com` | openai |
| `nvidia` | `NVIDIA_API_KEY` / `NVIDIA_NIM_API_KEY` | `https://integrate.api.nvidia.com/v1` | openai |
| `google` | `GEMINI_API_KEY` / `GOOGLE_API_KEY` | `https://generativelanguage.googleapis.com/v1beta` | openai |
| `groq` | `GROQ_API_KEY` | `https://api.groq.com/openai/v1` | openai |
| `cerebras` | `CEREBRAS_API_KEY` | `https://api.cerebras.ai/v1` | openai |
| `xai` | `XAI_API_KEY` | `https://api.x.ai/v1` | openai |
| `openrouter` | `OPENROUTER_API_KEY` | `https://openrouter.ai/api/v1` | openai |
| `vercel-ai-gateway` | `AI_GATEWAY_API_KEY` | `https://ai-gateway.vercel.sh` | openai |
| `zai` | `ZAI_API_KEY` | `https://api.z.ai/api/coding/paas/v4` | openai |
| `zai-coding-cn` | `ZAI_CODING_CN_API_KEY` | `https://open.bigmodel.cn/api/coding/paas/v4` | openai |
| `mistral` | `MISTRAL_API_KEY` | `https://api.mistral.ai` | openai |
| `minimax` | `MINIMAX_API_KEY` | `https://api.minimax.io/anthropic` | anthropic |
| `minimax-cn` | `MINIMAX_CN_API_KEY` | `https://api.minimaxi.com/anthropic` | anthropic |
| `moonshotai` | `MOONSHOT_API_KEY` | `https://api.moonshot.ai/v1` | openai |
| `moonshotai-cn` | `MOONSHOT_API_KEY` | `https://api.moonshot.cn/v1` | openai |
| `huggingface` | `HF_TOKEN` | `https://router.huggingface.co/v1` | openai |
| `fireworks` | `FIREWORKS_API_KEY` | `https://api.fireworks.ai/inference` | openai |
| `together` | `TOGETHER_API_KEY` | `https://api.together.ai/v1` | openai |
| `infron` | `INFRON_API_KEY` | `https://llm.onerouter.pro/v1` | openai |
| `novita` | `NOVITA_API_KEY` | `https://api.novita.ai/openai/v1` | openai |
| `opencode` | `OPENCODE_API_KEY` | `https://opencode.ai/zen` | openai |
| `opencode-go` | `OPENCODE_API_KEY` | `https://opencode.ai/zen/go` | openai |
| `kimi-coding` | `KIMI_API_KEY` | `https://api.kimi.com/coding` | openai |
| `xiaomi` | `XIAOMI_API_KEY` | `https://api.xiaomimimo.com/v1` | openai |
| `xiaomi-token-plan-cn` | `XIAOMI_TOKEN_PLAN_CN_API_KEY` | `https://token-plan-cn.xiaomimimo.com/v1` | openai |
| `xiaomi-token-plan-ams` | `XIAOMI_TOKEN_PLAN_AMS_API_KEY` | `https://token-plan-ams.xiaomimimo.com/v1` | openai |
| `xiaomi-token-plan-sgp` | `XIAOMI_TOKEN_PLAN_SGP_API_KEY` | `https://token-plan-sgp.xiaomimimo.com/v1` | openai |
| `qianfan` | `QIANFAN_API_KEY` | `https://qianfan.baidubce.com/v2` | openai |
| `volcengine` | `ARK_API_KEY` / `VOLCENGINE_API_KEY` | `https://ark.cn-beijing.volces.com/api/v3` | openai |
| `dashscope` | `DASHSCOPE_API_KEY` | `https://dashscope.aliyuncs.com/compatible-mode/v1` | openai |
| `hunyuan` | `HUNYUAN_API_KEY` | `https://api.hunyuan.cloud.tencent.com/v1` | openai |
| `azure-openai-responses` | `AZURE_OPENAI_API_KEY`（+ `AZURE_OPENAI_BASE_URL` / `AZURE_OPENAI_RESOURCE_NAME`） | 由环境变量拼接 | openai（Azure） |
| `amazon-bedrock` | `AWS_BEARER_TOKEN_BEDROCK`（或 `AWS_PROFILE` / `AWS_ACCESS_KEY_ID`+`AWS_SECRET_ACCESS_KEY`；`AWS_REGION` 默认 `us-east-1`） | `https://bedrock-runtime.{AWS_REGION}.amazonaws.com` | anthropic |
| `google-vertex` | `GOOGLE_CLOUD_API_KEY`（或 ADC）+ `GOOGLE_CLOUD_PROJECT` + `GOOGLE_CLOUD_LOCATION` | `https://{location}-aiplatform.googleapis.com` | openai |
| `cloudflare-workers-ai` | `CLOUDFLARE_API_KEY` + `CLOUDFLARE_ACCOUNT_ID` | `https://api.cloudflare.com/client/v4/accounts/{account_id}/ai/v1` | openai |
| `cloudflare-ai-gateway` | `CLOUDFLARE_API_KEY` + `CLOUDFLARE_ACCOUNT_ID` + `CLOUDFLARE_GATEWAY_ID` | `https://gateway.ai.cloudflare.com/v1/{account_id}/{gateway_id}/anthropic` | anthropic |

使用 [Infron](https://infron.ai/docs/frameworks-and-integrations/openai-sdk) 时显式指定 Provider 并保留完整的模型 ID，例如 `pigo --provider infron --model openai/gpt-4o-mini`。省略 `--provider infron` 时，该模型 ID 仍使用 OpenRouter 预置。

> base_url 覆盖优先级：`--base-url` > provider 专有 `*_BASE_URL` 环境变量 > 泛化 `<PROVIDER>_BASE_URL`（provider 名大写、`-` 转 `_`）> 注册表默认值。任意 Provider 也支持泛化的 `<PROVIDER>_API_KEY` 约定作为 Key 回退。

> 火山方舟（`volcengine`）部分模型需以「推理接入点 ID（endpoint id）」而非模型名调用，此时用 `-m <endpoint-id>` 指定即可；本仓库预置的 `doubao-seed-1-6` 走模型名方式。

---

## 安全说明

- pigo 会向解析出的 Provider 端点发起外部网络请求。
- `bash` / `write` / `edit` 会在本地产生副作用，仅由项目信任机制把关；`--approve` 会跳过逐次确认，请在受信任的目录中使用，权衡便利与安全。
- 处理来自文件、命令输出、网页等外部来源的内容时应视为不可信数据。
- 需要操作系统级隔离时，参见 [docs/sandboxing.md](docs/sandboxing.md)：Docker 整进程、micro-VM、进程级策略沙箱三种模式与 trust/tool-policy 的组合矩阵。

---

## 许可证

参见仓库根目录的 [LICENSE](LICENSE)。
