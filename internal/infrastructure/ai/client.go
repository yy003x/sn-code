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
	// 以下生成参数供直接调用使用；为空时请求体与智能体原有行为一致。
	Temperature *float64
	TopP        *float64
	Stop        []string
	// NoStream 让本次请求使用整包响应；模型配置 compat.supportsStreaming=false 时同样生效。
	NoStream bool
	// ExtraBody 合入请求体顶层，承载厂商特有参数；不能覆盖 sn-code 已设置或会改变会话语义的字段。
	ExtraBody map[string]json.RawMessage
	// Wire 非空时记录最后一次尝试的请求体与原始响应，供调用方原样输出。
	Wire *Wire
}

// Wire 只在调用方显式要求时记录；SSE 响应按事件逐条保存，非流式响应保存单个 JSON。
type Wire struct {
	Request  json.RawMessage   `json:"request"`
	Response []json.RawMessage `json:"response"`
	Stream   bool              `json:"stream"`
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

// 非流式响应体的读取上限，防止异常网关返回无界内容。
const maxResponseBytes = 64 << 20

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
	if in.Wire != nil {
		*in.Wire = Wire{}
	}
	// 填充默认预算前校验，区分显式上限和协议自身的默认行为。
	if err := validateOptions(in); err != nil {
		return result, err
	}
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
	stream := m.Streaming() && !in.NoStream
	if !stream && m.API == "openai-codex-responses" {
		return result, fmt.Errorf("Codex Responses requires streaming responses")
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
	if err := applyOptions(body, in, stream); err != nil {
		return result, err
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return result, err
	}
	if in.Wire != nil {
		in.Wire.Request = encoded
		in.Wire.Stream = stream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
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
	idle := c.IdleTimeout
	if idle <= 0 {
		idle = defaultIdleTimeout
	}
	client := c.HTTP
	if client == nil {
		// 整包网关可能生成完才发响应头。首包等待也受空闲时限和总调用 context 约束。
		switch {
		case stream:
			client = streamHTTP
		case idle == defaultIdleTimeout:
			client = wholeHTTP
		default:
			client = newHTTPClient(idle)
			defer client.CloseIdleConnections()
		}
	}
	phase = "request"
	res, err := client.Do(req)
	if err != nil {
		return result, fmt.Errorf("%s request: %w", m.Provider, err)
	}
	defer res.Body.Close()
	bodyReader := idleReader{res.Body, idle}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		b, readErr := io.ReadAll(io.LimitReader(bodyReader, 8192))
		if readErr != nil {
			return result, readErr
		}
		b = safeErrorBody(b, secrets)
		in.Wire.capture(b)
		return result, httpError(m.Provider, res.StatusCode, string(b), retryAfter(res.Header.Get("Retry-After")))
	}
	emit.Send(Event{Type: "message_start", Message: &result})
	decoder := streamDecoder{message: &result, emit: emit, api: m.API, blocks: map[int]*streamBlock{}}
	// 部分网关以 HTTP 200 返回协议错误，整包和 SSE 错误事件都可能回显认证信息。
	capture := func(data []byte, decodeErr error) error {
		if in.Wire != nil && decodeErr != nil {
			data = safeErrorBody(data, secrets)
		}
		in.Wire.capture(data)
		return decodeErr
	}
	if stream {
		if !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
			return result, fmt.Errorf("%s returned %q; streaming SSE response required", m.Provider, res.Header.Get("Content-Type"))
		}
		phase = "stream"
		err = readSSE(bodyReader, func(data []byte) error {
			return capture(data, decoder.accept(data))
		})
		if err == nil && !decoder.done {
			err = fmt.Errorf("%s stream ended before completion", m.Provider)
		}
	} else {
		if strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
			return result, fmt.Errorf("%s returned an SSE stream for a non-streaming request", m.Provider)
		}
		phase = "response"
		var b []byte
		b, err = io.ReadAll(io.LimitReader(bodyReader, maxResponseBytes+1))
		if err == nil && len(b) > maxResponseBytes {
			err = fmt.Errorf("%s response exceeds %d bytes", m.Provider, maxResponseBytes)
		}
		if err == nil {
			err = capture(b, decoder.complete(b))
		}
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

// capture 只保存合法 JSON；SSE 的 [DONE] 等控制行不属于响应内容。
func (w *Wire) capture(data []byte) {
	if w == nil || !json.Valid(data) {
		return
	}
	w.Response = append(w.Response, append(json.RawMessage(nil), data...))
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
