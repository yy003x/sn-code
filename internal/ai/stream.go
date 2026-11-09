package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type streamBlock struct {
	block     Block
	arguments strings.Builder
}
type streamDecoder struct {
	message       *Message
	emit          Emit
	api           string
	blocks        map[int]*streamBlock
	done          bool
	authoritative bool
}

func (d *streamDecoder) block(index int, kind string) *streamBlock {
	b := d.blocks[index]
	if b == nil {
		b = &streamBlock{block: Block{Type: kind}}
		d.blocks[index] = b
	}
	return b
}

func (d *streamDecoder) text(index int, text string, thinking bool) {
	if text == "" {
		return
	}
	kind := "text"
	event := "text_delta"
	if thinking {
		kind = "thinking"
		event = "thinking_delta"
	}
	b := d.block(index, kind)
	if thinking {
		b.block.Thinking += text
	} else {
		b.block.Text += text
	}
	d.emit.Send(Event{Type: event, Text: text})
}

func (d *streamDecoder) accept(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		if d.api == "openai-completions" && !d.done {
			return fmt.Errorf("completion stream ended without a finish_reason")
		}
		return nil
	}
	switch d.api {
	case "anthropic-messages":
		return d.anthropic(data)
	case "openai-completions":
		return d.completions(data)
	default:
		return d.responses(data)
	}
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

func (d *streamDecoder) completions(data []byte) error {
	var e struct {
		Choices []struct {
			Finish string `json:"finish_reason"`
			Delta  struct {
				Content       string `json:"content"`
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
	for _, call := range c.Delta.Calls {
		b := d.block(2+call.Index, "toolCall")
		if call.ID != "" {
			b.block.ID = call.ID
		}
		b.block.Name += call.Function.Name
		b.arguments.WriteString(call.Function.Arguments)
	}
	if c.Finish != "" {
		d.message.StopReason = stopReason(c.Finish)
		d.done = true
	}
	return nil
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

func (d *streamDecoder) responses(data []byte) error {
	var e struct {
		Type     string          `json:"type"`
		Index    int             `json:"output_index"`
		Delta    string          `json:"delta"`
		Item     json.RawMessage `json:"item"`
		Message  string          `json:"message"`
		Response struct {
			Output []json.RawMessage `json:"output"`
			Usage  json.RawMessage   `json:"usage"`
			Error  struct {
				Message string `json:"message"`
			} `json:"error"`
			Incomplete struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return fmt.Errorf("invalid Responses event: %w", err)
	}
	switch e.Type {
	case "error":
		return fmt.Errorf("Responses API: %s", e.Message)
	case "response.failed":
		return fmt.Errorf("Responses API failed: %s", e.Response.Error.Message)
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
		d.message.Content = nil
		for _, raw := range e.Response.Output {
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
		d.authoritative = len(e.Response.Output) > 0
		d.done = true
		d.message.StopReason = "stop"
		if e.Type == "response.incomplete" {
			if e.Response.Incomplete.Reason != "max_output_tokens" {
				return fmt.Errorf("incomplete response: %s", e.Response.Incomplete.Reason)
			}
			d.message.StopReason = "length"
		}
		d.openaiUsage(e.Response.Usage, false)
	}
	return nil
}

func (d *streamDecoder) openaiUsage(raw json.RawMessage, completion bool) {
	var u struct {
		Input        int `json:"input_tokens"`
		Output       int `json:"output_tokens"`
		Prompt       int `json:"prompt_tokens"`
		Completion   int `json:"completion_tokens"`
		InputDetails struct {
			Cached int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		PromptDetails struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return
	}
	if completion {
		d.message.Usage.Input = max(0, u.Prompt-u.PromptDetails.Cached)
		d.message.Usage.Output = u.Completion
		d.message.Usage.CacheRead = u.PromptDetails.Cached
	} else {
		d.message.Usage.Input = max(0, u.Input-u.InputDetails.Cached)
		d.message.Usage.Output = u.Output
		d.message.Usage.CacheRead = u.InputDetails.Cached
	}
}

func (d *streamDecoder) finish() error {
	if !d.authoritative {
		indices := make([]int, 0, len(d.blocks))
		for i := range d.blocks {
			indices = append(indices, i)
		}
		sort.Ints(indices)
		for _, i := range indices {
			b := d.blocks[i]
			if b.block.Type == "toolCall" && b.arguments.Len() > 0 {
				b.block.Arguments = json.RawMessage(b.arguments.String())
			}
			d.message.Content = append(d.message.Content, b.block)
		}
	}
	seen := map[string]bool{}
	for _, b := range d.message.Calls() {
		if b.ID == "" || b.Name == "" || !json.Valid(b.Arguments) {
			return fmt.Errorf("provider returned incomplete tool call %q", b.Name)
		}
		if seen[b.ID] {
			return fmt.Errorf("provider returned duplicate tool call id %q", b.ID)
		}
		seen[b.ID] = true
	}
	if len(d.message.Calls()) > 0 && d.message.StopReason != "length" {
		d.message.StopReason = "toolUse"
	}
	if d.message.StopReason == "" {
		d.message.StopReason = "stop"
	}
	u := &d.message.Usage
	u.TotalTokens = u.Input + u.Output + u.CacheRead + u.CacheWrite
	return nil
}

func stopReason(reason string) string {
	switch reason {
	case "tool_use", "tool_calls", "function_call":
		return "toolUse"
	case "max_tokens", "length":
		return "length"
	default:
		return "stop"
	}
}
