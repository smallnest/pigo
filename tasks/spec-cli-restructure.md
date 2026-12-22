# SPEC: 重构 cmd/pigo 到 internal/cli 及子包

> Technical specification derived from: `tasks/prd-cli-restructure.md`
> Generated: 2026-07-28 | Target branch: `master` | Module: `github.com/smallnest/pigo`

## 1. Summary

### 1.1 What This SPEC Covers
将 `cmd/pigo`（`package main`，50 文件 / ~10.7K 行）的全部领域逻辑按功能迁移到新建的 `internal/cli` 及其子包与已有 `internal/*` 包，并在迁移中通过 **根 `internal/cli` 包定义接口（1B）** 打破 repl ↔ 命令子包的循环依赖。`cmd/pigo/main.go` 最终仅保留 `main()`、`cliOptions`、flag 定义、`dispatch`、version 元数据。全程不改变对外 CLI 行为。

### 1.2 PRD Reference
- Source: `tasks/prd-cli-restructure.md`
- User Stories covered: US-001 ~ US-014
- Functional Requirements covered: FR-1 ~ FR-12

### 1.3 Design Decisions Summary
| Decision | Choice | Rationale |
|----------|--------|-----------|
| 打破 repl↔command 循环 (1B) | 根 `internal/cli` 定义 `Host`/`Editor` 接口；`replDeps` 留在 `cli/repl` 并实现 `Host` | 用户选 1B；命令依赖接口而非具体类型，`repl`->{goal,btw,status}，{goal,btw,status}->`cli`，无环 |
| 共享类型归属 | `liveRunConfig`->`cli.LiveConfig`；`TelemetryHolder`->`cli.TelemetryHolder`（4B） | 被 ≥3 子包经 `Host` 访问，须位于双方都不反向依赖的根包 |
| provider 解析 (2A) | `resolveProvider`/`resolveNamedProvider`/`resolveBaseURL`->`internal/provider`（注入 `os.Getenv`）；`printProviderHelp`->`internal/cli` | 解析是 provider 逻辑；help 是 CLI 输出 |
| 测试策略 (3A) | 全部 `*_test.go` 转为子包测试；共享 helper 入 `internal/cli/testutil` | 用户选 3A；消除 `package main` 白盒耦合 |
| trust (4B) | `cmd/pigo/trust.go` 全部并入 `internal/trust` | 用户选 4B；`internal/trust` 新增 `runtime`/`agentcore` 依赖 |
| telemetry (4B) | `telemetry_state.go` 全部并入根 `internal/cli` | 用户选 4B；`TelemetryHolder` 为 `Host` 共享状态 |
| 增量交付 (6B) | 13 步顺序，每步独立绿 | 自底向上依赖序，每步可独立 PR |

---

## 2. Architecture

### 2.1 System Context
pigo 是单二进制 CLI。`cmd/pigo` 为入口，`internal/*` 为分层领域包。本次在 `internal/` 下新增 `cli` 子树承载原 `main` 包的 CLI 编排逻辑，`cmd/pigo` 退化为薄入口。`internal/cli` 受 Go `internal` 规则保护，仅本 module 可导入。

### 2.2 Component Design

**根包 `internal/cli`（`package cli`）--契约与共享类型层**
- `doc.go`：包用途、子包布局、命名约定
- `Host` 接口：命令子包访问 REPL 会话与运行能力的契约（见 §4.1）
- `Editor` 接口：`btw` 侧线程读取输入的契约（`cli/repl` 的 `replLineEditor` 实现）
- `LiveConfig` 结构体：原 `liveRunConfig`，被 goal/btw/status 经 `Host.Live()` 共享
- `TelemetryHolder`：原 `telemetry_state.go` 全量迁入（4B）

**子包**
- `cli/ui`：color/markdown/imageref（叶子）
- `cli/config`：配置文件加载/覆盖（`config_file.go`）、baseurl 中非 provider 部分
- `cli/run`：运行装配（`setupAgentEnv`/`newRunConfig`/`agentEnv`/`builtinTools`/`toolRegistry`/`todoReminders`/`readableExtraRoots`/`skillsDir`/`resolveThinkingLevel`）
- `cli/headless`：`headless_session.go`、`subagent_rpc.go`、print/stream 驱动、`printSessions`/`mostRecentSessionID`、`parseOutputMode`
- `cli/repl`：`repl.go`、`interactive.go`、`line_editor.go`；`replDeps` 留此并实现 `cli.Host` 与 `cli.Editor`
- `cli/goal`、`cli/btw`、`cli/status`：命令实现，入参为 `cli.Host`（btw 额外入 `cli.Editor`）
- `cli/pkgcmd`：包管理子命令
- `cli/testutil`：跨子包共享测试 helper（`newTestDeps`/`writePrompt` 等）

**并入已有包**
- `internal/provider`：吸收 `resolveProvider`/`resolveNamedProvider`/`resolveBaseURL`（`os.Getenv` 改为可注入参数）
- `internal/trust`：吸收 `cmd/pigo/trust.go` 全部（首次启动提示、`/trust` 注册、工具调用确认、`sideEffectTools`）

### 2.3 Module Interactions（依赖 DAG，无环）

```
                    agentcore / agenttool / runtime / provider / session / trust / plugin / compaction / clipboard / pkgmgr / builtinskills
                                              ▲
                                              │ (接口类型引用)
                                   ┌──────────┴───────────┐
                                   │  internal/cli (根)   │  Host / Editor / LiveConfig / TelemetryHolder
                                   └──────────▲───────────┘
                                              │
        ┌────────────┬────────────┬───────────┼────────────┬────────────┐
   cli/ui      cli/config     cli/run     cli/headless   cli/repl ──┬──► cli/goal
                                                      │  (实现 Host)  ├──► cli/btw
                                                      │              └──► cli/status
                                                      ▼
                                            (cmd/pigo/main.go 调用 cli/run, cli/repl, cli/headless, cli/config, internal/provider, internal/trust)
```

依赖方向严格自底向上：`cli/{goal,btw,status}` -> `cli`（接口）；`cli/repl` -> `cli` + `cli/{goal,btw,status}`；`cli` 不导入任何 `cli/*` 子包 -> **无环**。`cli.Host` 引用的类型（`*agentcore.AgentContext`、`*agenttool.GoalState`、`*runtime.SlashRegistry`、`*trust.Manager`、`*provider.CredentialStore`、`session.SessionHeader`、`*agenttool.ToolRegistry`、`*runtime.ReminderRegistry`）均来自比 `cli` 更底层的包，不引入反向依赖。

### 2.4 File Structure

```
cmd/pigo/
  main.go                 [MODIFY] 仅保留 main()/cliOptions/flag/dispatch/version；调用 internal/cli/* 与 internal/provider
  (其余 *.go 全部迁出/删除)

internal/cli/
  doc.go                  [NEW] 包文档 + 约定
  host.go                 [NEW] Host / Editor 接口
  liveconfig.go           [NEW] LiveConfig（原 liveRunConfig）
  telemetry.go            [NEW] 原 cmd/pigo/telemetry_state.go 全量
  testutil/               [NEW] 共享测试 helper
  ui/    color.go markdown.go imageref.go            (+_test.go)
  config/ config_file.go baseurl.go(非 provider 部分) (+_test.go)
  run/    run.go(装配部分) main.go 的工具装配 helper   (+_test.go)
  headless/ headless_session.go subagent_rpc.go run.go 的 print/stream/会话列举 (+_test.go)
  repl/   repl.go interactive.go line_editor.go      (+_test.go)
  goal/   goal.go                                     (+_test.go)
  btw/    btw.go btw_config.go                        (+_test.go)
  status/ status.go                                    (+_test.go)
  pkgcmd/ pkgcmd.go                                    (+_test.go)

internal/provider/   [MODIFY] 吸收 resolveProvider/resolveNamedProvider/resolveBaseURL
internal/trust/      [MODIFY] 吸收 cmd/pigo/trust.go 全部
```

---

## 3. Data Model（类型与结构迁移）

### 3.1 类型迁移
| 原位置（cmd/pigo） | 新位置 | 新名 | 说明 |
|---|---|---|---|
| `replDeps` struct | `cli/repl`（不动） | `replDeps` | 留在 repl，新增 accessor 方法实现 `cli.Host` |
| `liveRunConfig` struct | `internal/cli` | `LiveConfig` | 导出；字段不变 |
| `TelemetryHolder`/`cumulativeTelemetry` | `internal/cli` | 同名 | 4B 全量迁入 |
| `interactiveOptions` | `cli/repl` | `Options`（导出） | 供 `dispatch` 构造 |
| `agentEnv` struct | `cli/run` | `Env`（导出） | 装配产物 |
| `cliOptions` | `cmd/pigo`（不动） | `cliOptions` | 3B 保留 |
| `replLineEditor` | `cli/repl`（不动） | `replLineEditor` | 实现 `cli.Editor` |
| `sideEffectTools` | `internal/trust` | `SideEffectTools`（导出） | 4B |

### 3.2 `cli.Host` 接口（1B 核心）
基于 §2 扫描的字段并集（goal/btw/status 实际访问的 `deps.*`）定义：

```go
// Host is the contract command packages (goal/btw/status) use to access the
// REPL's shared session state and run agent turns, without depending on the
// concrete replDeps (which stays in package repl). replDeps implements Host.
type Host interface {
    // run a turn (wraps streamRun); persists messages and advances curLeaf.
    StreamRun(ctx context.Context, out io.Writer, prompt string) error

    // session state
    AgentCtx() *agentcore.AgentContext
    Header() session.SessionHeader
    Cwd() string
    CurLeaf() string
    SetCurLeaf(string)
    Persisted() int
    SetPersisted(int)

    // run environment
    Live() *LiveConfig
    Reg() *agenttool.ToolRegistry
    Creds() *provider.CredentialStore
    Slash() *runtime.SlashRegistry
    Reminders() *runtime.ReminderRegistry
    Trust() *trust.Manager
    Telemetry() *TelemetryHolder
    Goal() *agenttool.GoalState
    Notifier() func(agentcore.AgentEvent)

    // side-thread state (btw)
    LastBtw() *agentcore.AgentContext
    SetLastBtw(side *agentcore.AgentContext, base int)
    LastBtwBase() int

    // shared i/o for confirmation prompts
    In() *bufio.Reader
    ConfirmMu() *sync.Mutex
}

// Editor abstracts line input for /btw side threads; replLineEditor implements it.
type Editor interface {
    ReadLine() (string, error)
    // ... 仅 btw 实际调用的方法子集
}
```

`setCancel func(context.CancelFunc)` 仍作为参数传入 `RunGoal`/`RunBtw`（与现状一致），不进接口。

### 3.3 Migration Plan
逐子包迁移，每步：移动文件 -> 改 `package` 声明 -> 改导入路径 -> 更新 `cmd/pigo` 与兄弟包调用点 -> 删除原文件 -> 转换测试包 -> `go build/test/vet` 绿。无数据/格式迁移，无回滚风险（纯代码移动 + git 历史）。

---

## 4. API Design（Go 包导出 API）

### 4.1 关键导出契约
| 包 | 导出符号 | 签名要点 | 调用方 |
|---|---|---|---|
| `cli` | `Host`, `Editor` | 见 §3.2 | goal/btw/status/repl |
| `cli` | `LiveConfig` | 结构体（原 liveRunConfig 字段） | repl/goal/btw/status |
| `cli` | `TelemetryHolder` | `New/Fold/Reset/Last/Cumulative*/Latest*` | repl/status |
| `cli/ui` | color/markdown/imageref 导出函数 | 保持现有签名 | repl/headless/status |
| `cli/config` | `LoadFile`/`Apply`/`Path`/baseurl helper | 原 `loadFileConfig`/`applyFileConfig`/`fileConfigPath` 导出化 | main.go |
| `cli/run` | `SetupEnv`/`NewConfig`/`Env`/`ResolveThinkingLevel` | 原 `setupAgentEnv`/`newRunConfig`/`agentEnv` 导出化 | main.go/headless/repl |
| `cli/headless` | `RunPrint`/`RunStream`/`RunSubAgentRPC`/`PrintSessions`/`MostRecentSessionID`/`ParseOutputMode` | 原函数导出化 | main.go(dispatch) |
| `cli/repl` | `Run(opts Options) error` | 原 `runInteractive` 导出化 | main.go(dispatch) |
| `cli/goal` | `RunGoal(setCancel, out, host Host, line string)` | 入参 `cli.Host` | repl |
| `cli/btw` | `RunBtw(setCancel, out, host Host, ed Editor, line string)` | 入参 `Host`+`Editor` | repl |
| `cli/status` | `Run(out, host Host)` | 入参 `Host` | repl |
| `cli/pkgcmd` | `Subcommands map[string]bool`/`Run(name, args, out, errOut) int` | 原 `packageSubcommands`/`runPackageCommand` 导出化 | main.go |
| `internal/provider` | `Resolve(model, baseURL, protocol, name string, env func(string)string) (Provider, string, error)` | 原 `resolveProvider`，`os.Getenv` 注入 | main.go |
| `internal/provider` | `ResolveNamed(...)` / `ResolveBaseURL(...)` | 原 `resolveNamedProvider`/`resolveBaseURL` 导出化 | provider 内部 |
| `internal/trust` | `EstablishTrust`/`EnsureTrustPrompt`/`RegisterCommand`/`BeforeToolCall`/`ConfirmToolCall`/`SideEffectTools` | 原 `cmd/pigo/trust.go` 导出化 | repl/run |

### 4.2 行为不变性
所有导出函数的行为与原 `package main` 私有函数逐字节等价（仅可见性/包路径变化）。`--help` 输出由 `printProviderHelp` 迁移后保持字节级一致。

### 4.3 Breaking Changes
**无对外破坏**：CLI flags、退出码、输出、文件格式均不变。**模块内**：原 `package main` 私有符号消失，但无外部导入者（`main` 包不可被导入）。`internal/provider`/`internal/trust` 新增导出符号为纯新增，不破坏既有 API。

---

## 5. Business Logic

### 5.1 核心算法（不变）
本次为结构迁移，不改变任何算法：provider 解析优先级、REPL 循环、`/goal` 自主续接守卫（`goalMaxAutomaticTurns`/`goalMaxNoProgress`）、`/btw` 侧线程、`/status` 渲染、信任提示流、遥测累加。仅改变符号的包归属与可见性，以及命令子包通过 `cli.Host` 访问 REPL 状态的方式（原直接字段访问 -> 接口方法调用，语义等价）。

### 5.2 验证规则
- `cli.Host` 的 accessor 方法返回值须与原字段访问语义等价（同一指针/值）
- `StreamRun` 须在执行后与原 `streamRun` 一样推进 `curLeaf`/`persisted` 并持久化
- `internal/provider.Resolve` 注入的 `env` 参数默认为 `os.Getenv`，行为不变

### 5.3 边界情况
- `replDeps` 字段 `lastBtw`/`lastBtwBase` 须成对读写 -> `SetLastBtw(side, base)` 原子设置
- `notifierHandle()` 当前为值接收者方法 -> `Notifier()` 保持同等语义（返回当前快照回调）
- `internal/trust` 吸收 CLI 提示后，`bufio.Reader`/`io.Writer`/`*sync.Mutex`/`runtime.SlashRegistry` 成为新依赖，须确认 `internal/runtime` 不反向导入 `internal/trust`（已确认：runtime 不依赖 trust）

---

## 6. Error Handling
错误处理语义不变：`dispatch` 仍负责退出码映射（0 成功 / 1 一般失败 / 2 用法错误），各子包函数返回 `error` 由 `dispatch` 统一 `fmt.Fprintf(errErr, "pigo: %v\n", err)` 后映射。无新增错误路径。

---

## 7. Security
无安全面变化。信任逻辑（首启提示、工具调用确认、`sideEffectTools` 门控）整体迁入 `internal/trust`，行为逐字节保留；`--approve`、会话信任、遗忘决策路径不变。

---

## 8. Performance
无性能影响：接口方法调用替代字段访问的开销可忽略（且 `replDeps` 实现接口时 Go 编译器通常能去虚化或内联）。无新分配热点。构建时间因包数增加略增，可忽略。

---

## 9. Testing Strategy

### 9.1 单元测试
每个子包的 `*_test.go` 转为该包测试（3A）。`cli/goal`/`cli/btw`/`cli/status` 的测试用 `cli.testutil.NewTestDeps`（或 fake `cli.Host`）构造依赖，不再依赖 `package main`。`cli/repl` 测试直接构造 `replDeps`（包内白盒）。

### 9.2 共享测试支持
`internal/cli/testutil` 承载跨子包 helper：`newTestDeps`（6 处）、`writePrompt`（4 处）、`writeConfig`/`writeSkill`/`editorWithInput`/`editorWithOutput`/`newTrustManager`/`isolateConfig`/`textUser`/`textAssistant`/`reply`/`snapshotMessages`/`seedMainContext` 等被 ≥2 文件复用者。仅被单一文件使用的 helper 随该文件迁移。

### 9.3 端到端覆盖
3A 不保留 `package main_test`。原 e2e（`status_e2e_test.go`/`btw_isolation_test.go`/`headless_session_test.go`）转为对应子包测试；需二进制级驱动的场景由 `cmd/pigo/main.go` 的 `dispatch` 经各子包导出函数覆盖（构造 `cli/run.Env` + 调 `cli/headless.RunPrint` 等），不再走 `os.Exec` 整二进制。

### 9.4 验收准则映射
| US/FR | 测试 | 类型 | 描述 |
|---|---|---|---|
| US-002 | `cli/ui/*_test.go` | unit | color/markdown/imageref 行为不变 |
| US-003 | `cli/config/*_test.go` | unit | 配置覆盖优先级（CLI>file>default） |
| US-004 | `internal/provider/*_test.go` | unit | 解析优先级 + `--help` golden |
| US-005 | `cli/run/*_test.go` | unit | `SetupEnv`/`NewConfig` 装配 |
| US-006 | `cli/headless/*_test.go` | unit | print/stream/subagent/session-list |
| US-007 | `cli/repl/*_test.go` | unit | REPL 循环/SIGINT/会话持久化 |
| US-008 | `cli/goal/*_test.go` | unit | `/goal` 状态机 + 守卫（经 fake Host） |
| US-009 | `cli/btw/*_test.go` | unit | btw 侧线程 + 配置 |
| US-010 | `cli/status/*_test.go` | unit | status 输出 golden |
| US-011 | `internal/trust/*_test.go` | unit | 信任提示/确认/sideEffect 门控 |
| US-012 | `cli/pkgcmd/*_test.go` | unit | 子命令 + 退出码 |
| US-013 | `internal/cli/telemetry_test.go` | unit | Fold/Reset/Cumulative |
| US-014 | `cmd/pigo` 无源文件断言 + golden | e2e | `--help`/`--version`/`-p` 输出与退出码字节级一致 |
| FR-1/2/3 | 全包 | gate | 每步 `go build/test/vet` 通过 |
| FR-7 | golden 对比 | e2e | 迁移前后 `--help`/`--version` 输出 diff 为空 |
| FR-11 | `go list` 依赖图 | static | `internal/cli/*` 无环 |

---

## 10. Implementation Plan

### 10.1 阶段（13 步，每步独立 PR，6B）
1. **US-001 骨架**：建 `internal/cli/{doc.go,host.go,liveconfig.go,telemetry.go}`；迁 `telemetry_state.go`->`cli.TelemetryHolder`；建 `cli/testutil`。`cmd/pigo/replDeps` 引用 `cli.TelemetryHolder`/`cli.LiveConfig` 并加 accessor 实现 `cli.Host`（此时 `replDeps` 仍在 `cmd/pigo`）。
2. **US-002**：迁 `cli/ui`（color/markdown/imageref + 测试）。
3. **US-011（trust 先行，叶子）**：`cmd/pigo/trust.go` 全量并入 `internal/trust`（4B）；`cmd/pigo` 改调 `internal/trust` 导出符号。
4. **US-003**：迁 `cli/config`（config_file + baseurl 非 provider 部分）。
5. **US-004**：`resolveProvider`/`resolveNamedProvider`/`resolveBaseURL`->`internal/provider`（注入 env）；`printProviderHelp`->`internal/cli`。
6. **US-005**：迁 `cli/run`（装配 + 工具 helper + `resolveThinkingLevel`）。
7. **US-006**：迁 `cli/headless`（headless_session/subagent_rpc/print/stream/session-list/parseOutputMode）。
8. **US-008**：迁 `cli/goal`（入参 `cli.Host`）。
9. **US-009**：迁 `cli/btw`（入参 `Host`+`Editor`）。
10. **US-010**：迁 `cli/status`（入参 `Host`）。
11. **US-007**：迁 `cli/repl`（repl/interactive/line_editor；`replDeps` 落位并实现 `Host`/`Editor`；装配 goal/btw/status）。
12. **US-012**：迁 `cli/pkgcmd`。
13. **US-014**：收敛 `cmd/pigo/main.go`（仅 main/cliOptions/flag/dispatch/version）；golden 验证；确认 `cmd/pigo` 仅剩 `main.go`。

### 10.2 Issue 映射
| Issue | SPEC 章节 | 优先级 | 依赖 |
|---|---|---|---|
| #1 US-001 骨架 | §2.2, §3.1, §3.2 | high | - |
| #2 US-002 ui | §2.4 | high | #1 |
| #3 US-011 trust | §2.2, §3.1 | high | #1 |
| #4 US-003 config | §4.1 | high | #1 |
| #5 US-004 provider | §4.1, §5.2 | high | #4 |
| #6 US-005 run | §4.1 | high | #4,#5 |
| #7 US-006 headless | §4.1 | high | #6 |
| #8 US-008 goal | §3.2, §4.1 | high | #1,#7 |
| #9 US-009 btw | §3.2, §4.1 | high | #1,#7 |
| #10 US-010 status | §3.2, §4.1 | high | #1,#7 |
| #11 US-007 repl | §2.3, §3.1 | high | #8,#9,#10 |
| #12 US-012 pkgcmd | §4.1 | med | #1 |
| #13 US-014 收敛 | §2.4, §9.4 | high | #2..#12 |

### 10.3 增量交付
每步独立 PR，各自 `go build ./... && go test ./... && go vet ./...` 通过。步骤 1 先立 `Host` 契约与 `testutil`，使后续命令子包可按相同契约独立迁移。步骤 8-10（goal/btw/status）可在步骤 7（repl）之前完成，因为 `cmd/pigo` 的 `replDeps` 在步骤 1 后即已实现 `cli.Host`。

---

## 11. Open Questions & Risks

### 11.1 Unresolved Questions
- `cli.Host` 是否需进一步拆分为 `Session`/`Runner`/`Notifier` 小接口？本 SPEC 提交单一 `Host`（+`Editor`）；实现中若发现 goal/btw/status 各用小子集可再拆，但不作为阻塞。
- `baseurl.go` 中 `resolveBaseURL` 外的剩余内容归属（§2.2 假定非 provider 部分入 `cli/config`）--实施时按依赖最终裁定。
- `cli/testutil` 是否作为 `internal/cli/internal/testutil`（更严格隔离）--建议前者，便于子包测试导入。

### 11.2 Technical Risks
| Risk | Impact | Mitigation |
|---|---|---|
| `cli.Host` 接口过大，迁移中遗漏 accessor | 命令编译失败 | §2 扫描已列全字段并集；每步 `go build` 即时捕获 |
| `internal/trust` 吸收 CLI 提示后与 `runtime`/`agentcore` 形成环 | 编译失败 | 已确认 runtime/agentcore 不反向依赖 trust；步骤 3 `go build` 验证 |
| e2e 测试转子包后丢失整二进制覆盖 | 回归风险 | US-014 golden 对比 `--help`/`--version`/`-p` 输出 + 退出码 |
| `replDeps` 实现接口引入接收者方法导致值/指针语义偏差 | 行为微变 | accessor 用指针接收者；`Notifier()` 保持值接收者快照语义 |
| 增量步骤中 `cmd/pigo` 暂存混合状态导致中间 PR 体积大 | review 负担 | 严格按 §10.1 顺序，每步只动一个子包及其调用点 |

### 11.3 Assumptions
- `liveRunConfig` 字段集在迁移中不变（仅重命名为 `LiveConfig` 并导出）
- 现有 `*_test.go` 均可在改包后通过（语义未变，仅导入路径与可见性调整）
- goreleaser `-ldflags` 注入的 `version/commit/date` 仍由 `cmd/pigo/main.go` 持有
- `internal/runtime` 不导入 `internal/trust`（已 grep 确认无导入）
