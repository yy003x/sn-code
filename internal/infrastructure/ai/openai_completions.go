package ai

import (
	"encoding/json"
	"fmt"
	"strings"
)

func completionRequest(r Request) map[string]any {
	messages := []any{map[string]any{"role": "system", "content": r.System}}
	for i := 0; i < len(r.Messages); i++ {
		m := r.Messages[i]
		if m.Role == "toolResult" {
			var images []any
			for ; i < len(r.Messages) && r.Messages[i].Role == "toolResult"; i++ {
				result := r.Messages[i]
				text := result.Text()
				if text == "" {
					text = "(see attached image or empty tool output)"
				}
				messages = append(messages, map[string]any{"role": "tool", "tool_call_id": result.ToolCallID, "content": text})
				for _, b := range result.Content {
					if b.Type == "image" {
						images = append(images, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + b.MimeType + ";base64," + b.Data}})
					}
				}
			}
			i--
			// Chat Completions 的 tool 消息不接收图片；先补齐全部结果，再发送图片用户消息。
			if len(images) > 0 {
				messages = append(messages, map[string]any{"role": "user", "content": images})
			}
			continue
		}
		var content []any
		var calls []any
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				content = append(content, map[string]string{"type": "text", "text": b.Text})
			case "image":
				content = append(content, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + b.MimeType + ";base64," + b.Data}})
			case "toolCall":
				calls = append(calls, map[string]any{"id": b.ID, "type": "function", "function": map[string]string{"name": b.Name, "arguments": string(b.Arguments)}})
			}
		}
		entry := map[string]any{"role": m.Role, "content": content}
		if len(calls) > 0 {
			entry["tool_calls"] = calls
		}
		messages = append(messages, entry)
	}
	body := map[string]any{"model": r.Model.ID, "messages": messages, "stream": true, "stream_options": map[string]bool{"include_usage": true}}
	tokenField := "max_tokens"
	if v, ok := r.Model.Compat["maxTokensField"].(string); ok && v != "" {
		tokenField = v
	}
	body[tokenField] = r.MaxTokens
	var tools []any
	for _, t := range r.Tools {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": schema(t)}})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if r.Model.Reasoning && r.Thinking != "" && r.Thinking != "off" {
		body["reasoning_effort"] = r.Thinking
	}
	if v, ok := r.Model.Compat["supportsUsageInStreaming"].(bool); ok && !v {
		delete(body, "stream_options")
	}
	return body
}

func (d *streamDecoder) completions(data []byte) error {
	var e struct {
		Choices []struct {
			Finish string `json:"finish_reason"`
			Delta  struct {
				Content       string `json:"content"`
				Refusal       string `json:"refusal"`
				Reasoning     string `json:"reasoning_content"`
				ReasoningText string `json:"reasoning"`
				Calls         []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return fmt.Errorf("invalid completion event: %w", err)
	}
	if e.Error.Message != "" {
		return fmt.Errorf("completion API: %s", e.Error.Message)
	}
	if e.Usage != nil {
		d.openaiUsage(e.Usage, true)
	}
	if len(e.Choices) == 0 {
		return nil
	}
	c := e.Choices[0]
	d.text(0, c.Delta.Reasoning+c.Delta.ReasoningText, true)
	d.text(1, c.Delta.Content, false)
	d.text(1, c.Delta.Refusal, false)
	for _, call := range c.Delta.Calls {
		b := d.block(2+call.Index, "toolCall")
		if call.ID != "" {
			b.block.ID = call.ID
		}
		b.block.Name += call.Function.Name
		b.arguments.WriteString(call.Function.Arguments)
	}
	if strings.TrimSpace(c.Finish) != "" {
		d.message.StopReason = stopReason(c.Finish)
		d.done = true
	}
	return nil
}

// completionMessage 解析非流式 Chat Completions 响应；content 兼容字符串和文本片段数组。
func (d *streamDecoder) completionMessage(data []byte) error {
	var r struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content       json.RawMessage `json:"content"`
				Refusal       string          `json:"refusal"`
				Reasoning     string          `json:"reasoning_content"`
				ReasoningText string          `json:"reasoning"`
				Calls         []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("invalid completion response: %w", err)
	}
	if r.Error.Message != "" {
		return fmt.Errorf("completion API: %s", r.Error.Message)
	}
	if len(r.Choices) == 0 {
		return fmt.Errorf("completion response has no choices")
	}
	c := r.Choices[0]
	if strings.TrimSpace(c.Finish) == "" {
		return fmt.Errorf("completion response ended without a finish_reason")
	}
	text, err := completionText(c.Message.Content)
	if err != nil {
		return err
	}
	if thinking := c.Message.Reasoning + c.Message.ReasoningText; thinking != "" {
		d.deliver(Block{Type: "thinking", Thinking: thinking})
	}
	if text != "" {
		d.deliver(Block{Type: "text", Text: text})
	}
	if c.Message.Refusal != "" {
		d.deliver(Block{Type: "text", Text: c.Message.Refusal})
	}
	for _, call := range c.Message.Calls {
		d.deliver(Block{Type: "toolCall", ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)})
	}
	if r.Usage != nil {
		d.openaiUsage(r.Usage, true)
	}
	d.message.StopReason = stopReason(c.Finish)
	d.authoritative = true
	d.done = true
	return nil
}

func completionText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("completion message content must be a string or text parts")
	}
	for _, p := range parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	return text, nil
}
