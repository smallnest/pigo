# PRD: 重构 cmd/pigo 代码逻辑到 internal/cli 及子包

## 1. 介绍 / 概述

`cmd/pigo` 目前承载了 pigo 的全部 CLI 逻辑：50 个 `package main` 的 Go 文件，约 10.7K 行（5.5K 源码 + 5.2K 测试），涵盖入口、flag 解析、provider 解析、运行装配、REPL、各类斜杠命令、UI 辅助、配置、信任、遥测等。`main` 包承担了过多职责，文件间耦合度高，难以独立测试与演进。

本 PRD 将 `cmd/pigo` 中的主要代码逻辑按领域功能迁移到新建的 `internal/cli` 及其子包下，并在迁移过程中重新设计包间接口（seam），使 `cmd/pigo` 最终只保留 `main()`、`cliOptions`、flag 定义与 `dispatch`。迁移以增量方式逐子包交付，每一步都保持构建与测试绿色，且不改变任何对外 CLI 行为。

## 2. 目标

- 将 `cmd/pigo` 的领域逻辑按功能拆分到 `internal/cli/{ui,config,run,headless,repl,goal,btw,status,trust,pkgcmd,telemetry}` 等子包
- `cmd/pigo/main.go` 最终仅保留 `main()`、`cliOptions`、flag 定义、`dispatch` 与 version 元数据
- 迁移过程中重新设计包间接口，建立无环依赖 DAG，消除双向耦合
- 每个 `_test.go` 随源码迁移到对应子包并转为该包的测试
- 全程不改变 CLI 行为：flag、退出码、stdout/stderr 输出、会话文件格式均保持一致
- 每个子包作为一个独立 PR 交付，各自 `go build`/`go test`/`go vet` 通过

## 3. 用户故事

> 依赖顺序自底向上：UI/config/provider -> run -> headless -> repl -> 各命令子包 -> 收敛 main.go。每个 US 可独立交付且保持绿色。

### US-001: 建立 `internal/cli` 骨架与共享契约包
**Description:** 作为开发者，我需要一个 `internal/cli` 根包来承载跨子包共享的类型与契约，以便后续子包迁移有统一的依赖基底。

**Acceptance Criteria:**
- [ ] 新建 `internal/cli/doc.go`（`package cli`），声明包用途与子包布局约定
- [ ] 若 2C 重设计需要，定义跨子包共享的最小契约类型（如通用依赖结构、输出抽象）；否则该包仅含文档
- [ ] `go build ./...` 通过
- [ ] `go vet ./...` 通过
- [ ] 包命名约定写入 doc.go 注释：子包目录 `internal/cli/<name>` 对应 `package <name>`，名称在 `internal/cli` 内唯一

### US-002: 迁移 UI 辅助到 `internal/cli/ui`
**Description:** 作为开发者，我希望 color/markdown/imageref 这些叶子 UI 辅助位于独立包，以便复用与测试。

**Acceptance Criteria:**
- [ ] `internal/cli/ui/` 含 color、markdown、imageref 逻辑（来自 `cmd/pigo/color.go`、`markdown.go`、`imageref.go`）
- [ ] 对应 `*_test.go` 迁入 `internal/cli/ui/` 并转为 `package ui`
- [ ] `cmd/pigo` 中所有引用改为 `internal/cli/ui` 导出的 API
- [ ] 原 `cmd/pigo/{color,markdown,imageref}.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-003: 迁移配置层到 `internal/cli/config`
**Description:** 作为开发者，我希望配置文件加载、base URL 解析等配置逻辑集中在一个包，以便统一管理与测试。

**Acceptance Criteria:**
- [ ] `internal/cli/config/` 含配置文件加载/覆盖（`config_file.go`）与 base URL 解析（`baseurl.go`）逻辑
- [ ] 对应 `*_test.go` 迁入并转为 `package config`
- [ ] `cmd/pigo` 中 `loadFileConfig`/`applyFileConfig`/`fileConfigPath`/`resolveBaseURL` 等调用改为引用新包
- [ ] 配置覆盖优先级（CLI > file > default）行为不变，由迁移后的测试覆盖
- [ ] 原 `cmd/pigo/{config_file,baseurl}.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-004: 迁移 provider 解析逻辑（5C 按情况裁定）
**Description:** 作为开发者，我希望 `main.go` 中的 `resolveProvider`/`resolveNamedProvider` 等解析逻辑移出 main 包，放到最合适的 internal 包。

**Acceptance Criteria:**
- [ ] 实施时裁定（5C）：若属于通用 provider 逻辑则迁入 `internal/provider`；若为 CLI 胶水则迁入 `internal/cli/provider`
- [ ] 解析优先级（`--provider` > `--protocol` > preset > 前缀启发 > 默认 OpenRouter）行为完全不变
- [ ] `printProviderHelp` 一并迁移并保持 `--help` 输出字节级一致
- [ ] 相关测试随源码迁移并通过
- [ ] `cmd/pigo/main.go` 不再包含解析实现，仅调用新包
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-005: 迁移运行装配层到 `internal/cli/run`
**Description:** 作为开发者，我希望 `setupAgentEnv`/`newRunConfig`/`agentEnv` 这类运行装配逻辑位于独立包，以便 headless 与 REPL 共享。

**Acceptance Criteria:**
- [ ] `internal/cli/run/` 含运行装配逻辑（来自 `cmd/pigo/run.go` 的装配部分）
- [ ] `agentEnv` 及装配函数导出为清洁 API（2C 重设计接口）
- [ ] 对应 `*_test.go` 迁入并转为 `package run`
- [ ] `cmd/pigo` 与后续子包通过新包 API 装配运行环境
- [ ] 原 `cmd/pigo/run.go` 中装配相关代码删除（print/stream 驱动若属 headless 则留待 US-006）
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-006: 迁移 headless / subagent 到 `internal/cli/headless`
**Description:** 作为开发者，我希望 headless 打印/流式驱动与 subagent JSON-RPC 位于独立包，以便与 REPL 解耦。

**Acceptance Criteria:**
- [ ] `internal/cli/headless/` 含 `headless_session.go`、`subagent_rpc.go` 及来自 `run.go` 的 print/stream 驱动
- [ ] 对应 `*_test.go`（含 `headless_session_test.go`、`subagent_rpc_test.go`）迁入并转为 `package headless`
- [ ] `--subagent-rpc` 与 `-p`/`--output-format` 行为不变
- [ ] 原 `cmd/pigo/{headless_session,subagent_rpc}.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-007: 迁移 REPL 到 `internal/cli/repl`
**Description:** 作为开发者，我希望 REPL 主循环、交互装配与行编辑器位于独立包，以便独立演进。

**Acceptance Criteria:**
- [ ] `internal/cli/repl/` 含 `repl.go`、`interactive.go`、`line_editor.go`
- [ ] `replDeps`/`interactiveOptions` 等依赖结构导出为清洁接口（2C 重设计，避免与命令子包双向耦合）
- [ ] 对应 `*_test.go`（含 `repl_test.go`、`line_editor_test.go` 等）迁入并转为 `package repl`
- [ ] REPL 行为不变：斜杠命令、SIGINT 取消、会话持久化、续接
- [ ] 原 `cmd/pigo/{repl,interactive,line_editor}.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-008: 迁移 `/goal` 命令到 `internal/cli/goal`
**Description:** 作为开发者，我希望 `/goal` 自主循环逻辑位于独立包，以便与 REPL 解耦。

**Acceptance Criteria:**
- [ ] `internal/cli/goal/` 含 `goal.go`（`runGoal`、goal 状态机、自动续接守卫）
- [ ] 对应 `*_test.go` 迁入并转为 `package goal`
- [ ] `/goal`、`/goal clear`、`/goal pause`、`/goal <text>` 行为不变
- [ ] 与 `internal/cli/repl` 的依赖方向为单向（repl -> goal，或经契约包），无环
- [ ] 原 `cmd/pigo/goal.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-009: 迁移 btw 到 `internal/cli/btw`
**Description:** 作为开发者，我希望 "by the way" 功能及其配置位于独立包。

**Acceptance Criteria:**
- [ ] `internal/cli/btw/` 含 `btw.go`、`btw_config.go`
- [ ] 对应 `*_test.go`（含 `btw_test.go`、`btw_config_test.go`、`btw_isolation_test.go`、`btw_help_test.go`）迁入并转为 `package btw`
- [ ] btw 行为与配置加载不变
- [ ] 原 `cmd/pigo/{btw,btw_config}.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-010: 迁移 status 到 `internal/cli/status`
**Description:** 作为开发者，我希望状态显示逻辑位于独立包。

**Acceptance Criteria:**
- [ ] `internal/cli/status/` 含 `status.go`
- [ ] 对应 `*_test.go` 迁入并转为 `package status`
- [ ] status 输出格式不变
- [ ] 原 `cmd/pigo/status.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-011: 迁移 trust 到 `internal/cli/trust` 或并入 `internal/trust`（5C）
**Description:** 作为开发者，我希望信任提示逻辑移出 main 包，并裁定是否与已有 `internal/trust` 合并。

**Acceptance Criteria:**
- [ ] 实施时裁定（5C）：CLI 信任 UI 迁入 `internal/cli/trust`，或将通用信任逻辑并入 `internal/trust`，CLI 胶水留在 `internal/cli/trust`
- [ ] 对应 `*_test.go`（含 `trust_test.go`）迁入并转为相应包
- [ ] 首次启动信任提示、`--approve`、信任持久化行为不变
- [ ] 原 `cmd/pigo/trust.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-012: 迁移 pkgcmd 到 `internal/cli/pkgcmd`
**Description:** 作为开发者，我希望 `pigo install|list|uninstall|update` 等包管理子命令位于独立包。

**Acceptance Criteria:**
- [ ] `internal/cli/pkgcmd/` 含 `pkgcmd.go`（含 `packageSubcommands` 与 `runPackageCommand`）
- [ ] 对应 `*_test.go` 迁入并转为 `package pkgcmd`
- [ ] 包管理子命令行为与退出码不变
- [ ] 原 `cmd/pigo/pkgcmd.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-013: 迁移 telemetry_state（5C 按情况裁定）
**Description:** 作为开发者，我希望遥测状态逻辑移出 main 包，并裁定最佳归属。

**Acceptance Criteria:**
- [ ] 实施时裁定（5C）：迁入 `internal/cli/telemetry` 或合适的已有 internal 包
- [ ] 对应 `*_test.go`（含 `telemetry_state_test.go`）迁入并转为相应包
- [ ] 遥测状态行为不变
- [ ] 原 `cmd/pigo/telemetry_state.go` 删除
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过

### US-014: 收敛 `cmd/pigo/main.go` 为薄入口
**Description:** 作为开发者，我希望所有迁移完成后 `main.go` 仅保留入口、flag、dispatch，确保职责清晰。

**Acceptance Criteria:**
- [ ] `cmd/pigo/main.go` 仅含 `main()`、`cliOptions`、flag 定义、`dispatch`、version 元数据
- [ ] `dispatch` 改为调用各 `internal/cli/*` 子包完成实际逻辑
- [ ] `cmd/pigo/` 目录除 `main.go`（及可能的 `main_test.go`）外无其他源文件
- [ ] `pigo --help`、`pigo --version`、`-p`、REPL、子命令的输出与退出码与迁移前一致（用 golden 对比验证）
- [ ] `go build ./...`、`go test ./...`、`go vet ./...` 通过
- [ ] `cmd/pigo` 非测试代码行数显著下降（目标 ≤ ~400 行）

## 4. 功能需求

- FR-1: 系统在每次子包迁移后必须通过 `go build ./...`
- FR-2: 系统在每次子包迁移后必须通过 `go test ./...`（全部既有测试通过）
- FR-3: 系统在每次子包迁移后必须通过 `go vet ./...`
- FR-4: `cmd/pigo` 最终必须仅含 `main.go`，其中仅包含 `main()`、`cliOptions`、flag 定义、`dispatch` 与 version 元数据
- FR-5: 每个 `internal/cli/<sub>` 包必须导出清洁、有文档注释的 API 供 `cmd/pigo` 与兄弟包使用
- FR-6: 每个 `_test.go` 必须与其源码同目录位于 `internal/cli/<sub>/` 下，并声明为对应包的测试
- FR-7: 系统不得改变任何对外 CLI 行为：flag 集合、退出码、stdout/stderr 输出、会话 JSONL 格式、信任与配置文件格式
- FR-8: provider 解析逻辑必须按 5C 裁定迁移，且解析优先级保持不变
- FR-9: 适合已有 `internal/*` 包的逻辑必须迁入该包，CLI 胶水留在 `internal/cli`
- FR-10: 每个子包迁移必须作为独立 PR 交付，且该 PR 单独绿色
- FR-11: `internal/cli` 下包间依赖必须构成无环 DAG
- FR-12: 包命名必须遵循 Go 惯例：目录 `internal/cli/<name>` 对应 `package <name>`，名称在 `internal/cli` 内唯一

## 5. 非目标 (Non-Goals)

- 不改变任何对外 CLI 行为或输出格式
- 不新增功能、不删除现有功能
- 不引入 CLI 框架（cobra/kong 等）替换 pflag（见开放问题）
- 不重写 agentcore/agenttool/runtime/provider 等已有 internal 包的核心实现（仅按 5C 迁移适配逻辑）
- 不改变会话文件格式、配置文件格式、信任存储格式
- 不在本次重构中调整 CI/发布流程（仅确保现有 gate 通过）

## 6. 设计考量

**目标包树：**

```
cmd/pigo/
  main.go              # main(), cliOptions, flag 定义, dispatch, version  (保留, 3B)
  main_test.go         # 若有

internal/cli/
  doc.go               # package cli - 跨子包共享契约/类型 (2C seam)
  ui/                  # color, markdown, imageref
  config/              # config_file, baseurl
  run/                 # setupAgentEnv, newRunConfig, agentEnv
  headless/            # headless_session, subagent_rpc, print/stream 驱动
  repl/                # repl, interactive, line_editor
  goal/                # /goal 命令与状态机
  btw/                 # btw, btw_config
  status/              # status 显示
  trust/               # 信任提示 UI (5C: 或并入 internal/trust)
  pkgcmd/              # 包管理子命令
  telemetry/           # telemetry_state (5C: 或迁入已有包)
```

**依赖 DAG（自底向上，无环）：** `ui`、`config`、provider 解析为叶子；`run` 依赖 config/provider/tools；`headless` 与 `repl` 依赖 `run`；命令子包（`goal`/`btw`/`status`/`trust`/`pkgcmd`）依赖 `repl`/`run` 或经 `internal/cli` 根契约包解耦；`main.go` 依赖全部子包入口。

**复用原则：** 遵循全局规则，迁移中如发现可由成熟开源库替代的自实现逻辑，优先复用而非自实现（本次以组织迁移为主，不主动扩大替换范围）。

## 7. 技术考量

- `internal/cli` 受 Go `internal` 语义保护，仅 `github.com/smallnest/pigo` 可导入，安全
- 2C 重设计接口时须避免包间循环依赖：命令子包与 REPL 的双向调用须经根契约包或依赖注入反转
- `package main` 的黑盒测试（如 `status_e2e_test.go`、`btw_isolation_test.go`、`headless_session_test.go`）迁移时需评估是否转为对应子包测试（4A）；若依赖 `package main` 入口则保留为 `package main_test` 并相应调整
- version 元数据（`version`/`commit`/`date`）经 `-ldflags` 注入，须保留在 `main.go` 以兼容 goreleaser
- 增量交付须保证每个 PR 独立可构建：迁移某子包时同步更新 `cmd/pigo` 与兄弟包中的所有引用并删除原文件

## 8. 成功指标

- `cmd/pigo` 最终仅含 `main.go`（+ 可选 `main_test.go`），非测试代码 ≤ ~400 行
- `internal/cli` 子包承载全部迁出逻辑，包间无环依赖
- 全部既有测试通过，无测试被删除（可重构但不缩减覆盖）
- `pigo --help`、`--version`、`-p`、REPL、子命令输出与退出码与迁移前字节级一致（golden 对比）
- 每个子包 PR 独立通过 `go build`/`go test`/`go vet`

## 9. 开放问题

- provider 解析应迁入 `internal/provider` 还是 `internal/cli/provider`？（5C，实施时裁定）
- `trust.go` 是否与已有 `internal/trust` 合并，还是作为 `internal/cli/trust` 独立？（5C）
- `telemetry_state.go` 归入 `internal/cli/telemetry` 还是已有 internal 包？（5C）
- 是否需要在本次重构中引入 CLI 框架（cobra/kong）？当前列为非目标，但 2C 深度重设计下可重新评估
- 是否需要 `internal/cli` 根契约包承载跨子包共享类型，还是各子包直接依赖？（2C 实施时决定）
- 现有 `package main` 黑盒 e2e 测试的归属（4A 下转为子包测试还是保留为 `main_test`）
