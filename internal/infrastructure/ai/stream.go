package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// 流式与非流式响应共用同一解码器：各协议文件负责解析事件或响应体，这里负责内容块汇总和终态校验。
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

// deliver 把非流式响应中的完整内容块写入结果，并发出与流式一致的增量事件。
func (d *streamDecoder) deliver(b Block) {
	d.message.Content = append(d.message.Content, b)
	d.notify(b)
}

func (d *streamDecoder) notify(b Block) {
	switch {
	case b.Type == "text" && b.Text != "":
		d.emit.Send(Event{Type: "text_delta", Text: b.Text})
	case b.Type == "thinking" && b.Thinking != "":
		d.emit.Send(Event{Type: "thinking_delta", Text: b.Thinking})
	}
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

// complete 解析非流式响应体。
func (d *streamDecoder) complete(data []byte) error {
	switch d.api {
	case "anthropic-messages":
		return d.anthropicMessage(data)
	case "openai-completions":
		return d.completionMessage(data)
	default:
		return d.responseMessage(data)
	}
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
