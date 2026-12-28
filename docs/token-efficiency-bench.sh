#!/usr/bin/env bash
#
# token-efficiency-bench.sh — 对比各 agent harness 在同一模型、同一 prompt 下的
# token 消耗与 tool call 次数。
#
# 设计要点（保证可重复）：
#   - 每个 harness 都在 $OUT_DIR/<harness>/ 这样的**空目录**里运行，排除项目上下文；
#   - 各家都用**同一句 prompt**、**同一个网关 + 同一个模型 id**；
#   - 每家跑 N 次（默认 3），取中位数，因为方差极大（见文档）；
#   - 原始输出全部落盘到 $OUT_DIR，解析结果落盘为 results.tsv，可复查。
#
# 用法：
#   docs/token-efficiency-bench.sh                          # 全部 harness，各 3 次
#   RUNS=5 docs/token-efficiency-bench.sh                   # 各 5 次
#   HARNESSES=pigo,codex docs/token-efficiency-bench.sh     # 只跑部分
#   PROMPT="当前上海的天气" docs/token-efficiency-bench.sh
#   MODEL=group/smart-nacn RUNS=3 docs/token-efficiency-bench.sh
#
# 依赖：bash、jq、python3，以及被选中的 harness CLI 在 PATH 中。
# 详见配套说明：docs/token-efficiency-benchmark.md

set -uo pipefail

PROMPT="${PROMPT:-当前北京的天气}"
RUNS="${RUNS:-3}"
MODEL="${MODEL:-group/smart-nacn}"
PIGO_MODEL="${PIGO_MODEL:-$MODEL}"
CLAUDE_MODEL="${CLAUDE_MODEL:-$MODEL}"
CODEX_MODEL="${CODEX_MODEL:-$MODEL}"
OPENCODE_PROVIDER="${OPENCODE_PROVIDER:-magpie}"
OPENCODE_MODEL="${OPENCODE_MODEL:-$OPENCODE_PROVIDER/$MODEL}"
HARNESSES="${HARNESSES:-pigo,claude,codex,opencode}"
OUT_DIR="${OUT_DIR:-/tmp/token-bench}"

# Claude Code 在 headless 下默认无权限，显式放行这三个工具（与文档记录一致）
CLAUDE_ALLOWED_TOOLS=(Bash WebFetch WebSearch)

# pigo 的 ~/.config/pigo/config.toml 里 tool_profile = "bash-only" 只给 bash；
# --allowed-tools 会覆盖 profile allowlist。这里显式给出与 claude 对等的最小工具集：
# bash + 服务端 web_search（Responses 内置工具，一轮内答完，不额外往返）。
PIGO_ALLOWED_TOOLS="${PIGO_ALLOWED_TOOLS:-bash,web_search}"

die() { echo "error: $*" >&2; exit 1; }

command -v jq >/dev/null || die "jq not found"
command -v python3 >/dev/null || die "python3 not found"
command -v "${HARNESSES%%,*}" >/dev/null 2>&1 || true

mkdir -p "$OUT_DIR"
RESULTS="$OUT_DIR/results.tsv"
: > "$RESULTS"

log() { echo "[bench] $*" >&2; }

run_pigo() {
  local i="$1" log_file="$2"
  ( cd "$OUT_DIR/pigo" && pigo -p "$PROMPT" -m "$PIGO_MODEL" \
      --allowed-tools "$PIGO_ALLOWED_TOOLS" -o stream-json ) \
    > "$log_file" 2>&1
}

run_claude() {
  local i="$1" log_file="$2"
  ( cd "$OUT_DIR/claude" && claude -p "$PROMPT" --model "$CLAUDE_MODEL" \
      --allowedTools "${CLAUDE_ALLOWED_TOOLS[@]}" \
      --output-format stream-json --verbose ) \
    > "$log_file" 2>/dev/null
}

run_codex() {
  local i="$1" log_file="$2"
  ( cd "$OUT_DIR/codex" && codex exec --json --skip-git-repo-check \
      -m "$CODEX_MODEL" "$PROMPT" </dev/null ) \
    > "$log_file" 2>&1
}

run_opencode() {
  local i="$1" log_file="$2"
  ( cd "$OUT_DIR/opencode" && opencode run -m "$OPENCODE_MODEL" --format json --auto \
      "$PROMPT" </dev/null ) \
    > "$log_file" 2>&1
}

# ---------------------------------------------------------------------------
# 解析：统一口径 total_prompt = 全部 prompt token（含缓存读）+ 输出
# ---------------------------------------------------------------------------

# pigo: OpenAI wire 上 InputTokens 已含 cacheRead（见 internal/agentcore/message.go）
parse_pigo() {
  local f="$1"
  # total_prompt, cache_read, output, rounds, tool_calls
  jq -rs '
    [ .[] | select(.type=="telemetry") ] | last // {}
    | [ (.inputTokens // 0), (.cacheReadTokens // 0), (.outputTokens // 0),
        (.turns // 0), ([.toolDurationsMs[]?.count] | add // 0) ]
    | @tsv' "$f"
}

# claude: Anthropic wire 上 inputTokens 不含 cacheRead，需相加
parse_claude() {
  local f="$1"
  local row tools
  row=$(jq -rs '
    [ .[] | select(.type=="result") ] | last // {}
    | ([.modelUsage[]?.inputTokens] | add // 0) as $in
    | ([.modelUsage[]?.cacheReadInputTokens] | add // 0) as $cr
    | ([.modelUsage[]?.cacheCreationInputTokens] | add // 0) as $cw
    | ([.modelUsage[]?.outputTokens] | add // 0) as $out
    | [ ($in + $cr + $cw), $cr, $out, (.num_turns // 0) ] | @tsv' "$f")
  tools=$(jq -R 'fromjson? | select(.type=="assistant") | .message.content[]?
                 | select(.type=="tool_use") | .name' "$f" | grep -c . || true)
  printf '%s\t%s\n' "$row" "$tools"
}

# codex: OpenAI 语义，input_tokens 已含 cached_input_tokens；rounds = tool_calls + 1
parse_codex() {
  local f="$1"
  local row tools
  row=$(jq -Rr 'fromjson? | select(.type=="turn.completed") | .usage
               | [.input_tokens, .cached_input_tokens, .output_tokens] | @tsv' "$f" | tail -1)
  [ -n "$row" ] || return 1
  tools=$(jq -R 'fromjson? | select(.type=="item.completed") | .item.type
                 | select(. != "reasoning" and . != "agent_message")' "$f" | grep -c . || true)
  printf '%s\t%s\t%s\n' "$row" "$((tools + 1))" "$tools"
}

# opencode: tokens.input 不含 cache.read，需相加；rounds = step_finish 次数
parse_opencode() {
  local f="$1"
  local row tools rounds
  row=$(jq -Rr 'fromjson? | select(.type=="step_finish") | .part.tokens
               | [(.input + .cache.read), .cache.read, .output] | @tsv' "$f" \
        | awk -F'\t' '{a+=$1; b+=$2; c+=$3} END {printf "%d\t%d\t%d\n", a, b, c}')
  rounds=$(jq -R 'fromjson? | select(.type=="step_finish") | 1' "$f" | grep -c . || true)
  tools=$(jq -R 'fromjson? | select(.type=="tool_use") | 1' "$f" | grep -c . || true)
  printf '%s\t%s\t%s\n' "$row" "$rounds" "$tools"
}

parse_harness() {
  local h="$1" f="$2"
  case "$h" in
    pigo)     parse_pigo "$f" ;;
    claude)   parse_claude "$f" ;;
    codex)    parse_codex "$f" ;;
    opencode) parse_opencode "$f" ;;
    *)        return 1 ;;
  esac
}

# ---------------------------------------------------------------------------
# 主循环
# ---------------------------------------------------------------------------
IFS=',' read -r -a LIST <<< "$HARNESSES"

for h in "${LIST[@]}"; do
  command -v "$h" >/dev/null 2>&1 || { log "skip $h (CLI not found)"; continue; }
  mkdir -p "$OUT_DIR/$h"
done

for h in "${LIST[@]}"; do
  command -v "$h" >/dev/null 2>&1 || continue
  for i in $(seq 1 "$RUNS"); do
    log_file="$OUT_DIR/$h.$i.log"
    log "run $h #$i ..."
    "run_$h" "$i" "$log_file"
    rc=$?
    if [ $rc -ne 0 ]; then
      log "  run $h #$i failed (exit $rc), see $log_file"
      continue
    fi
    row=$(parse_harness "$h" "$log_file") || row=""
    # 必须给出 5 个非空数字字段，否则视为解析失败
    if ! printf '%s' "$row" | grep -Eq '^[0-9]+(\t[0-9]+){4}$'; then
      log "  run $h #$i produced no parsable result (got: ${row:-<empty>}), see $log_file"
      continue
    fi
    # row = total_prompt, cache_read, output, rounds, tool_calls
    IFS=$'\t' read -r tp cr out rounds tools <<< "$row"
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
      "$h" "$i" "$tp" "$cr" "$((tp - cr))" "$out" "$((tp + out))" "$rounds" "$tools" \
      >> "$RESULTS"
  done
done

# ---------------------------------------------------------------------------
# 汇总
# ---------------------------------------------------------------------------
[ -s "$RESULTS" ] || die "no results collected (check logs in $OUT_DIR)"

printf '%s\n' "harness	run	total_prompt	cache_read	noncached_in	output	total	rounds	tool_calls" \
  > "$OUT_DIR/results.tsv.with-header"
cat "$RESULTS" >> "$OUT_DIR/results.tsv.with-header"
mv "$OUT_DIR/results.tsv.with-header" "$RESULTS"

python3 - "$RESULTS" "$PROMPT" "$MODEL" <<'PY'
import sys, statistics as st
from collections import defaultdict

path, prompt, model = sys.argv[1], sys.argv[2], sys.argv[3]
rows = defaultdict(list)
with open(path) as fh:
    for line in fh:
        c = line.rstrip("\n").split("\t")
        if len(c) != 9 or c[0] == "harness":
            continue
        rows[c[0]].append(tuple(int(x) for x in c[1:]))

meta = {"run": 0, "total_prompt": 1, "cache_read": 2, "noncached_in": 3,
        "output": 4, "total": 5, "rounds": 6, "tool_calls": 7}

print(f"prompt: {prompt}    model: {model}")
print()
hdr = f"{'harness':10}{'n':>3}{'总token中位':>14}{'均值':>12}{'非缓存入中位':>14}{'输出中位':>10}{'缓存命中':>10}{'rounds':>16}{'tool_calls':>16}"
print(hdr)
print("-" * len(hdr))
for h, rs in rows.items():
    tot = [r[meta["total"]] for r in rs]
    tp = sum(r[meta["total_prompt"]] for r in rs)
    cr = sum(r[meta["cache_read"]] for r in rs)
    print(f"{h:10}{len(rs):>3}{st.median(tot):>14,.0f}{st.mean(tot):>12,.0f}"
          f"{st.median([r[meta['noncached_in']] for r in rs]):>14,.0f}"
          f"{st.median([r[meta['output']] for r in rs]):>10,.0f}"
          f"{(cr / tp if tp else 0):>9.0%}"
          f"{str([r[meta['rounds']] for r in rs]):>16}"
          f"{str([r[meta['tool_calls']] for r in rs]):>16}")
print()
print("原始明细见 results.tsv；逐次日志见同目录 <harness>.<run>.log")
PY
