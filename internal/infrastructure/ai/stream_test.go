package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func decodeTranscript(t *testing.T, api, wire string) (Message, error) {
	t.Helper()
	m := Message{Role: "assistant"}
	d := streamDecoder{message: &m, api: api, blocks: map[int]*streamBlock{}}
	err := readSSE(strings.NewReader(wire), d.accept)
	if err == nil && !d.done {
		t.Fatal("fixture has no terminal event")
	}
	if err == nil {
		err = d.finish()
	}
	return m, err
}

func TestAnthropicToolFragmentsAndCacheUsage(t *testing.T) {
	wire := `data: {"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":20}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"read","input":{}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"中文.txt\"}"}}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}

data: {"type":"message_stop"}

`
	m, err := decodeTranscript(t, "anthropic-messages", wire)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Calls()) != 1 || string(m.Calls()[0].Arguments) != `{"path":"中文.txt"}` || m.StopReason != "toolUse" {
		t.Fatalf("bad tool result: %+v", m)
	}
	if m.Usage.Input != 3 || m.Usage.CacheRead != 20 || m.Usage.TotalTokens != 27 {
		t.Fatalf("usage: %+v", m.Usage)
	}
}

func TestCompletionsRejectPartialToolArgumentsAndPrematureDone(t *testing.T) {
	for _, wire := range []string{
		"data: [DONE]\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write","arguments":"{\"path\":"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n",
	} {
		_, err := decodeTranscript(t, "openai-completions", wire)
		if err == nil {
			t.Fatal("incomplete output must fail")
		}
	}
}

func TestResponsesUsesCompletedOutputAndPreservesReasoning(t *testing.T) {
	wire := `data: {"type":"response.output_text.delta","output_index":1,"delta":"OK"}

data: {"type":"response.completed","response":{"output":[{"type":"reasoning","id":"rs_1","encrypted_content":"opaque","summary":[{"text":"reason"}]},{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":25,"output_tokens":3,"input_tokens_details":{"cached_tokens":20}}}}

`
	m, err := decodeTranscript(t, "openai-responses", wire)
	if err != nil {
		t.Fatal(err)
	}
	if m.Text() != "OK" || len(m.Content) != 2 || !strings.Contains(m.Content[0].Signature, "encrypted_content") {
		t.Fatalf("lost content: %+v", m)
	}
	if m.Usage.Input != 5 || m.Usage.CacheRead != 20 {
		t.Fatalf("bad usage: %+v", m.Usage)
	}
}

func TestAnthropicThinkingRejectsLowOutputLimit(t *testing.T) {
	client := &Client{}
	for _, level := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		for _, limit := range []int{0, 1, 1023, 1024} {
			r := Request{Model: Model{API: "anthropic-messages", Reasoning: true, MaxTokens: 1024}, Thinking: level, MaxTokens: limit}
			_, err := client.Complete(context.Background(), r, nil)
			if err == nil || !strings.Contains(err.Error(), "Anthropic thinking requires max output tokens greater than 1024") {
				t.Fatalf("thinking=%s max_tokens=%d: expected local parameter error, got %v", level, limit, err)
			}
		}
	}
}

func TestAnthropicThinkingBudgetWithinOutputLimit(t *testing.T) {
	for _, level := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		for _, limit := range []int{1025, 2048, 8192, 65536} {
			r := Request{Model: Model{API: "anthropic-messages", Reasoning: true}, Thinking: level, MaxTokens: limit}
			body := anthropicRequest(r)
			thinking := body["thinking"].(map[string]any)
			budget := thinking["budget_tokens"].(int)
			if thinking["type"] != "enabled" || budget < 1024 || budget >= limit || body["max_tokens"] != limit {
				t.Fatalf("thinking=%s max_tokens=%d: invalid request %+v", level, limit, body)
			}
		}
	}
}

func TestWireAdaptersKeepToolRoundtrip(t *testing.T) {
	call := Block{Type: "toolCall", ID: "call_a", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)}
	result := Text("toolResult", "contents")
	result.ToolCallID = call.ID
	r := Request{Model: Model{ID: "m", API: "anthropic-messages"}, System: "instructions", Messages: []Message{Text("user", "inspect"), {Role: "assistant", Content: []Block{call}}, result}, MaxTokens: 1024}
	for name, body := range map[string]map[string]any{"anthropic": anthropicRequest(r), "completions": completionRequest(r), "responses": responsesRequest(r)} {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(b), "call_a") != 2 || !strings.Contains(string(b), "contents") {
			t.Fatalf("%s lost correlation: %s", name, b)
		}
	}
	if joinEndpoint("https://example.test/v1/", "/v1/messages") != "https://example.test/v1/messages" {
		t.Fatal("duplicated API version")
	}
}

func TestPiStringUserContent(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"role":"user","content":"你好","timestamp":1}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Text() != "你好" {
		t.Fatal(m)
	}
}

func TestToolImagesSurviveAdaptersWithoutBreakingParallelResults(t *testing.T) {
	image := Message{Role: "toolResult", ToolCallID: "image", Content: []Block{{Type: "image", Data: "aGVsbG8=", MimeType: "image/png"}}}
	text := Text("toolResult", "second result")
	text.ToolCallID = "text"
	r := Request{Model: Model{ID: "vision"}, Messages: []Message{image, text}}
	completion := completionRequest(r)
	messages := completion["messages"].([]any)
	if len(messages) != 4 || messages[1].(map[string]any)["role"] != "tool" || messages[2].(map[string]any)["role"] != "tool" || messages[3].(map[string]any)["role"] != "user" {
		t.Fatalf("broken tool adjacency: %+v", messages)
	}
	for name, body := range map[string]map[string]any{"completion": completion, "responses": responsesRequest(r), "anthropic": anthropicRequest(r)} {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "aGVsbG8=") {
			t.Fatalf("%s lost image", name)
		}
	}
}
