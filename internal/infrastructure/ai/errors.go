package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

type Error struct {
	Code         string `json:"code"`
	Phase        string `json:"phase"`
	Message      string `json:"message"`
	Retryable    bool   `json:"retryable"`
	HTTPStatus   int    `json:"httpStatus,omitempty"`
	RetryAfterMS int64  `json:"retryAfterMs,omitempty"`
	cause        error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.cause }

func ErrorInfo(err error, phase string) *Error {
	if err == nil {
		return nil
	}
	var known *Error
	if errors.As(err, &known) {
		copy := *known
		return &copy
	}
	e := &Error{Code: "execution_failed", Phase: phase, Message: err.Error(), cause: err}
	switch phase {
	case "stream", "response":
		e.Code = "protocol_error"
	case "authentication":
		e.Code = "authentication_failed"
	case "validation":
		e.Code = "invalid_request"
	}
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		e.Code = "timeout"
	case errors.Is(err, context.Canceled):
		e.Code = "cancelled"
	case errors.As(err, &network):
		e.Code = "network_error"
		e.Retryable = true
		if network.Timeout() {
			e.Code = "timeout"
		}
	}
	return e
}

var httpURL = regexp.MustCompile(`https?://[^\s<>"']+`)

// 诊断和错误输出不保留 URL 凭据或查询值；正文事件仍由调用者正常消费。
func SafeText(s string, secrets ...string) string {
	s = httpURL.ReplaceAllStringFunc(s, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return "[redacted URL]"
		}
		u.User = nil
		u.Fragment = ""
		q := u.Query()
		for k := range q {
			q.Set(k, "[redacted]")
		}
		u.RawQuery = q.Encode()
		return u.String()
	})
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

// 先解码再脱敏，避免 JSON 转义隐藏凭据，也避免直接替换原始字节破坏 JSON。
func safeErrorBody(data []byte, secrets []string) []byte {
	if !json.Valid(data) {
		return []byte(SafeText(string(data), secrets...))
	}
	var body any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return []byte(`"[redacted]"`)
	}
	var redact func(any) any
	redact = func(v any) any {
		switch x := v.(type) {
		case string:
			return SafeText(x, secrets...)
		case []any:
			for i, item := range x {
				x[i] = redact(item)
			}
		case map[string]any:
			clean := make(map[string]any, len(x))
			for key, item := range x {
				clean[SafeText(key, secrets...)] = redact(item)
			}
			return clean
		}
		return v
	}
	b, err := json.Marshal(redact(body))
	if err != nil {
		return []byte(`"[redacted]"`)
	}
	return b
}

func httpError(provider string, status int, detail string, retryAfter int64) *Error {
	e := &Error{Code: "provider_error", Phase: "http", HTTPStatus: status, RetryAfterMS: retryAfter, Message: fmt.Sprintf("%s HTTP %d: %s", provider, status, detail)}
	switch status {
	case 401, 403:
		e.Code = "authentication_failed"
	case 429:
		e.Code = "rate_limited"
		e.Retryable = true
	case 408, 500, 502, 503, 504:
		e.Retryable = true
	}
	return e
}
