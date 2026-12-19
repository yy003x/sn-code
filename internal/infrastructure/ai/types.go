package ai

import (
	"encoding/json"
	"strings"
	"time"
)

// 会话中的消息沿用 Pi 的字段；各 Provider 的线协议只在适配器内转换。
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"thinkingSignature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Data      string          `json:"data,omitempty"`
	MimeType  string          `json:"mimeType,omitempty"`
}

type Usage struct {
	Input       int `json:"input"`
	Output      int `json:"output"`
	CacheRead   int `json:"cacheRead"`
	CacheWrite  int `json:"cacheWrite"`
	TotalTokens int `json:"totalTokens"`
}

type Message struct {
	Role       string  `json:"role"`
	Content    []Block `json:"content"`
	API        string  `json:"api,omitempty"`
	Provider   string  `json:"provider,omitempty"`
	Model      string  `json:"model,omitempty"`
	StopReason string  `json:"stopReason,omitempty"`
	ToolCallID string  `json:"toolCallId,omitempty"`
	ToolName   string  `json:"toolName,omitempty"`
	IsError    bool    `json:"isError,omitempty"`
	Usage      Usage   `json:"usage,omitempty"`
	Timestamp  int64   `json:"timestamp"`
}

func (m *Message) UnmarshalJSON(data []byte) error {
	type plain Message
	var envelope struct {
		*plain
		Content json.RawMessage `json:"content"`
	}
	envelope.plain = (*plain)(m)
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	var text string
	if json.Unmarshal(envelope.Content, &text) == nil {
		m.Content = []Block{{Type: "text", Text: text}}
		return nil
	}
	return json.Unmarshal(envelope.Content, &m.Content)
}

func Text(role, text string) Message {
	return Message{Role: role, Content: []Block{{Type: "text", Text: text}}, Timestamp: time.Now().UnixMilli()}
}

func (m Message) Text() string {
	var b strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func (m Message) Calls() []Block {
	var calls []Block
	for _, c := range m.Content {
		if c.Type == "toolCall" {
			calls = append(calls, c)
		}
	}
	return calls
}

type Model struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Provider         string             `json:"provider"`
	API              string             `json:"api"`
	BaseURL          string             `json:"baseUrl"`
	Reasoning        bool               `json:"reasoning"`
	Input            []string           `json:"input,omitempty"`
	ContextWindow    int                `json:"contextWindow"`
	MaxTokens        int                `json:"maxTokens"`
	Headers          map[string]string  `json:"headers,omitempty"`
	Compat           map[string]any     `json:"compat,omitempty"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap,omitempty"`
	KeySource        string             `json:"-"`
	AuthHeader       *bool              `json:"-"`
}

func (m Model) Selector() string { return m.Provider + "/" + m.ID }

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Event struct {
	SchemaVersion int             `json:"schemaVersion,omitempty"`
	Result        *Result         `json:"result,omitempty"`
	Usage         *Usage          `json:"usage,omitempty"`
	Type          string          `json:"type"`
	Text          string          `json:"text,omitempty"`
	Message       *Message        `json:"message,omitempty"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	ToolName      string          `json:"toolName,omitempty"`
	Arguments     json.RawMessage `json:"arguments,omitempty"`
	Error         string          `json:"error,omitempty"`
}

type Result struct {
	Status     string `json:"status"`
	SessionID  string `json:"sessionId,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
	Usage      Usage  `json:"usage"`
	Error      *Error `json:"error,omitempty"`
}

func (u *Usage) Add(v Usage) {
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.TotalTokens += v.TotalTokens
}

func Terminal(sessionID, stop string, usage Usage, err error) Event {
	r := &Result{Status: "success", SessionID: sessionID, StopReason: stop, Usage: usage, Error: ErrorInfo(err, "agent")}
	if r.Error != nil {
		r.Status = "failed"
		if r.Error.Code == "cancelled" {
			r.Status = "cancelled"
		}
	}
	return Event{Type: "result", SchemaVersion: 1, Result: r}
}

type Emit func(Event)

func ValidThinking(s string) bool {
	switch s {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func (emit Emit) Send(e Event) {
	if emit != nil {
		emit(e)
	}
}
