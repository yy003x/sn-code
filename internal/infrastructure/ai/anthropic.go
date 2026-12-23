package ai

import (
	"encoding/json"
	"fmt"
	"strings"
)

func anthropicRequest(r Request) map[string]any {
	var messages []map[string]any
	for _, m := range r.Messages {
		var blocks []any
		role := m.Role
		if role == "toolResult" {
			role = "user"
			blocks = []any{map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": anthropicContent(m.Content), "is_error": m.IsError}}
		} else {
			for _, b := range m.Content {
				switch b.Type {
				case "text":
					if b.Text != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": b.Text})
					}
				case "image":
					blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": b.MimeType, "data": b.Data}})
				case "toolCall":
					var args any
					_ = json.Unmarshal(b.Arguments, &args)
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": b.ID, "name": b.Name, "input": args})
				case "thinking":
					if b.Signature != "" && m.Provider == r.Model.Provider {
						blocks = append(blocks, map[string]any{"type": "thinking", "thinking": b.Thinking, "signature": b.Signature})
					}
				}
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if len(messages) > 0 && messages[len(messages)-1]["role"] == role {
			last := messages[len(messages)-1]
			last["content"] = append(last["content"].([]any), blocks...)
		} else {
			messages = append(messages, map[string]any{"role": role, "content": blocks})
		}
	}
	tools := []any{}
	for _, t := range r.Tools {
		tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schema(t)})
	}
	body := map[string]any{"model": r.Model.ID, "system": r.System, "messages": messages, "max_tokens": r.MaxTokens, "stream": true}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if r.Thinking != "" && r.Thinking != "off" && r.Model.Reasoning {
		budget := map[string]int{"minimal": 1024, "low": 2048, "medium": 4096, "high": 8192, "xhigh": 16384, "max": 32768}[r.Thinking]
		if budget > 0 {
			body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": min(budget, max(1024, r.MaxTokens-1024))}
		}
	}
	return body
}

func anthropicContent(blocks []Block) []any {
	var result []any
	for _, b := range blocks {
		if b.Type == "text" {
			result = append(result, map[string]string{"type": "text", "text": b.Text})
		} else if b.Type == "image" {
			result = append(result, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": b.MimeType, "data": b.Data}})
		}
	}
	return result
}

func (d *streamDecoder) anthropic(data []byte) error {
	var e struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Content Block  `json:"-"`
		Block   struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type       string `json:"type"`
			Text       string `json:"text"`
			Thinking   string `json:"thinking"`
			Signature  string `json:"signature"`
			JSON       string `json:"partial_json"`
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
		Message struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Usage json.RawMessage `json:"usage"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return fmt.Errorf("invalid Anthropic event: %w", err)
	}
	switch e.Type {
	case "error":
		return fmt.Errorf("Anthropic: %s", e.Error.Message)
	case "message_start":
		d.anthropicUsage(e.Message.Usage)
	case "content_block_start":
		switch e.Block.Type {
		case "tool_use":
			b := d.block(e.Index, "toolCall")
			b.block.ID = e.Block.ID
			b.block.Name = e.Block.Name
			b.block.Arguments = e.Block.Input
		case "text":
			d.block(e.Index, "text")
			d.text(e.Index, e.Block.Text, false)
		case "thinking":
			d.block(e.Index, "thinking")
			d.text(e.Index, e.Block.Thinking, true)
		}
	case "content_block_delta":
		switch e.Delta.Type {
		case "text_delta":
			d.text(e.Index, e.Delta.Text, false)
		case "thinking_delta":
			d.text(e.Index, e.Delta.Thinking, true)
		case "signature_delta":
			d.block(e.Index, "thinking").block.Signature += e.Delta.Signature
		case "input_json_delta":
			d.block(e.Index, "toolCall").arguments.WriteString(e.Delta.JSON)
		}
	case "message_delta":
		d.message.StopReason = stopReason(e.Delta.StopReason)
		d.anthropicUsage(e.Usage)
	case "message_stop":
		d.done = true
	}
	return nil
}

// anthropicMessage 解析非流式 Messages 响应，内容块与流式结果使用同一套 Block。
func (d *streamDecoder) anthropicMessage(data []byte) error {
	var r struct {
		Type    string `json:"type"`
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      json.RawMessage `json:"usage"`
		Error      struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("invalid Anthropic response: %w", err)
	}
	if r.Type == "error" {
		return fmt.Errorf("Anthropic: %s", r.Error.Message)
	}
	if strings.TrimSpace(r.StopReason) == "" {
		return fmt.Errorf("Anthropic response ended without a stop_reason")
	}
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			d.deliver(Block{Type: "text", Text: c.Text})
		case "thinking":
			d.deliver(Block{Type: "thinking", Thinking: c.Thinking, Signature: c.Signature})
		case "tool_use":
			if len(c.Input) == 0 || c.Input[0] != '{' {
				return fmt.Errorf("provider returned incomplete tool call %q: input must be an object", c.Name)
			}
			d.deliver(Block{Type: "toolCall", ID: c.ID, Name: c.Name, Arguments: c.Input})
		}
	}
	d.message.StopReason = stopReason(r.StopReason)
	d.anthropicUsage(r.Usage)
	d.authoritative = true
	d.done = true
	return nil
}

func (d *streamDecoder) anthropicUsage(raw json.RawMessage) {
	var u struct {
		Input      *int `json:"input_tokens"`
		Output     *int `json:"output_tokens"`
		CacheRead  *int `json:"cache_read_input_tokens"`
		CacheWrite *int `json:"cache_creation_input_tokens"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return
	}
	if u.Input != nil {
		d.message.Usage.Input = *u.Input
	}
	if u.Output != nil {
		d.message.Usage.Output = *u.Output
	}
	if u.CacheRead != nil {
		d.message.Usage.CacheRead = *u.CacheRead
	}
	if u.CacheWrite != nil {
		d.message.Usage.CacheWrite = *u.CacheWrite
	}
}
