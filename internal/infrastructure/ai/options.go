package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// 生成参数与 extra body 的公共限制；各协议的字段映射集中在 applyOptions。
const (
	maxStopSequences     = 4
	maxStopSequenceBytes = 1024
	maxExtraKeyBytes     = 256
	maxExtraBodyBytes    = 1 << 20
)

// 这些字段由 sn-code 根据消息、工具和显式选项生成，extra body 不能借道覆盖。
var reservedExtraKeys = map[string]bool{
	"model": true, "messages": true, "input": true, "system": true, "instructions": true, "tools": true,
	"stream": true, "max_tokens": true, "max_completion_tokens": true, "max_output_tokens": true,
	"temperature": true, "top_p": true, "stop": true, "stop_sequences": true,
}

// 这些字段会引入服务端会话、后台任务或多候选输出，单次调用的结果语义无法承接。
var unsupportedExtraKeys = map[string]bool{
	"background": true, "conversation": true, "previous_response_id": true, "context_management": true,
	"container": true, "mcp_servers": true, "modalities": true, "audio": true, "n": true,
	"functions": true, "function_call": true,
}

// Streaming 报告模型默认是否请求 SSE；compat.supportsStreaming=false 用于只支持整包响应的网关。
func (m Model) Streaming() bool {
	v, ok := m.Compat["supportsStreaming"].(bool)
	return !ok || v
}

// SupportsMaxTokens 表示模型协议能否在请求中指定输出上限。
func (m Model) SupportsMaxTokens() bool {
	return m.API != "openai-codex-responses"
}

// CheckExtraKey 校验单个 extra body 字段名，供入口在解析参数时尽早报错。
func CheckExtraKey(name string) error {
	if name == "" || len(name) > maxExtraKeyBytes || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("extra body key must be non-empty UTF-8 up to %d bytes without NUL", maxExtraKeyBytes)
	}
	if reservedExtraKeys[name] {
		return fmt.Errorf("extra body key %q is managed by sn-code; use the matching option", name)
	}
	if unsupportedExtraKeys[name] {
		return fmt.Errorf("extra body key %q is not supported for single calls", name)
	}
	return nil
}

func validateOptions(in Request) error {
	if in.MaxTokens != 0 && !in.Model.SupportsMaxTokens() {
		return fmt.Errorf("maxTokens is not supported by %s", in.Model.API)
	}
	if in.Temperature != nil {
		if v := *in.Temperature; math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 2 {
			return fmt.Errorf("temperature must be a finite number between 0 and 2")
		}
	}
	if in.TopP != nil {
		if v := *in.TopP; math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			return fmt.Errorf("top_p must be a finite number between 0 and 1")
		}
	}
	if len(in.Stop) > maxStopSequences {
		return fmt.Errorf("stop sequences must not exceed %d items", maxStopSequences)
	}
	for i, s := range in.Stop {
		if s == "" || len(s) > maxStopSequenceBytes || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return fmt.Errorf("stop sequence %d must be non-empty UTF-8 up to %d bytes without NUL", i+1, maxStopSequenceBytes)
		}
	}
	if len(in.Stop) > 0 && (in.Model.API == "openai-responses" || in.Model.API == "openai-codex-responses") {
		return fmt.Errorf("stop sequences are not supported by %s", in.Model.API)
	}
	size := 0
	for name, value := range in.ExtraBody {
		if err := CheckExtraKey(name); err != nil {
			return err
		}
		if !json.Valid(value) {
			return fmt.Errorf("extra body key %q must hold valid JSON", name)
		}
		size += len(name) + len(value)
	}
	if size > maxExtraBodyBytes {
		return fmt.Errorf("extra body exceeds %d bytes", maxExtraBodyBytes)
	}
	return nil
}

// applyOptions 在协议请求体上叠加生成参数；extra body 只能新增字段，不能改写已生成的字段。
func applyOptions(body map[string]any, in Request, stream bool) error {
	if !stream {
		body["stream"] = false
		delete(body, "stream_options")
	}
	if in.Temperature != nil {
		body["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		body["top_p"] = *in.TopP
	}
	if len(in.Stop) > 0 {
		if in.Model.API == "anthropic-messages" {
			body["stop_sequences"] = in.Stop
		} else {
			body["stop"] = in.Stop
		}
	}
	for name, value := range in.ExtraBody {
		if _, exists := body[name]; exists {
			return fmt.Errorf("extra body key %q conflicts with a field sn-code already sets for %s", name, in.Model.API)
		}
		body[name] = value
	}
	return nil
}
