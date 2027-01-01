# 可信验证、任务感知语义与可恢复工作区设计方案（v2）

状态：已精简落地（保留 `[semantic]`、`[workspace]` 及 `[review]` 自动静默交付门禁；移除手动 `/review`、`/speculate` 斜杠命令及 `internal/speculate`、`[speculate]` 开关）  
目标仓库：`github.com/smallnest/pigo`  
关联模块：

- `internal/jsonrpc/transport.go`（现有按行分帧 JSON-RPC 客户端，会跳过无 ID 通知）
- `internal/cli/config/config.go` 与 `internal/cli/config/io.go`（`config.toml` 结构与 `UpdateBool` 持久化）
- `internal/cli/doctorcmd/doctorcmd.go`（`pigo doctor` 配置与环境体检）
- `internal/cli/run/run.go`（工具装配、`ExtraRoots`、`BashJobStore`）
- `internal/cli/repl/rewind.go`（现有 `/rewind` 交互入口）
- `internal/agenttool/edit_tool.go`、`internal/agenttool/write_tool.go`（现有文件修改工具）
- `internal/agenttool/bash_tool.go`（现有 `cmd.Dir` 执行与脱离 Turn 的后台任务）
- `internal/agenttool/search_tool.go`（`resolveWithin` 与 `resolveWithinAny` 路径边界校验）
- `internal/agenttool/file_snapshot.go`（`FileSnapshotRecorder` 内存级回滚日志）
- `internal/runtime/checkpoint.go`（无限上下文会话前缀摘要持久化）
- `internal/runtime/subagent.go`（受控子 Agent 调度）
- `internal/swarm/workspace.go`（现有基于 `HEAD` 的 `git worktree` 隔离）
- `docs/sandboxing.md`（现有进程级容器与权限边界说明）

## 0. v2 核心定位与修订摘要

本文档将 `pigo` 的演进目标明确为：**模型可替换、执行过程可追溯、修改可恢复、结果可独立验证的 Coding Agent。**

相比 v1，v2 做了 5 项根本性调整：

1. **调整架构中心**：以任务验收计划、冻结工作区基线、独立验证器与版本绑定证据为中心，不再以 `semantic` 引擎为中心。
2. **重排实施顺序**：将“可信验证与携证审查”提到 Phase 1，把轻量语义能力放到 Phase 2，把工作区恢复放到 Phase 3，把双分支投机搜索放到 Phase 4。
3. **修复 P0 工程硬伤**：修正 `internal/jsonrpc` 分帧假设、统一文件修改入口与 `ExtraRoots` 权限、定义不可变基线与恢复日志、建立后台任务工作区级所有权、移除 OverlayFS 可变 `lowerdir` 与只读符号链接方案。
4. **重写证据与投机模型**：废弃 `Verified bool`、按测试数量或 AST 节点数排名、弱验证 Early Stop 与自动覆盖 `Commit`；改为证据版本绑定、假设证伪优先、共享预算与人工批准合入。
5. **精简 MVP 与配置**：砍掉全仓库 PageRank、SQLite 全量调用图、四语言 LSP 进程池、默认 3 并行分支、默认 `-race -count=5`、默认意图聚类与 PR/HTML 导出，全部移入 P2 数据驱动池。

## 1. 总体架构、不变量与一级指标

### 1.1 架构数据流

```text
                         User Request
                              │
                              ▼
                    Task / Acceptance Plan
                              │
                              ▼
                       Task Coordinator
                    ┌─────────┼─────────┐
                    │         │         │
                    ▼         ▼         ▼
                Context    Workspace   Budget
                Service     Manager    Manager
                    │         │
                 AST/LSP      │
                              ▼
                      Frozen Baseline
                              │
                     ┌────────┴────────┐
                     ▼                 ▼
                Candidate A       Candidate B
                     │                 │
                     └────────┬────────┘
                              ▼
                     Verification Engine
                              │
                              ▼
                       Evidence Store
                              │
                              ▼
                      Review / Decision
                              │
                              ▼
                Explicit Apply / Reject / Retry
```

角色职责保持逻辑分离，但不要求每个角色都启动昂贵模型。大多数验证与状态管理由确定性程序执行：

| 角色 | 职责 | 写入权限 |
| :--- | :--- | :--- |
| `Planner` | 从用户需求提取约束、禁止修改项和验收条件 | 验证计划 |
| `Worker` | 在候选工作区内实现改动 | 当前候选工作区 |
| `Verifier` | 独立运行验证计划、收集结构化结果和反例 | 独立验证环境 |
| `Reviewer` | 汇总风险标记、证据缺口和剩余不确定性 | 无生产代码写权限 |
| `Runtime` | 维护基线身份、资源生命周期、预算和可信事实 | 内部状态存储 |

对于 Bug 修复任务，`Planner` 和 `Verifier` 优先建立修改前后的回归对比：`Before`（原始版本复现失败）与 `After`（候选版本验证通过）。如果无法复现原始问题，最终报告必须显式说明。

### 1.2 六条架构不变量

所有后端、工具、分支调度和审查实现都必须满足以下不变量：

| 编号 | 不变量 |
| :--- | :--- |
| I1 | 所有候选分支必须源于同一份不可变基线 |
| I2 | 任何验证证据必须绑定到明确的候选状态 |
| I3 | 被验证状态发生相关变化后，旧证据必须自动失效 |
| I4 | 未运行、超时、未知、部分完成均不得解释为通过 |
| I5 | 用户已有修改不得被静默覆盖 |
| I6 | 工作区销毁前，必须终止或明确移交其拥有的全部后台任务 |

### 1.3 一级产品指标

延迟、Token 节省和克隆速度只作为二级工程指标。是否值得发布由四个一级指标决定：

| 一级指标 | 定义 |
| :--- | :--- |
| `Task Success Rate` | 独立验收条件全部通过的任务比例 |
| `False Completion Rate` | Agent 宣称完成但实际未满足验收条件的比例 |
| `Cost per Successful Task` | 全部尝试的总成本（含探索、重试、验证、投机）除以成功任务数 |
| `Human Review Time` | 人类审查者确认结果可接受所需的中位时间 |

### 1.4 模块划分

```text
internal/
├── workspace/      # baseline、snapshot、patch、apply、journal、worktree
├── verification/   # plan、runner、evidence、gotest、coverage
├── review/         # bundle、risks、render（仅消费证据，不负责执行验证）
├── semantic/       # outline、inspect、diagnostics、lsp/
└── speculate/      # hypothesis、scheduler、decision
```

各模块之间保持低耦合：`review` 不执行测试、不直接采集证据、不裁决分支；`semantic` 可以完全关闭而不影响验证和工作区恢复。

## 2. 特性一（Phase 1）：可信验证与携证审查

### 2.1 可追溯证据模型

v1 中的 `Verified bool` 无法防范“测试通过后又修改了文件，审查界面仍显示绿灯”的一致性漏洞。v2 将每条验证证据绑定到确切的基线、候选版本和执行环境，并将**证据来源**与**验证状态**拆分为两个独立字段：

```go
package verification

import "time"

type Provenance string

const (
	ProvenanceRuntimeObserved    Provenance = "runtime_observed"
	ProvenanceExternallyImported Provenance = "externally_imported"
	ProvenanceModelClaimed       Provenance = "model_claimed"
)

type Status string

const (
	StatusPassed              Status = "passed"
	StatusFailed              Status = "failed"
	StatusSkipped             Status = "skipped"
	StatusInconclusive        Status = "inconclusive"
	StatusStale               Status = "stale"
	StatusCancelled           Status = "cancelled"
	StatusInfrastructureError Status = "infrastructure_error"
)

type Evidence struct {
	ID                  string     `json:"id"`
	BaseSnapshotID      string     `json:"base_snapshot_id"`
	CandidateSnapshotID string     `json:"candidate_snapshot_id"`
	PatchDigest         string     `json:"patch_digest"`
	ValidationPlanID    string     `json:"validation_plan_id"`
	CriterionID         string     `json:"criterion_id"`
	Provenance          Provenance `json:"provenance"`
	Status              Status     `json:"status"`
	Executor            string     `json:"executor"`
	Argv                []string   `json:"argv"`
	WorkingDir          string     `json:"working_dir"`
	EnvironmentDigest   string     `json:"environment_digest"`
	ToolchainVersion    string     `json:"toolchain_version"`
	ExitCode            int        `json:"exit_code"`
	StartedAt           time.Time  `json:"started_at"`
	FinishedAt          time.Time  `json:"finished_at"`
	ArtifactDigest      string     `json:"artifact_digest"`
	ArtifactPath        string     `json:"artifact_path"`
	Scope               string     `json:"scope"`
}
```

规则如下：

- 只有 `Provenance == runtime_observed` 且 `CandidateSnapshotID` 与当前待审查候选完全一致时，证据才可参与“通过”汇总。
- 一旦候选工作区中的相关文件发生修改，所有绑定旧 `CandidateSnapshotID` 的证据立即标为 `StatusStale`。
- `model_claimed` 只能作为说明文字展示，不能进入通过统计。

### 2.2 独立验证执行器与可扩展 `Verifier`

当前 `internal/agenttool/bash_tool.go` 返回的执行详情主要是 `exitCode`，不足以作为 Go 测试证据（例如 `go test` 可能命中构建缓存，或者正则表达式未匹配到任何测试仍返回退出码 0）。

`internal/verification` 定义可扩展的 `Verifier` 接口：

```go
package verification

import "context"

type Verifier interface {
	Kind() string
	Run(ctx context.Context, req VerifyRequest) ([]Evidence, error)
}
```

规划的验证器集合：

- MVP 实现：`GoTestVerifier`、`BuildVerifier`、`RaceVerifier`、`CLIContractVerifier`、`CustomCommandVerifier`。
- 后续按需扩展：`HTTPContractVerifier`、`BrowserVerifier`、`DatabaseMigrationVerifier`。

`GoTestVerifier` 统一执行：

```bash
go test -json -count=1 ./...
```

通过解析 JSON 事件流显式区分：包编译失败、测试失败、无测试文件、0 匹配、测试跳过、超时、执行器异常和正常完成。同时记录预期与实际测试集合：

```go
type TestLedger struct {
	ExpectedTests   []string `json:"expected_tests"`
	ExecutedTests   []string `json:"executed_tests"`
	PassedTests     []string `json:"passed_tests"`
	FailedTests     []string `json:"failed_tests"`
	SkippedTests    []string `json:"skipped_tests"`
	MissingTests    []string `json:"missing_tests"`
	UnexpectedTests []string `json:"unexpected_tests"`
}
```

### 2.3 对 v1 五处误判的修正

1. **禁止按测试通过数量或 AST 节点数排序**：新增 50 个弱测试或删除锁代码都能骗过这类指标。候选方案必须通过同一份冻结的外部验收集合对比。
2. **用覆盖率替代“调用方包有测试”**：包里有 100 个通过的测试，仍可能没有执行到本次修改的行。需要区分“包有测试”“测试通过”“覆盖率命中函数”“覆盖率命中修改行”和“验收条件通过”。Phase 1 先记录测试执行事实，接入 Go 覆盖率后再汇报路径覆盖。
3. **禁止无条件折叠“纯注释”变更**：在 `pigo` 中，`internal/agenttool/bash_proc_windows.go`、`internal/agenttool/bash_proc_unix.go`、`internal/remotecontrol/server.go` 和 `internal/builtinskills/manifest.go` 包含 `//go:build` 和 `//go:embed` 指令。它们语法上是注释，语义上决定编译目标和嵌入资源。批量重命名也可能改变导出 API 或协议字段。风险不确定时，一律默认展开。
4. **取消默认自动运行 `go test -race -count=5`**：Go Race Detector 典型开销为 5～10 倍内存和 2～20 倍时间。改用分级策略：分支筛选跑轻量测试，最终候选按验证计划执行一次 `-race`，只有高风险任务显式增加重复次数；不支持 `-race` 的平台记录为 `unsupported`。
5. **移出高成本低收益的审查装饰**：定向变异测试、默认意图聚类、PR Mermaid 图与 HTML 导出移出 MVP，进入 P2 数据驱动池。未来启用变异测试时，存活变异体只能描述为“未被当前测试集合检测到，需进一步确认”。

### 2.4 可信审查决策视图（`internal/review`）

`internal/review` 只消费 `verification.Evidence` 和 `workspace` 变更摘要，向人类展示哪些承诺已兑现、哪些风险仍未覆盖：

```text
任务：修复后台子 Agent 无法完全取消的问题
候选快照：cand-7b91（基线：base-4c10，证据版本一致）

验收条件                         状态
────────────────────────────────────────────────
原始问题可复现                    PASS
原始版本回归测试失败              PASS
修复版本回归测试通过              PASS
已有测试未被削弱                  未发现异常
后台进程能够被回收                PASS
普通跨 Turn 后台任务仍然可用       PASS
Windows 平台验证                  NOT RUN
最终代码与验证版本一致            PASS

风险与说明
  - 变更触及导出接口或编译指令：无
  - 剩余风险：Windows 进程回收行为未验证，长时压力测试未执行
  - 操作：a 批准并应用补丁 / r 输入批注返工 / d 查看 Diff / e 查看原始证据
```

在某一条验收条件或变更文件上按 `r` 输入批注后，批注连同对应符号上下文回流主循环，触发定向修改。修改后候选快照号变化，旧证据自动转为 `stale`，必须重新运行受影响的验证。

## 3. 特性二（Phase 2）：轻量、任务感知的语义上下文优化

### 3.1 定位收缩

编辑后返回类型错误和符号跳转已经被主流竞品覆盖。`internal/semantic` 不再定位为“全仓库代码智能”，收缩为**任务感知上下文优化（Task-aware Context Optimization）**。

单次语义查询尽量直接输出与当前任务相关的四类信息及 Token 估算：

```text
Relevant implementation
  BashTool.startBackground
  BashTool.Execute
  SubAgentTool.executeGoroutine

Behavioral constraints
  Background jobs intentionally survive a turn.

Related tests
  Existing background cancellation tests

Unverified assumptions
  Process descendants are terminated on cancellation.

Estimated context cost
  1,850 tokens
```

MVP 明确不做：全仓库 PageRank、SQLite 全量调用图、四语言统一 LSP 进程池、多分支共用可变 LSP Overlay。首期只聚焦 Go 文件与单工作区 `gopls`，保留现有 `grep`、`read`、`edit` 作为降级路径。

### 3.2 `internal/jsonrpc` 传输层改造（P0）

现有 `internal/jsonrpc/transport.go` 第 109 行使用 `bufio.NewScanner` 按换行符拆分消息，第 122 行附近会直接跳过 `resp.ID == nil` 的服务器通知。这与 LSP 3.17 规范要求的 `Content-Length` Header Framing、双向 RPC 和 `textDocument/publishDiagnostics` 通知分发不兼容。

改造方案如下，保留现有按行传输以免影响 MCP 和插件通信：

```text
internal/jsonrpc/
├── message.go
├── client.go
├── codec_line.go     # 保留既有按行分帧协议
├── codec_header.go   # 新增 Content-Length 分帧协议
└── dispatcher.go     # 支持双向 RPC 请求与 notification 分发

internal/semantic/lsp/
├── client.go
├── lifecycle.go      # initialize / initialized / shutdown / exit 与崩溃恢复
├── documents.go      # 文档打开、版本追踪、关闭
└── diagnostics.go    # 诊断收集与批次归档
```

同时支持能力协商（Capability Negotiation）、请求取消以及服务端异常退出后的状态重置。

### 3.3 语义可信度分级

仅用 `go/parser` 无法解析接口动态分派、泛型实例化、函数变量、方法值、反射、Build Tags 和平台专属实现。设计显式区分三个语义等级：

| 等级 | 实现技术 | 可承诺范围 |
| :--- | :--- | :--- |
| L0 | `go/parser` | 声明、签名、语法结构（Outline） |
| L1 | `go/packages` + `go/types` | 当前构建配置下的类型解析与静态引用 |
| L2 | SSA 与动态覆盖率 | 潜在调用关系扩展与实际执行路径 |

`BlastReport` 必须显式携带不确定性信息：

```go
type BlastReport struct {
	ChangedSymbols []SymbolRef
	AffectedTests  []TestRef
	Confidence     Confidence // "low" | "medium" | "high"
	Unresolved     []Reference
	Incomplete     bool
	BuildContext   BuildContext
}
```

**铁律：`blast_radius` 只用于决定先运行哪些测试，绝不单独决定哪些测试永远不用运行。**

### 3.4 编辑批次与 Delta Diagnostics 一致性

v1 简单的 `current_diags - baseline_diags` 集合相减存在四类问题：文件头部插入行导致旧错误行号漂移被误判为新增、LSP `publishDiagnostics.version` 可选导致旧诊断覆盖新状态、多文件重构中间态产生大量噪音、超时 `pending` 与零错误硬门槛自相矛盾。

v2 引入编辑批次（`EditBatch`）机制：

```text
BeginEditBatch
    Edit file A
    Edit file B
    Edit file C
EndEditBatch
    Run diagnostics (按内容版本与批次号归档)
```

每份诊断结果同时记录：

- 相对任务初始版本的诊断变化。
- 相对上一编辑批次的诊断变化。
- 当前诊断对应的内容版本、分析范围与完整性标记。
- 状态区分：`complete`、`pending`、`unknown`、`stale`。

`pending`、`unknown` 和 `stale` 均不得解释为“零新增错误”。

### 3.5 统一文件修改入口与 `ExtraRoots` 修复（P0）

当前 `internal/agenttool/edit_tool.go`（第 120 行）和 `internal/agenttool/write_tool.go`（第 111 行）各自直接调用 `t.Snap.Record(full)` 与 `os.WriteFile`，缺少版本校验、冲突检测和统一通知。此外，`internal/cli/run/run.go` 第 319 行和第 363 行向 `WriteTool` 和 `EditTool` 传入了包含 Skills 目录的 `ExtraRoots`，只修改 `Root` 不足以防止写入候选工作区之外的受信任目录。

v2 抽象统一的 `Workspace Mutation Service`：

```text
EditTool ────────┐
WriteTool ───────┤
SemanticEdit ────┼── Workspace Mutation Service
PatchApply ──────┘           │
                             ├── 读写分离权限检查（显式区分 ReadableRoots / WritableRoots）
                             ├── 文件版本与基线冲突检查
                             ├── 快照与恢复日志记录
                             ├── 文件写入
                             ├── 语义诊断失效通知
                             └── Evidence 失效通知（强制执行不变量 I3）
```

`semantic_edit` 必须经过既有的 `--allowed-tools`/`--disallowed-tools` 准入控制和审批流程。

### 3.6 LSP 资源管理

- **独占工作区**：主工作区独占长生命周期 `gopls`，禁止多个并发分支共享同一份可变 Overlay。
- **监控替代单一数量限制**：仅限制打开文档 LRU（64 个）或实例数量无法限制 `gopls` 的类型分析和依赖索引内存。需要同时观测 RSS、启动耗时、诊断队列深度和退出回收状态；超过配额的分支排队或降级到编译器与定向测试。

## 4. 特性三（Phase 3 & 4）：不可变基线工作区、可靠恢复与假设优先投机搜索

### 4.1 命名与边界分层

原 `internal/sandbox` 更名为 `internal/workspace`，与 `docs/sandboxing.md` 严格区分三个概念：

| 层次 | 保证范围 | 实现位置 |
| :--- | :--- | :--- |
| `Workspace Copy` | 工作区文件副本，方便并行修改与比较 | `internal/workspace` |
| `Recoverable Workspace` | 可恢复、可检测冲突的文件与会话状态 | `internal/workspace` |
| `Execution Sandbox` | 进程、文件权限、网络与资源隔离 | `docs/sandboxing.md`（Docker 等容器） |

`internal/agenttool/bash_tool.go` 第 321 行仅设置 `cmd.Dir`，无法阻止绝对路径写入、环境变量忽略、数据库或外部网络副作用。因此 `internal/workspace` 不再承诺“零污染”，也不再使用以下两个错误设计：

- 删除“将可变主工作区作为 OverlayFS `lowerdir`”（Linux 内核文档明确禁止在挂载期间修改 `lowerdir`，属未定义行为）。
- 删除“只读符号链接共享 `node_modules`/`.venv`”（目标目录可写时，符号链接不提供只读语义）。

### 4.2 不可变基线与后端策略

MVP 暂不优先实现跨平台 APFS/reflink CoW，先基于现有 `internal/swarm/workspace.go` 演进 `git worktree` 后端。真实性能剖析证明工作区准备占端到端耗时显著比例后，再按 P2 条件引入 CoW 优化。

同时必须先定义基线语义，再定义后端。当前 `internal/swarm/workspace.go` 从 `HEAD` 创建具名分支，不包含用户的 staged、unstaged 和 untracked 改动。v2 定义统一的不可变 `Workspace Baseline`：

```text
BaseCommit
  + Index State
  + Tracked Working Tree Changes
  + Selected Untracked Files（显式过滤凭据、大构建产物与本地缓存）
  + Explicit Runtime Inputs
  = Workspace Baseline
```

关键规则：

- 所有候选分支必须从同一份冻结基线派生（满足不变量 I1）。
- 最终补丁必须计算 `Candidate - Workspace Baseline`，而非 `Candidate - HEAD`。
- 禁止在每次 Fork 时对整个仓库计算全量 SHA-256。同一任务共享不可变基线，复用已知 Git 对象身份，仅对 dirty 和选中的 untracked 文件按需计算摘要。

### 4.3 多文件补丁应用与 `PatchSet` 补全（P0）

单文件临时文件加 `rename` 不能保证多文件变更的原子可见性，也不能消除校验与覆盖之间的 TOCTOU 窗口。v2 取消最高分自动 `Commit`，改为可恢复的显式补丁应用流程：

```text
Freeze Candidate
    ↓
Generate Patch
    ↓
Preflight Conflict Check
    ↓
Review / Approval
    ↓
Apply With Recovery Journal
    ↓
Verify Applied State
```

若用户在应用前手动修改了同一文件，流程中止并提示冲突；若用户选择三方合并，合并结果视为新的候选版本，原有证据自动失效并要求重新验证。

`PatchSet` 必须完整表达以下变更类型：

- 新增、修改、删除与重命名（Rename）。
- 文件权限（Mode）变化与符号链接（Symlink）目标变化。
- 二进制文件内容变化。
- 文件与目录相互替换等类型变化。
- 修改前与修改后的内容身份摘要。

### 4.4 后台任务工作区级所有权（P0）

当前 `internal/agenttool/bash_tool.go` 第 372 行使用 `context.WithCancel(context.Background())` 启动后台任务，使其脱离 Turn 生命周期。若直接取消 Worker 并删除目录，会产生孤儿进程、端口泄漏甚至继续修改候选目录。

依托 `internal/cli/run/run.go` 第 313 行已有的共享 `BashJobStore`，建立四级上下文所有权：

```text
SessionContext
    └── WorkspaceContext
            ├── WorkerContext
            │       └── TurnContext
            ├── BackgroundJobs
            ├── LSPProcesses
            └── VerificationJobs
```

后台任务允许跨 Turn 存活，但必须绑定到 `WorkspaceContext`。销毁工作区时严格按以下顺序执行：

```text
停止接收新任务
    ↓
取消 Worker
    ↓
停止该工作区拥有的全部后台 Job
    ↓
等待进程及其子进程退出
    ↓
关闭 LSP 与文件监听
    ↓
清理工作区目录
```

### 4.5 可靠的“工作区文件与会话恢复”（升级 `/rewind`）

产品名称由“全状态时光机”调整为**工作区文件与会话恢复**，明确说明数据库写入、外部 API 请求和远端状态不在恢复范围内。

同时修复现有实现的三处缺陷：

1. `internal/agenttool/file_snapshot.go` 第 79 行把所有 `os.Stat` 错误都当作“文件原本不存在”，需区分 `os.ErrNotExist` 与权限/IO 错误。
2. `internal/agenttool/file_snapshot.go` 第 173 行部分文件恢复失败后仍截断恢复点列表，需保留未完全恢复的记录。
3. `internal/cli/repl/rewind.go` 第 71 行在文件恢复产生警告后仍可能切走对话叶节点，需在失败时给出明确中止或确认策略，避免文件状态与会话状态分裂。

此外，恢复必须遵循事前快照原则：进入受保护的 Turn 前先建立基线状态，不能在修改发生后再“按需克隆”。`internal/runtime/checkpoint.go` 继续只负责无限上下文的会话前缀摘要，不承担文件快照职责；会话元数据只保存对应的快照引用 ID。

### 4.6 假设证伪优先的投机搜索（`internal/speculate`）

> V4 实现说明。当前入口是 [`pigo behavior compete`](pigo-2077.html#competition)，由 `internal/review/competition.go` 调度。支持已有 Git 候选、单轮模型生成和独立运行证据裁决。[V4.1–V4.5](pigo-2077.html#advanced-competition) 已接入反例搜索、多轮开发、显式工程约束、候选融合与自适应调度。以下为早期设计，自动假设搜索、`--speculate` 与 `[speculate]` 仍未启用。

针对 v1 中“同模型并行 3 路失败高度相关、弱测试奖励坏补丁、Early Stop 提前杀掉正确修复”三个问题，v2 重构投机搜索流程：

```text
用户问题
    │
    ▼
建立可复现失败与冻结验收条件
    │
    ▼
生成相互竞争的根因假设
    ├── H1：锁顺序导致死锁
    ├── H2：取消信号丢失
    └── H3：后台 goroutine 泄漏
    │
    ▼
低成本探针与反例验证（共享已验证事实，避免重复读代码）
    ├── 证伪 H1
    ├── 保留 H2
    └── 保留 H3
    │
    ▼
仅为未被证伪的假设生成候选补丁（默认最多 2 个分支）
    │
    ▼
独立 Verifier 执行冻结的验收条件
    │
    ▼
输出分支差异报告，由人类批准合入或报告证据不足
```

执行约束：

- **配置受控触发**：取消“连续失败 2 次自动投机”，也不再提供独立的 `/speculate` 斜杠命令，由 `[speculate]` / `--speculate` 控制并由 `internal/speculate` 引擎调度。
- **共享任务预算**：替代单一的 `max_turns_per_branch`，并强制为最终验证预留预算：

```go
type Budget struct {
	MaxInputTokens  int64         `json:"max_input_tokens"`
	MaxOutputTokens int64         `json:"max_output_tokens"`
	MaxCostUSD      float64       `json:"max_cost_usd"`
	MaxWallTime     time.Duration `json:"max_wall_time"`
	MaxToolCalls    int           `json:"max_tool_calls"`
	MaxParallelism  int           `json:"max_parallelism"`
}
```

预算分配关系：`Task Budget = Planning + Exploration + Branch A + Branch B + Reserved Verification`。即使分支全部耗尽预算，仍保证有资源执行最终验证和生成报告。

## 5. 精简配置开关与生命周期规则

### 5.1 MVP 配置示例

沿用 `internal/cli/config/config.go` 的嵌套 TOML 表、`*bool` 三态字段和 `CLI Flag > 环境变量 > config.toml > 内置默认值` 优先级。MVP 只开放用户可理解的最小配置集，其余参数使用内部默认值：

```toml
[semantic]
enabled = false       # 关闭时不建索引、不启 LSP、不注册语义工具

[workspace]
mode = "direct"       # direct | worktree

[speculate]
enabled = false       # 投机搜索开关；开启时要求 workspace.mode = "worktree"
max_branches = 2      # 默认 2 个分支

[review]
enabled = false       # 关闭时不挂载验证证据采集与审查引擎（无内置 /review 斜杠命令）
level = "standard"    # minimal | standard | thorough
```

### 5.2 配置依赖与降级矩阵

| 配置组合 | 明确行为 |
| :--- | :--- |
| `semantic=false`、`speculate=true` | 允许运行；分支裁决使用编译器和独立测试验证器，跳过 LSP 诊断项 |
| `semantic=false`、`review=true` | 允许运行；证据展示与风险检测正常启用，缺少符号级上下文时回退到文件级 Diff |
| `workspace.mode="direct"`、`speculate=true` | 启动校验与 `pigo doctor` 报错，拒绝在主工作区并发运行多分支 |
| `review=false`、`speculate=true` | 内部仍执行验证器完成分支裁决，不持久化审查报告 |
| `semantic=true` 但本机无 `gopls` | 启动警告并自动降级为 L0（`go/parser`）Outline，不中断会话 |
| `review.level="standard"` | 运行基础编译与目标测试（无缓存），不默认跑多轮 `-race` |
| `review.level="thorough"` | 额外执行验证计划要求的 `-race` 和扩展边界检查 |
| 任务运行中修改任意开关 | 不做运行中热撕裂；工作区模式、预算与后端在任务开始时冻结，工具注册与资源开关在下一任务或下一会话生效 |

### 5.3 控制入口与灰度策略

1. **持久化配置**：`~/.config/pigo/config.toml`（遵守 `$XDG_CONFIG_HOME`）。
2. **TUI 配置面板**：复用 `internal/cli/config/io.go` 中的 `UpdateBool(path, keyPath, value)` 写入配置，并在界面明确提示“下一任务/会话生效”。
3. **CLI Flag**：支持 `--review`、`--no-semantic`、`--workspace=worktree`、`--speculate` 等单次覆盖参数。
4. **`pigo doctor` 体检**：在 `internal/cli/doctorcmd/doctorcmd.go` 中检查 `speculate` 与 `workspace.mode` 的依赖冲突、`gopls` 可用性以及数值范围。

所有新子系统在 MVP 开发期默认关闭（`false` / `"direct"`），待通过第 6.4 节评测门槛后再逐步调整默认值。

## 6. 立项门禁、实施路线与评测方案

### 6.1 P0：立项前必须完成的设计前提

| ID | 工作项 | 验收标准 |
| :--- | :--- | :--- |
| P0-01 | 建立真实任务评测集 | 可重复对比原版 `pigo` 与新方案 |
| P0-02 | 定义 `Task`、`Baseline`、`Candidate`、`Evidence` 身份 | 任意证据可追溯到确切候选版本 |
| P0-03 | 建立独立验证计划 | `Worker` 无法修改正式验收条件 |
| P0-04 | 设计统一文件修改入口 | `Edit`、`Write`、`SemanticEdit` 共享权限与版本策略 |
| P0-05 | 明确工作区隔离边界 | 文档与代码均不承诺无法实现的零污染 |
| P0-06 | 设计工作区资源所有权 | 取消分支后无后台进程与子进程遗留 |
| P0-07 | 重写补丁应用语义 | 冲突即停，默认不自动覆盖用户修改 |
| P0-08 | 拆分 JSON-RPC 传输设计 | 支持 `Content-Length` 分帧、双向 RPC 与通知分发 |
| P0-09 | 建立共享预算模型 | 可限制 Token、费用、时间、工具调用与并发，并预留验证预算 |
| P0-10 | 完善配置依赖与降级矩阵 | 所有有效组合均有一致行为 |

### 6.2 Phase 1～4 实施路线

| 阶段 | 核心交付 | 完成标准 |
| :--- | :--- | :--- |
| **Phase 1：可信验证与携证审查** | 基线与候选版本标识、`go test -json -count=1` 结构化执行器、回归测试前后对比、证据自动失效、测试削弱风险检测、`internal/review` 决策包（文本与 JSON 渲染；无内置 `/review` 斜杠命令） | 能明确回答：改了什么、为什么改、原问题是否复现、哪些测试真实执行、结果是否对应最终代码、还有什么未验证 |
| **Phase 2：轻量语义上下文优化** | `internal/jsonrpc` 拆分 header framing 与通知分发、Go 文件/包 L0 Outline、带 Token 预算的任务上下文查询、单工作区 `gopls` 客户端、批次诊断、版本保护符号编辑、测试优先级建议 | 在真实 Go 跨文件任务中降低探索成本，且 `pending`/`stale` 不被误判为零错误 |
| **Phase 3：不可变基线工作区与可靠恢复** | 基于 `git worktree` 的冻结基线、dirty/untracked 基线策略、完整 `PatchSet` 与恢复日志、冲突预检、后台任务 `WorkspaceContext` 所有权、修复 `/rewind` 三处既有缺陷、异常退出清理 | 覆盖 `bash` 修改与大文件回滚；取消或崩溃后无孤儿后台进程；不静默覆盖用户修改 |
| **Phase 4：双分支投机搜索** | 竞争根因假设与低成本证伪探针、共享事实、默认 2 分支、共享预算与预留验证预算、独立验证器裁决、分支差异报告与人工批准合入（配置 `[speculate]` / `--speculate` 控制，无独立 `/speculate` 斜杠命令） | 在相同总预算下，双分支策略优于单分支深入分析方案 |

### 6.3 P2：数据驱动准入池

以下能力不进入 MVP，只有满足对应触发条件后才启动开发：

| 项目 | 准入条件 |
| :--- | :--- |
| APFS `Clonefile` | 真实剖析显示工作区准备占端到端耗时显著比例 |
| Linux `reflink` | Linux 用户存在可测量的分叉耗时瓶颈 |
| SQLite 持久化索引 | 重复解析耗时成为明确瓶颈 |
| SSA 调用图 | L1 类型引用无法满足测试优先级准确度目标 |
| 多语言 LSP 进程池 | Go 版本的实际收益已通过评测验证 |
| 自动投机搜索 | 能可靠预测哪些任务值得投入额外预算 |
| 定向变异测试 | 实测证明能捕获常规验证遗漏的真实缺陷 |
| 意图聚类 | 用户测试证明能进一步缩短人工审查时间 |
| PR Mermaid 图与 HTML 导出 | 用户明确提出跨工具分享验证报告的需求 |

### 6.4 真实任务评测与消融实验

建议利用 `pigo` 历史 Bug 与外部真实 Go 项目构建首批 100 个任务评测集，并保留独立的隐藏验收测试（禁止候选 Agent 针对评测答案修改）：

| 任务类型 | 数量 |
| :--- | ---: |
| 单文件 Bug 修复 | 15 |
| 跨文件 Bug 修复 | 20 |
| 并发与资源生命周期问题 | 15 |
| API 兼容性修改 | 10 |
| 多包重构 | 10 |
| 历史测试不完整的 Bug | 10 |
| 已有未提交修改的工作区任务 | 10 |
| 已有测试失败的仓库任务 | 5 |
| 需求含糊或无法完成的任务 | 5 |

实验矩阵分为两组：固定模型与预算的**架构收益实验**（A～F），以及各产品使用推荐工作流的**产品竞争实验**（G～I）：

- A：当前 `pigo`
- B：A + `semantic`
- C：A + `verification` / `review`
- D：A + `semantic` + `verification` / `review`
- E：D + 双分支 `speculate`
- F：E + CoW 后端（P2）
- G：Claude Code
- H：Codex
- I：AGY

每个任务多次运行并记录方差，避免把模型升级收益误判为架构贡献。

建议初始发布门槛（待实测验证）：

| 指标 | 目标 |
| :--- | :--- |
| 真实任务成功率 | 较原版提升至少 5 个百分点 |
| 错误宣称完成率 | 较原版降低至少 50% |
| 单次成功任务成本 | 不高于原版 |
| 人工审查时间 | 中位数下降至少 25% |
| 语义探索 Token | 中位数下降至少 30% |
| LSP 热态响应 | P95 小于 1 s |
| 用户已有修改静默丢失 | 可靠性测试中为 0 次 |
| 过期证据显示为有效 | 一致性测试中为 0 次 |
| 分支取消后后台任务泄漏 | 生命周期测试中为 0 次 |

投机搜索附加经济性门槛：在相同总预算下，双分支策略的成功率与成本表现必须优于单分支使用同等预算深入分析和修复的结果。
