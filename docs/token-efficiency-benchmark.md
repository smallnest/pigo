# Harness token 效率对比基准（可重复）

> 配套脚本：`docs/token-efficiency-bench.sh`
> 首次实测日期：2026-12-28（pigo 0.5.31 / claude code 2.1.358 / codex-cli 0.180.0 / opencode v2.6.7）

## 为什么要有这个基准

社区里常见「某 harness 更省 token」的说法，但**没有任何可复查的数据支撑**。本文把这个说法变成一个可重复的实验：同一句 prompt、同一个模型、同一个网关，各家各跑 N 次，统一口径统计 **总 token** 与 **tool call 次数**。

结论（两轮各 3 次，共 6 次/家，单一极简任务，**不是普适结论**）：

| harness | 6 次总 token 中位 | 6 次区间 | 非缓存输入中位 | 输出中位 | 排序 |
|---|---|---|---|---|---|
| **codex** | **14,273** | 13.5k–77.8k | 2,467 | 341 | 最省 |
| **pigo** | 30,159 | 20.1k–42.4k | 3,010 | 505 | 第二 |
| **opencode** | 61,990 | 61.4k–66.9k | 13,315 | 255 | 第三 |
| **claude code** | 121,724 | 75.4k–139.6k | 12,597 | 1,151 | 最费 |

**pigo 不是最省的，codex 才是**；pigo 相对 claude code 省约 3–4 倍，但这个差距并非来自 harness 本身，而是 tool_profile 更小 + 工具返回体积更小（见「边界」）。

> ⚠️ 首轮只跑了 3 次时，claude code 的中位数落在双峰分布的下峰（79,003），低估了约 38%。
> 第二轮复核（见下）三次全部落在上峰，中位抬到 129,910。**claude code 的数值不可用 3 次抽样代表，至少需要 5–10 次。**

## 复现

```bash
# 全部 harness，各跑 3 次，输出落盘到 /tmp/token-bench
docs/token-efficiency-bench.sh

# 自定义
RUNS=5 HARNESSES=pigo,codex docs/token-efficiency-bench.sh
PROMPT="当前上海的天气" docs/token-efficiency-bench.sh
MODEL=group/smart-nacn OUT_DIR=/tmp/token-bench2 docs/token-efficiency-bench.sh

# 只看原始明细
cat /tmp/token-bench/results.tsv
```

依赖：`bash`、`jq`、`python3`，以及被选中的 harness CLI 在 `PATH` 中。缺失的 harness 会被自动跳过。

产物：

```
$OUT_DIR/
  results.tsv          # 汇总明细：harness run total_prompt cache_read noncached_in output total rounds tool_calls
  <harness>.<n>.log    # 每一次运行的原始输出（stream-json / jsonl），可独立复算
```

## 实验设计（保证可重复的关键约定）

| 约定 | 取值 | 原因 |
|---|---|---|
| prompt | `当前北京的天气` | 极简、只需 1–3 次工具调用，能把 harness 基线暴露出来 |
| 模型 | `group/smart-nacn` | 四家共用同一本地网关 `http://127.0.0.1:3425`，排除模型差异 |
| 工作目录 | `$OUT_DIR/<harness>/` 空目录 | 排除项目内 `CLAUDE.md` / `AGENTS.md` / 仓库上下文 |
| 重复次数 | 3（可用 `RUNS` 调） | 方差极大，必须看分布而非单次（见「方差」） |
| 统计量 | 中位数 + 均值 | 单次离群值会污染均值，两者同时给出 |
| 每家命令 | 见下表 | 只用各家的非交互模式 |

### 每家实际调用的命令

```bash
# pigo — 遥测来自 stream-json 的 telemetry 事件
pigo -p "$PROMPT" -m "$MODEL" -o stream-json

# claude code — 放行三个工具，否则 headless 下无权限
claude -p "$PROMPT" --model "$MODEL" --allowedTools Bash WebFetch WebSearch \
       --output-format stream-json --verbose

# codex — 内置 web_search 是服务端工具，不占额外请求
codex exec --json --skip-git-repo-check -m "$MODEL" "$PROMPT" </dev/null

# opencode
opencode run -m "magpie/$MODEL" --format json --auto "$PROMPT" </dev/null
```

## 归一化口径（**最容易踩错的地方**）

四种 wire 的 usage 语义不同，脚本已统一成：

```
total_prompt = 全部 prompt token（含缓存读）
total        = total_prompt + output
noncached_in = total_prompt - cache_read
```

| harness | wire 语义 | 总 prompt 怎么算 | rounds 来源 | tool_calls 来源 |
|---|---|---|---|---|
| pigo | OpenAI Responses | `inputTokens` **已含** cacheRead（见 `internal/agentcore/message.go` 注释） | telemetry `turns` | `toolDurationsMs[].count` 求和 |
| claude code | Anthropic | `modelUsage` 各模型的 `inputTokens + cacheReadInputTokens + cacheCreationInputTokens` 求和 | `num_turns` | assistant 消息里 `tool_use` 块计数 |
| codex | OpenAI Responses | `usage.input_tokens` **已含** `cached_input_tokens` | `tool_calls + 1`（串行，每次调用一次请求） | `item.completed` 里非 `reasoning`/`agent_message` 的项 |
| opencode | OpenAI 风格但**分离** | `tokens.input + tokens.cache.read` | `step_finish` 事件数 | `tool_use` 事件数 |

**注意事项**

- **claude code 要算上副模型**：`modelUsage` 里除了主模型还有 `group/smart-nacn[1m]`（headless 下的 memory/haiku 类调用），会贡献几 k 到几十 k token。脚本已计入；只算主模型会低估约 3%–29%。
- **pigo 的 cacheRead 是 inputTokens 的子集**（OpenAI 语义），不能再相加，否则重复计数。
- **opencode 的 input 与 cache.read 必须相加**（分离语义），否则会低估约 2/3。
- **codex 的 `reasoning_output_tokens` 是 `output_tokens` 的子集**，不能另加。
- token 量 ≠ 费用：缓存读远便宜，`costUSD` 口径各家不同，本基准不做成本对比。

## 首轮完整数据（2026-12-28，各 3 次）

### pigo

| run | total_prompt | cache_read | noncached_in | output | total | rounds | tool_calls |
|---|---|---|---|---|---|---|---|
| 1 | 29,600 | 18,688 | 10,912 | 505 | 30,105 | 3 | 3（全 bash） |
| 2 | 19,627 | 17,664 | 1,963 | 456 | 20,083 | 2 | 2 |
| 3 | 41,410 | 38,400 | 3,010 | 1,027 | 42,437 | 4 | 3 |

### codex

| run | total_prompt | cache_read | noncached_in | output | total | rounds | tool_calls |
|---|---|---|---|---|---|---|---|
| 1 | 13,859 | 11,392 | 2,467 | 341 | 14,200 | 2 | 1（web_search） |
| 2 | 76,534 | 72,448 | 4,086 | 1,273 | 77,807 | 7 | 6（web_search + 5×command_execution） |
| 3 | 13,355 | 11,392 | 1,963 | 125 | 13,480 | 2 | 1 |

### opencode

| run | total_prompt | cache_read | noncached_in | output | total | rounds | tool_calls |
|---|---|---|---|---|---|---|---|
| 1 | 61,539 | 40,960 | 20,579 | 309 | 61,848 | 2 | 2（webfetch×2） |
| 2 | 62,467 | 49,152 | 13,315 | 242 | 62,709 | 2 | 2（webfetch + websearch） |
| 3 | 61,129 | 49,024 | 12,105 | 255 | 61,384 | 2 | 1（webfetch） |

### claude code

| run | total_prompt | cache_read | noncached_in | output | total | rounds | tool_calls |
|---|---|---|---|---|---|---|---|
| 1 | 74,244 | 45,184 | 29,060 | 1,151 | 75,395 | 4 | 3（ToolSearch/WebSearch/WebFetch） |
| 2 | 138,037 | 125,440 | 12,597 | 1,540 | 139,577 | 6 | 5（+mcp__fetch__fetch, WebFetch×2） |
| 3 | 78,669 | 77,952 | 717 | 334 | 79,003 | 2 | 1（Bash） |

### 汇总（首轮）

| 指标 | pigo | codex | opencode | claude code |
|---|---|---|---|---|
| 总 token 中位 | 30,105 | **14,200** | 61,848 | 79,003 |
| 总 token 均值 | 30,875 | 35,162 | 61,980 | 97,992 |
| 区间 | 20k–42k | 13k–78k | 61k–62k | 75k–140k |
| 非缓存输入中位 | 3,010 | **2,467** | 13,315 | 12,597 |
| 输出中位 | 505 | 341 | 255 | 1,151 |
| 缓存命中率（累计） | 82% | 92% | 75% | 85% |
| tool calls（3 次） | 3/2/3 | 1/6/1 | 2/2/1 | 3/5/1 |
| 单请求 prompt 基线（估算） | ~9.9k | ~13.4k | ~30.8k | ~18.6k–39.3k |

## 第二轮复核（2026-12-28，同脚本重跑 3 次）

用 `OUT_DIR=/tmp/token-bench-verify RUNS=3 docs/token-efficiency-bench.sh` 完整重跑，验证首轮是否可复现：

| harness | 首轮中位 | 本轮中位 | 偏差 | 判定 |
|---|---|---|---|---|
| pigo | 30,105 | 30,213 | +0.4% | ✅ 一致 |
| codex | 14,200 | 14,346 | +1.0% | ✅ 一致 |
| opencode | 61,848 | 62,132 | +0.5% | ✅ 一致 |
| **claude code** | 79,003 | **129,910** | **+64.4%** | ❌ **不一致** |

本轮逐次数据：

| harness | run1 / run2 / run3 总 token | tool calls | 非缓存入中位 | 输出中位 | 缓存命中 |
|---|---|---|---|---|---|
| pigo | 29,076 / 30,289 / 30,213 | 2 / 2 / 2 | 2,356 | 721 | 83% |
| codex | 13,755 / 28,626 / 14,346 | 1 / 3 / 1 | 2,744 | 358 | 83% |
| opencode | 61,409 / 66,852 / 62,132 | 1 / 2 / 2 | 17,309 | 212 | 75% |
| claude | 138,597 / 129,910 / 113,539 | 2 / 4 / 4 | 17,843 | 967 | 88% |

**claude code 不一致的原因**：它的分布是双峰的，中位数随「这次抓了几个网页」大幅漂移。

- 首轮 `75,395 / 139,577 / 79,003` — 两次低一次高，中位落在下峰 79k；
- 本轮 `138,597 / 129,910 / 113,539` — 三次都在上峰，中位抬到 130k；
- tool calls 同步漂移 `[3,5,1]` → `[2,4,4]`；每多一次 WebFetch 就要把抓回的整页内容再发一轮，单次可差 5 万 token。

**因此首轮 79,003 是抽样运气，不是代表值**；claude code 至少需要 5–10 次才有稳定中位数。

### 合并 6 次的稳健排序

| harness | 6 次中位 | 6 次区间 | 收敛性 |
|---|---|---|---|
| codex | **14,273** | 13.5k–77.8k | 中位稳（run2 离群来自多跑的 command_execution） |
| pigo | 30,159 | 20.1k–42.4k | 稳 |
| opencode | 61,990 | 61.4k–66.9k | 最稳 |
| claude code | 121,724 | 75.4k–139.6k | **不稳**，需更多样本 |

**排序两轮不变**：codex < pigo < opencode < claude code。

## 第三轮（2026-12-28，pigo 两次改动后各 3 次）

沿用同一脚本与同一 prompt（`当前北京的天气`），只跑 pigo + codex（codex 作同日对照）：

```bash
HARNESSES=pigo  RUNS=3 OUT_DIR=/tmp/token-bench-r5       docs/token-efficiency-bench.sh
HARNESSES=codex RUNS=3 OUT_DIR=/tmp/token-bench-r5-codex docs/token-efficiency-bench.sh
```

- **r4 改动**：pigo 增加服务端 `web_search`（Responses 原生工具），与 claude 的 WebSearch 对等化。
- **r5 改动**：`<available_skills>` 由「每技能 4 个 XML 字段 + 完整 description」改为「每技能一行：name + 80 字符摘要 + 绝对路径」，完整描述改为模型命中后读文件才拿到。

| 轮次 | pigo 中位 | codex 中位 | pigo cache_read | pigo 非缓存入中位 |
|---|---|---|---|---|
| r4（加 web_search） | 13,923 | 14,368 | 9,216 | 4,412 |
| **r5（skills 按需加载）** | **9,224** | 14,221 | **4,224** | 4,454 |

r5 逐次数据：

| harness | run1 / run2 / run3 总 token | rounds | tool calls | 缓存命中 |
|---|---|---|---|---|
| pigo | 9,224 / 9,534 / 8,870 | 1 / 1 / 1 | 0 / 0 / 0 | 49% |
| codex | 14,578 / 14,221 / 14,198 | 2 / 2 / 2 | 1 / 1 / 1 | 82% |

**prefix 直接测量**（空目录 + `只需回复 ok`，`-o stream-json`）：

| 场景 | inputTokens |
|---|---|
| 全量 description（改前） | 9,381 |
| `--no-skills` | 905 |
| r5 摘要索引 | **4,122**（第二次 cacheRead 3,968，前缀稳定） |

skills 块本体：33,463 → 12,011 字节（66 个技能，约 8,365 → 3,002 token 估算值）。

归因要诚实：

1. **省下的是缓存前缀，不是非缓存输入**。pigo 的 `cache_read` 从 9,216 降到 4,224（正好是 skills 块的缩水量），但非缓存入基本没动（4,412 → 4,454）——那一块是服务端 `web_search` 抓回的材料，跟 skills 无关。
2. **缓存命中率从 71% 掉到 49% 不是回归**：分母里可缓存的前缀变小了，命中率必然下降。
3. **pigo 的 `tool_calls = 0` 不等于没搜索**：`web_search` 是服务端工具，`web_search_call` 不进 `toolCalls`（一轮内答完），搜索材料只体现在非缓存 input 上。codex 的 `tool_calls = 1` 是客户端工具，所以它要多一轮。
4. **横向排序没有翻转**：pigo 9.2k < codex 14.2k，差距来自「没有 ~11k 的固定前缀」，不是编排更聪明。

## 结论要点

1. **排序：codex < pigo < opencode < claude code**，不是「pigo 最省」。
2. **决定总 token 的两个乘数**：
   - **单请求 prompt 基线** — pigo 最小（测试环境 `tool_profile = "bash-only"`，schema 极少，~9.9k）；opencode 最大（~30.8k，2 个 step 就吃掉 49k 缓存读）。
   - **请求次数** — codex 的 `web_search` 是服务端内置工具，run1/run3 一次请求就答完；pigo 靠 bash+curl 要 3 次往返；claude / opencode 的 fetch 是客户端工具，每轮都要重发全量上下文。
3. **缓存命中率都在 61%–99%**：prompt cache 是四家通用能力，不是任何一家的独特优势。
4. **方差大于中位数差异**：codex 从 13k 到 78k（一次多跑了 5 次 command_execution），claude 从 75k 到 140k（多抓网页 + 副模型）。opencode 最稳（61–67k）但基数高。
5. **pigo 相对 claude code 省约 3–4 倍**（按 6 次中位），但差距主要来自 tool_profile 与工具返回体积，不是编排本身。
6. **3 次抽样对高方差 harness 不够**：首轮 claude 中位 79k 被第二轮证伪为 121.7k（6 次中位）。**改结论前先看是否复现。**

## 边界与陷阱

- **样本量 n=3 已被实测证伪为不足**：第二轮复核对 pigo / codex / opencode 复现误差 ≤1%，但 claude code 偏了 +64%（79,003 → 129,910）。高方差 harness 至少 5–10 次，且必须用两轮交叉验证后才能写结论。
- **工具集不对称，且这是差距的主要来源**：pigo `bash-only`（curl 拿小 JSON）、codex 服务端 web_search、claude WebSearch/WebFetch+副模型、opencode webfetch/websearch。要比较「harness 本身」，需统一到同一工具集（例如都只给 bash）。
- **结果依赖各家全局配置**：`~/.config/pigo/config.toml`（tool_profile）、`~/.claude/settings.json`（env、allowed tools）、`~/.codex/config.toml`（model、reasoning effort）。换机器跑会不同，务必记录版本号。
- **模型别名差异**：claude code 内部还会调 `group/smart-nacn[1m]`；opencode 用 `magpie/group/smart-nacn` 这个 provider 前缀。网关需支持这些别名。
- **共同前置条件**：本地网关 `http://127.0.0.1:3425` 必须已启动；未启动时 4 家全部失败。

## 后续怎么把结论做扎实

1. 扩到 **10 个任务 × 5 次**，任务覆盖：纯问答、单文件读、跨文件检索、多步编辑，避免「极简单任务」偏差；至少跑两轮，只有两轮中位数互相落在对方区间内才采信。
2. **统一工具集**（都只给 bash/curl，禁用 WebFetch/WebSearch），把变量收敛到 harness 编排本身。
3. 增加 **成本** 列（用各家 `costUSD` / 计费口径），因为 token 量 ≠ 费用。
4. 记录每次 pigo 的 `tool_profile`、`model`、`contextWindow`（`/status` 可见）与各家版本号，写进结果文件。
5. 长期看：把 `results.tsv` 提交到仓库或 CI artifact，形成趋势线；升级后回归一次即可发现「token 膨胀」。

## 冒烟测试记录

脚本在 2026-12-28 用 `RUNS=1 OUT_DIR=/tmp/token-bench-smoke` 端到端验证通过，四家解析均正常：

```
pigo      total 29,666  cache 94%  rounds [3]  tool_calls [2]
claude    total 137,722 cache 84%  rounds [3]  tool_calls [2]
codex     total 13,584  cache 86%  rounds [2]  tool_calls [1]
opencode  total 62,664  cache 79%  rounds [2]  tool_calls [2]
```
