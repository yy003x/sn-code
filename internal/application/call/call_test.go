package call

import (
	"encoding/json"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestValidateRejectsInvalidMessageStructure(t *testing.T) {
	model := ai.Model{Provider: "p", ID: "m", Input: []string{"text"}}
	for _, in := range []Input{
		{},
		{Messages: []ai.Message{ai.Text("user", "")}},
		{Messages: []ai.Message{ai.Text("user", "q")}, Options: Generation{MaxTokens: new(int)}},
		{Messages: []ai.Message{{Role: "assistant", Content: []ai.Block{{Type: "text", Text: "a"}}}}},
		{Messages: []ai.Message{{Role: "toolResult", ToolCallID: "nope"}}},
		{Messages: []ai.Message{{Role: "user", Content: []ai.Block{{Type: "image", Data: "x", MimeType: "image/png"}}}}},
		{Messages: []ai.Message{ai.Text("user", "q")}, Tools: []ai.Tool{{Name: "t", Parameters: json.RawMessage(`[]`)}}},
		{Messages: []ai.Message{ai.Text("user", "q")}, Options: Generation{Thinking: "huge"}},
	} {
		if Validate(in, model) == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
}

func TestImageRequiresDeclaredInput(t *testing.T) {
	in := Input{Messages: []ai.Message{{Role: "user", Content: []ai.Block{{Type: "image", Data: "aQ==", MimeType: "image/png"}}}}}
	for _, input := range [][]string{nil, {}, {"text"}} {
		if err := Validate(in, ai.Model{Input: input}); err == nil {
			t.Fatalf("accepted image with input=%v", input)
		}
	}
	if err := Validate(in, ai.Model{Input: []string{"image"}}); err != nil {
		t.Fatal(err)
	}
}
