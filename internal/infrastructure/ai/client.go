package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Request struct {
	Model     Model
	System    string
	Messages  []Message
	Tools     []Tool
	Thinking  string
	MaxTokens int
	SessionID string
}

type Credentials func(context.Context, Model) (key, account string, err error)

type Client struct {
	HTTP          *http.Client
	Credentials   Credentials
	ResolveHeader func(string) (string, error)
	Timeout       time.Duration
	IdleTimeout   time.Duration
	MaxAttempts   int
	Observe       func(Observation)
}

func (c *Client) completeAttempt(ctx context.Context, in Request, emit Emit) (result Message, resultErr error) {
	m := in.Model
	result = Message{Role: "assistant", API: m.API, Provider: m.Provider, Model: m.ID, Timestamp: time.Now().UnixMilli()}
	secrets := []string{}
	phase := "validation"
	defer func() {
		if resultErr != nil {
			e := ErrorInfo(resultErr, phase)
			e.Message = SafeText(e.Message, secrets...)
			resultErr = e
		}
	}()
	if in.MaxTokens == 0 {
		in.MaxTokens = min(m.MaxTokens, 8192)
	}
	if in.MaxTokens <= 0 {
		in.MaxTokens = 8192
	}
	if m.MaxTokens > 0 && in.MaxTokens > m.MaxTokens {
		return result, fmt.Errorf("max output tokens %d exceeds model limit %d", in.MaxTokens, m.MaxTokens)
	}
	if m.API == "anthropic-messages" && m.Reasoning && ValidThinking(in.Thinking) && in.Thinking != "off" && in.MaxTokens <= 1024 {
		return result, fmt.Errorf("Anthropic thinking requires max output tokens greater than 1024; got %d", in.MaxTokens)
	}
	phase = "authentication"
	key, account, err := c.Credentials(ctx, m)
	if err != nil {
		return result, err
	}
	secrets = append(secrets, key, account)
	phase = "validation"
	var body map[string]any
	var endpoint string
	switch m.API {
	case "anthropic-messages":
		body = anthropicRequest(in)
		endpoint = joinEndpoint(m.BaseURL, "/v1/messages")
	case "openai-completions":
		body = completionRequest(in)
		endpoint = joinEndpoint(m.BaseURL, "/chat/completions")
	case "openai-responses", "openai-codex-responses":
		body = responsesRequest(in)
		endpoint = joinEndpoint(m.BaseURL, "/responses")
		if m.API == "openai-codex-responses" {
			endpoint = joinEndpoint(m.BaseURL, "/codex/responses")
		}
	default:
		return result, fmt.Errorf("unsupported API %q", m.API)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if m.AuthHeader == nil || *m.AuthHeader {
		if m.API == "anthropic-messages" {
			req.Header.Set("x-api-key", key)
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	if m.API == "anthropic-messages" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if m.API == "openai-codex-responses" {
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("chatgpt-account-id", account)
		req.Header.Set("originator", "sn-code")
		req.Header.Set("OpenAI-Beta", "responses=experimental")
		if in.SessionID != "" {
			req.Header.Set("session-id", in.SessionID)
		}
	}
	for name, value := range m.Headers {
		if c.ResolveHeader != nil {
			value, err = c.ResolveHeader(value)
			if err != nil {
				return result, err
			}
		}
		secrets = append(secrets, value)
		if scheme, token, ok := strings.Cut(value, " "); ok && (strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
			secrets = append(secrets, token)
		}
		req.Header.Set(name, value)
	}
	client := c.HTTP
	if client == nil {
		client = defaultHTTP
	}
	phase = "request"
	res, err := client.Do(req)
	if err != nil {
		return result, fmt.Errorf("%s request: %w", m.Provider, err)
	}
	defer res.Body.Close()
	idle := c.IdleTimeout
	if idle <= 0 {
		idle = 90 * time.Second
	}
	bodyReader := idleReader{res.Body, idle}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		b, readErr := io.ReadAll(io.LimitReader(bodyReader, 8192))
		if readErr != nil {
			return result, readErr
		}
		detail := string(b)
		if key != "" {
			detail = strings.ReplaceAll(detail, key, "[redacted]")
		}
		return result, httpError(m.Provider, res.StatusCode, detail, retryAfter(res.Header.Get("Retry-After")))
	}
	emit.Send(Event{Type: "message_start", Message: &result})
	if !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
		return result, fmt.Errorf("%s returned %q; streaming SSE response required", m.Provider, res.Header.Get("Content-Type"))
	}
	decoder := streamDecoder{message: &result, emit: emit, api: m.API, blocks: map[int]*streamBlock{}}
	phase = "stream"
	err = readSSE(bodyReader, decoder.accept)
	if err == nil && !decoder.done {
		err = fmt.Errorf("%s stream ended before completion", m.Provider)
	}
	if err == nil {
		err = decoder.finish()
	}
	if err != nil {
		return result, err
	}
	emit.Send(Event{Type: "message_end", Message: &result})
	return result, nil
}

func joinEndpoint(base, suffix string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, suffix) {
		return base
	}
	if strings.HasPrefix(suffix, "/v1/") && strings.HasSuffix(base, "/v1") {
		return base + strings.TrimPrefix(suffix, "/v1")
	}
	if suffix == "/codex/responses" && strings.HasSuffix(base, "/codex") {
		return base + "/responses"
	}
	return base + suffix
}

func readSSE(reader io.Reader, accept func([]byte) error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 16<<20)
	var data []string
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		joined := strings.Join(data, "\n")
		data = nil
		return accept([]byte(joined))
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return dispatch()
}

func schema(t Tool) any {
	var value any
	_ = json.Unmarshal(t.Parameters, &value)
	return value
}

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
	body := map[string]any{"model": r.Model.ID, "instructions": r.System, "input": input, "stream": true, "store": false, "max_output_tokens": r.MaxTokens}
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
		delete(body, "max_output_tokens")
		body["prompt_cache_key"] = r.SessionID
	}
	return body
}
