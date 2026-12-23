// Package call 编排一次直接模型调用：选模型、取凭据、发出单个请求并返回助手消息。
// 它不执行工具、不写会话；模型请求的工具调用原样交还调用方，由调用方决定后续轮次。
package call

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/auth"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

// Input 是请求文件和入口参数共用的调用内容；消息沿用会话的 Pi 消息格式。
type Input struct {
	System   string       `json:"system,omitempty"`
	Messages []ai.Message `json:"messages"`
	Tools    []ai.Tool    `json:"tools,omitempty"`
	Options  Generation   `json:"options,omitempty"`
}

// Generation 是与协议无关的生成参数；ExtraBody 合入请求体顶层，承载厂商特有字段。
type Generation struct {
	Thinking    string                     `json:"thinking,omitempty"`
	MaxTokens   *int                       `json:"maxTokens,omitempty"`
	Temperature *float64                   `json:"temperature,omitempty"`
	TopP        *float64                   `json:"topP,omitempty"`
	Stop        []string                   `json:"stop,omitempty"`
	ExtraBody   map[string]json.RawMessage `json:"extraBody,omitempty"`
}

// Options 是传输层控制，不进入请求内容。
type Options struct {
	Model       string
	NoStream    bool
	Timeout     time.Duration
	IdleTimeout time.Duration
	Attempts    int
	Observe     func(ai.Observation)
	// Wire 非空时记录最后一次尝试的请求体与原始响应。
	Wire *ai.Wire
}

const (
	StateCompleted      = "completed"
	StateRequiresAction = "requires_action"
)

// Result 的 state 为 requires_action 时，message 中的 toolCall 块需要调用方执行后再发起下一次调用。
type Result struct {
	State   string     `json:"state"`
	Message ai.Message `json:"message"`
}

// Run 只发起一次模型请求（含输出前的重试），不重放已经产生输出的请求。
func Run(ctx context.Context, c *config.Config, in Input, o Options, emit ai.Emit) (Result, error) {
	model, err := c.Select(o.Model)
	if err != nil {
		return Result{}, ai.ErrorInfo(err, "validation")
	}
	if err := Validate(in, model); err != nil {
		return Result{}, ai.ErrorInfo(err, "validation")
	}
	thinking := in.Options.Thinking
	if thinking == "" {
		thinking = c.Settings.Thinking
	}
	client := auth.Store{Dir: c.Dir}.Client()
	client.Timeout, client.IdleTimeout, client.MaxAttempts, client.Observe = o.Timeout, o.IdleTimeout, o.Attempts, o.Observe
	request := ai.Request{
		Model: model, System: in.System, Messages: in.Messages, Tools: in.Tools, Thinking: thinking,
		Temperature: in.Options.Temperature, TopP: in.Options.TopP, Stop: in.Options.Stop,
		ExtraBody: in.Options.ExtraBody, NoStream: o.NoStream, Wire: o.Wire,
		// Codex 以会话 ID 作为缓存键和请求头；单次调用使用一次性 ID，不关联任何会话。
		SessionID: rand.Text(),
	}
	if in.Options.MaxTokens != nil {
		request.MaxTokens = *in.Options.MaxTokens
	}
	message, err := client.Complete(ctx, request, emit)
	if err != nil {
		return Result{Message: message}, err
	}
	state := StateCompleted
	switch message.StopReason {
	case "length":
		return Result{Message: message}, &ai.Error{Code: "output_limit_exceeded", Phase: "response", Message: "model output reached its token limit; response is incomplete"}
	case "toolUse":
		state = StateRequiresAction
	}
	return Result{State: state, Message: message}, nil
}

// Validate 在发出请求前检查消息结构，避免把明显无效的对话交给 Provider 再解析错误。
func Validate(in Input, model ai.Model) error {
	if in.Options.Thinking != "" && !ai.ValidThinking(in.Options.Thinking) {
		return fmt.Errorf("invalid thinking level %q", in.Options.Thinking)
	}
	if in.Options.MaxTokens != nil && *in.Options.MaxTokens <= 0 {
		return fmt.Errorf("maxTokens must be positive")
	}
	if len(in.Messages) == 0 {
		return fmt.Errorf("at least one message is required")
	}
	if last := in.Messages[len(in.Messages)-1].Role; last != "user" && last != "toolResult" {
		return fmt.Errorf("the last message must be user or toolResult, got %q", last)
	}
	calls := map[string]bool{}
	for i, m := range in.Messages {
		switch m.Role {
		case "user", "assistant":
		case "toolResult":
			if m.ToolCallID == "" || !calls[m.ToolCallID] {
				return fmt.Errorf("message %d: toolResult must reference an earlier assistant toolCall id", i+1)
			}
		default:
			return fmt.Errorf("message %d: role must be user, assistant or toolResult", i+1)
		}
		// 工具结果可以为空输出，用户与助手消息必须有内容。
		if len(m.Content) == 0 && m.Role != "toolResult" {
			return fmt.Errorf("message %d: content is required", i+1)
		}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text == "" && m.Role != "toolResult" {
					return fmt.Errorf("message %d: text block requires text", i+1)
				}
			case "image":
				if b.Data == "" || b.MimeType == "" {
					return fmt.Errorf("message %d: image requires data and mimeType", i+1)
				}
				if m.Role == "assistant" {
					return fmt.Errorf("message %d: assistant messages cannot carry images", i+1)
				}
				if !slices.Contains(model.Input, "image") {
					return fmt.Errorf("model %s does not accept image input", model.Selector())
				}
			case "toolCall":
				if m.Role != "assistant" || b.ID == "" || b.Name == "" || !json.Valid(b.Arguments) {
					return fmt.Errorf("message %d: toolCall must be in an assistant message with id, name and JSON arguments", i+1)
				}
				calls[b.ID] = true
			case "thinking":
				if m.Role != "assistant" {
					return fmt.Errorf("message %d: thinking blocks belong to assistant messages", i+1)
				}
			default:
				return fmt.Errorf("message %d: unsupported content type %q", i+1, b.Type)
			}
		}
	}
	names := map[string]bool{}
	for _, t := range in.Tools {
		if t.Name == "" || names[t.Name] {
			return fmt.Errorf("tool names must be non-empty and unique")
		}
		names[t.Name] = true
		var schema map[string]any
		if json.Unmarshal(t.Parameters, &schema) != nil {
			return fmt.Errorf("tool %s: parameters must be a JSON Schema object", t.Name)
		}
	}
	return nil
}
