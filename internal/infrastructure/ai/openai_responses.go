package ai

import (
	"encoding/json"
	"fmt"
	"strings"
)

// responsesRequest 同时服务 OpenAI Responses 与 Codex Responses；Codex 差异只在末尾调整。
func responsesRequest(r Request) map[string]any {
	var input []any
	for _, m := range r.Messages {
		if m.Role == "toolResult" {
			var output any = m.Text()
			var parts []any
			if m.Text() != "" {
				parts = append(parts, map[string]string{"type": "input_text", "text": m.Text()})
			}
			hasImage := false
			for _, b := range m.Content {
				if b.Type == "image" {
					hasImage = true
					parts = append(parts, map[string]string{"type": "input_image", "detail": "auto", "image_url": "data:" + b.MimeType + ";base64," + b.Data})
				}
			}
			if hasImage {
				output = parts
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": output})
			continue
		}
		var content []any
		flush := func() {
			if len(content) > 0 {
				input = append(input, map[string]any{"type": "message", "role": m.Role, "content": content})
				content = nil
			}
		}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				kind := "input_text"
				if m.Role == "assistant" {
					kind = "output_text"
				}
				content = append(content, map[string]string{"type": kind, "text": b.Text})
			case "image":
				content = append(content, map[string]string{"type": "input_image", "image_url": "data:" + b.MimeType + ";base64," + b.Data})
			case "toolCall":
				flush()
				input = append(input, map[string]string{"type": "function_call", "call_id": b.ID, "name": b.Name, "arguments": string(b.Arguments)})
			case "thinking":
				if b.Signature != "" && m.Provider == r.Model.Provider {
					flush()
					var item map[string]any
					if json.Unmarshal([]byte(b.Signature), &item) == nil {
						input = append(input, item)
					}
				}
			}
		}
		flush()
	}
	body := map[string]any{"model": r.Model.ID, "instructions": r.System, "input": input, "stream": true, "store": false}
	var tools []any
	for _, t := range r.Tools {
		tools = append(tools, map[string]any{"type": "function", "name": t.Name, "description": t.Description, "parameters": schema(t), "strict": false})
	}
	if len(tools) > 0 {
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	if r.Model.Reasoning {
		effort := r.Thinking
		if effort == "" || effort == "off" {
			effort = "none"
		}
		if mapped, ok := r.Model.ThinkingLevelMap[r.Thinking]; ok {
			if mapped == nil {
				effort = ""
			} else {
				effort = *mapped
			}
		}
		if effort != "" {
			body["reasoning"] = map[string]string{"effort": effort, "summary": "auto"}
		}
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if r.Model.API == "openai-codex-responses" {
		body["prompt_cache_key"] = r.SessionID
	} else {
		body["max_output_tokens"] = r.MaxTokens
	}
	return body
}

type responseItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
}

// responseBody 是流式终态事件和非流式响应共用的 Response 对象。
type responseBody struct {
	Status string            `json:"status"`
	Output []json.RawMessage `json:"output"`
	Usage  json.RawMessage   `json:"usage"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Incomplete struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

func (d *streamDecoder) responses(data []byte) error {
	var e struct {
		Type     string          `json:"type"`
		Index    int             `json:"output_index"`
		Delta    string          `json:"delta"`
		Item     json.RawMessage `json:"item"`
		Message  string          `json:"message"`
		Response responseBody    `json:"response"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return fmt.Errorf("invalid Responses event: %w", err)
	}
	switch e.Type {
	case "error":
		return fmt.Errorf("Responses API: %s", e.Message)
	case "response.failed":
		message := ""
		if e.Response.Error != nil {
			message = e.Response.Error.Message
		}
		return fmt.Errorf("Responses API failed: %s", message)
	case "response.output_text.delta", "response.refusal.delta":
		d.text(e.Index, e.Delta, false)
	case "response.reasoning_summary_text.delta":
		d.text(e.Index, e.Delta, true)
	case "response.output_item.added":
		var item responseItem
		if err := json.Unmarshal(e.Item, &item); err != nil {
			return err
		}
		if item.Type == "function_call" {
			b := d.block(e.Index, "toolCall")
			b.block.ID = item.CallID
			b.block.Name = item.Name
			b.arguments.WriteString(item.Arguments)
		}
	case "response.function_call_arguments.delta":
		d.block(e.Index, "toolCall").arguments.WriteString(e.Delta)
	case "response.output_item.done":
		var item responseItem
		if err := json.Unmarshal(e.Item, &item); err != nil {
			return err
		}
		if item.Type == "reasoning" {
			d.block(e.Index, "thinking").block.Signature = string(e.Item)
		}
	case "response.completed", "response.incomplete":
		incomplete := e.Type == "response.incomplete"
		if err := d.responseOutput(e.Response, incomplete); err != nil {
			return err
		}
		d.authoritative = len(e.Response.Output) > 0
	}
	return nil
}

// responseMessage 解析非流式 Responses 响应；没有增量事件，输出项和用量以响应体为准。
func (d *streamDecoder) responseMessage(data []byte) error {
	var r responseBody
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("invalid Responses response: %w", err)
	}
	if r.Error != nil && r.Error.Message != "" {
		return fmt.Errorf("Responses API failed: %s", r.Error.Message)
	}
	switch r.Status {
	case "completed", "incomplete":
	default:
		return fmt.Errorf("Responses API returned status %q", r.Status)
	}
	if err := d.responseOutput(r, r.Status == "incomplete"); err != nil {
		return err
	}
	for _, b := range d.message.Content {
		d.notify(b)
	}
	d.authoritative = true
	return nil
}

func (d *streamDecoder) responseOutput(r responseBody, incomplete bool) error {
	d.message.Content = nil
	for _, raw := range r.Output {
		var item responseItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Text != "" {
					d.message.Content = append(d.message.Content, Block{Type: "text", Text: part.Text})
				}
				if part.Refusal != "" {
					d.message.Content = append(d.message.Content, Block{Type: "text", Text: part.Refusal})
				}
			}
		case "function_call":
			d.message.Content = append(d.message.Content, Block{Type: "toolCall", ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)})
		case "reasoning":
			var summary strings.Builder
			for _, p := range item.Summary {
				summary.WriteString(p.Text)
			}
			d.message.Content = append(d.message.Content, Block{Type: "thinking", Thinking: summary.String(), Signature: string(raw)})
		}
	}
	d.done = true
	d.message.StopReason = "stop"
	if incomplete {
		if r.Incomplete.Reason != "max_output_tokens" {
			return fmt.Errorf("incomplete response: %s", r.Incomplete.Reason)
		}
		d.message.StopReason = "length"
	}
	d.openaiUsage(r.Usage, false)
	return nil
}
