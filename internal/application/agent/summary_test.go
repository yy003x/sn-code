package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestSummaryBoundsToolResultsAndOmitsImageAndReasoning(t *testing.T) {
	input := []ai.Message{{Role: "toolResult", Content: []ai.Block{{Type: "text", Text: strings.Repeat("x", 9000)}, {Type: "image", Data: "private-base64", MimeType: "image/png"}}}, {Role: "assistant", Content: []ai.Block{{Type: "thinking", Thinking: "private-thought", Signature: "private-signature"}}}}
	s := summaryTranscript(input)
	if len(s) > 2500 || strings.Contains(s, "private-") || !strings.Contains(s, "truncated") || !strings.Contains(s, "image/png") {
		t.Fatal(s)
	}
	if len(input[0].Content[0].Text) != 9000 {
		t.Fatal("original history changed")
	}
	r := ai.Request{System: "system", Tools: []ai.Tool{{Name: "large", Parameters: json.RawMessage(`{"description":"` + strings.Repeat("x", 3000) + `"}`)}}}
	if requestEstimate(r) < 1000 {
		t.Fatal("tool schema omitted from budget")
	}
}
