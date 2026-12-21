package compaction

import (
	"fmt"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func benchmarkMessages(count int) agentcore.MessageList {
	messages := make(agentcore.MessageList, 0, count)
	for i := 0; i < count; i++ {
		messages = append(messages, agentcore.UserMessage{
			Content: agentcore.ContentList{
				agentcore.NewTextContent(fmt.Sprintf("message %d: inspect the repository and summarize the implementation details", i)),
			},
		})
	}
	return messages
}

func BenchmarkEstimateContextTokensWithoutUsage(b *testing.B) {
	messages := benchmarkMessages(200)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = EstimateContextTokens(messages)
	}
}

func BenchmarkEstimateContextTokensWithTrailingUsage(b *testing.B) {
	messages := benchmarkMessages(200)
	messages[100] = agentcore.AssistantMessage{
		Usage: &agentcore.Usage{InputTokens: 1000, OutputTokens: 200},
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = EstimateContextTokens(messages)
	}
}
