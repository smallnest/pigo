package review

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
)

// RenderText renders the v2 §2.4 decision-oriented review view showing each
// acceptance criterion, evidence freshness, risk flags, and speculation summary.
func RenderText(b *Bundle) string {
	if b == nil {
		return "no review bundle available\n"
	}
	var out strings.Builder
	title := b.TaskTitle
	if title == "" {
		title = "(untitled task)"
	}
	consistency := "证据版本一致"
	if !b.EvidenceConsistent {
		consistency = "存在过期或版本不一致的证据"
	}
	fmt.Fprintf(&out, "任务：%s\n", title)
	fmt.Fprintf(&out, "候选快照：%s（基线：%s，%s）\n", nonEmpty(b.CandidateSnapshotID, "none"), nonEmpty(b.BaseSnapshotID, "none"), consistency)
	if b.PatchDigest != "" {
		fmt.Fprintf(&out, "补丁摘要：%s\n", b.PatchDigest)
	}

	if len(b.Criteria) > 0 {
		out.WriteString("\n验收条件                                     状态\n")
		out.WriteString("────────────────────────────────────────────────────────\n")
		for _, cr := range b.Criteria {
			fmt.Fprintf(&out, "%-40s  %s\n", truncateRunes(cr.Title, 40), formatStatus(cr.Status, cr.Provenance))
		}
	} else if len(b.Evidences) > 0 {
		out.WriteString("\n已采集证据\n")
		out.WriteString("────────────────────────────────────────────────────────\n")
		for _, ev := range b.Evidences {
			fmt.Fprintf(&out, "- [%s] %s (%s): %s\n", formatStatus(ev.Status, ev.Provenance), ev.Executor, ev.Scope, ev.Summary)
		}
	}

	if b.Speculation != nil && len(b.Speculation.Branches) > 0 {
		out.WriteString("\n投机分支对比\n")
		for _, br := range b.Speculation.Branches {
			tag := ""
			if br.ID == b.Speculation.WinnerID {
				tag = " [WINNER]"
			}
			extra := br.Eliminated
			if extra == "" {
				extra = br.ProbeNote
			}
			if extra != "" {
				extra = " — " + extra
			}
			fmt.Fprintf(&out, "- %s%s: %s (%s)%s\n", br.ID, tag, br.Hypothesis, br.Status, extra)
		}
		if b.Speculation.BudgetSummary != "" {
			fmt.Fprintf(&out, "  预算：%s\n", b.Speculation.BudgetSummary)
		}
	}

	out.WriteString("\n风险与说明\n")
	if len(b.RiskFlags) == 0 {
		out.WriteString("  - 未发现高危 AST、测试削弱或编译指令变更\n")
	} else {
		for _, rf := range b.RiskFlags {
			fmt.Fprintf(&out, "  - [%s/%s] %s (%s)\n", rf.Severity, rf.Kind, rf.Message, rf.Location)
		}
	}
	for _, rr := range b.RemainingRisks {
		fmt.Fprintf(&out, "  - 剩余风险：%s\n", rr)
	}
	if b.ReadyToApply {
		out.WriteString("  - 建议：必需验收项均已通过且版本一致，可执行 /review apply 合入\n")
	} else {
		out.WriteString("  - 建议：存在未通过、未运行或过期项，请先修复或补充验证\n")
	}
	out.WriteString("  - 操作：/review run [pkg...] 重新验证 | /review apply 应用补丁 | /review comment <批注> 定向返工 | /review json\n")
	return out.String()
}

// RenderJSON renders the Bundle as indented JSON.
func RenderJSON(b *Bundle) (string, error) {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// FormatRevisionPrompt builds a structured follow-up prompt turning a human
// review comment into a targeted rework turn with exact snapshot and risk
// context.
func FormatRevisionPrompt(b *Bundle, note string) string {
	var out strings.Builder
	out.WriteString("Review feedback on current candidate")
	if b != nil && b.CandidateSnapshotID != "" {
		fmt.Fprintf(&out, " (%s)", b.CandidateSnapshotID)
	}
	out.WriteString(":\n")
	out.WriteString(strings.TrimSpace(note))
	out.WriteString("\n")
	if b != nil && len(b.RiskFlags) > 0 {
		out.WriteString("\nCurrent risk flags to keep in mind:\n")
		for _, rf := range b.RiskFlags {
			fmt.Fprintf(&out, "- [%s] %s (%s)\n", rf.Kind, rf.Message, rf.Location)
		}
	}
	out.WriteString("\nNote: any edit will mark prior verification evidence stale; re-run verification after updating.")
	return out.String()
}

func formatStatus(st verification.Status, prov verification.Provenance) string {
	label := strings.ToUpper(string(st))
	switch st {
	case verification.StatusPassed:
		label = "PASS"
	case verification.StatusFailed:
		label = "FAIL"
	case verification.StatusSkipped:
		label = "NOT RUN / SKIPPED"
	case verification.StatusInconclusive:
		label = "INCONCLUSIVE"
	case verification.StatusStale:
		label = "STALE"
	case verification.StatusCancelled:
		label = "CANCELLED"
	case verification.StatusInfrastructureError:
		label = "INFRA ERROR"
	}
	if prov == verification.ProvenanceModelClaimed {
		return label + " (MODEL CLAIMED - UNVERIFIED)"
	}
	return label
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
