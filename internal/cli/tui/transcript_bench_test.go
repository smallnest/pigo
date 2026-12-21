package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func benchmarkTranscriptHistory(blocks int) transcript {
	tr := newTranscript(DefaultTheme())
	tr.setSize(120, 40)
	for i := 0; i < blocks; i++ {
		if i%2 == 0 {
			tr.addUser(fmt.Sprintf("prompt %d: inspect the repository and summarize the implementation details", i))
			continue
		}
		tr.finalizeTurn(agentcore.AssistantMessage{
			Content: agentcore.ContentList{agentcore.NewTextContent(
				fmt.Sprintf("response %d: **important** result with `code` and a short explanation of the findings", i),
			)},
		})
	}
	return tr
}

func BenchmarkTranscriptStreamingDeltaWithLongHistory(b *testing.B) {
	tr := benchmarkTranscriptHistory(100)
	baseBlocks := len(tr.blocks)
	tr.follow = true
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tr.blocks = tr.blocks[:baseBlocks]
		tr.activeAssistant = -1
		for j := 0; j < 200; j++ {
			tr.appendDelta("token value ")
		}
	}
}

func BenchmarkTranscriptStreamingBatchedDeltaWithLongHistory(b *testing.B) {
	tr := benchmarkTranscriptHistory(100)
	baseBlocks := len(tr.blocks)
	batch := strings.Repeat("token value ", 8)
	tr.follow = true
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tr.blocks = tr.blocks[:baseBlocks]
		tr.activeAssistant = -1
		for j := 0; j < 25; j++ {
			tr.appendDelta(batch)
		}
	}
}
