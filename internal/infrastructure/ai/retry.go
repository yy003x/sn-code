package ai

import (
	"context"
	"crypto/rand"
	"io"
	randv2 "math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const defaultIdleTimeout = 90 * time.Second

var (
	streamHTTP = newHTTPClient(60 * time.Second)
	wholeHTTP  = newHTTPClient(defaultIdleTimeout)
)

func newHTTPClient(headerTimeout time.Duration) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: headerTimeout,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type Observation struct {
	RequestID  string `json:"requestId"`
	SessionID  string `json:"sessionId,omitempty"`
	StartedAt  string `json:"startedAt"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Attempt    int    `json:"attempt"`
	DurationMS int64  `json:"durationMs"`
	Code       string `json:"code,omitempty"`
	Phase      string `json:"phase,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Usage      Usage  `json:"usage"`
}

// 重试只限于尚未输出任何事件的一次模型调用，永远不重放工具。
func (c *Client) Complete(ctx context.Context, in Request, emit Emit) (Message, error) {
	limit := c.Timeout
	if limit <= 0 {
		limit = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	attempts := c.MaxAttempts
	if attempts <= 0 {
		attempts = 3
	}
	requestID := rand.Text()
	var result Message
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		delivered := false
		start := time.Now()
		result, err = c.completeAttempt(ctx, in, func(e Event) { delivered = true; emit.Send(e) })
		failure := ErrorInfo(err, "request")
		if c.Observe != nil {
			o := Observation{RequestID: requestID, SessionID: in.SessionID, StartedAt: start.UTC().Format(time.RFC3339Nano), Provider: in.Model.Provider, Model: in.Model.ID, Attempt: attempt, DurationMS: time.Since(start).Milliseconds(), Usage: result.Usage}
			if failure != nil {
				o.Code = failure.Code
				o.Phase = failure.Phase
				o.HTTPStatus = failure.HTTPStatus
			}
			c.Observe(o)
		}
		if failure == nil {
			return result, nil
		}
		delay, retry := retryDelay(failure, delivered, attempt, attempts)
		if !retry || ctx.Err() != nil {
			return result, failure
		}
		emit.Send(Event{Type: "notice", Text: "Provider temporarily unavailable; retrying before response output"})
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return result, ErrorInfo(ctx.Err(), "retry")
		}
	}
	return result, err
}

func retryDelay(failure *Error, delivered bool, attempt, attempts int) (time.Duration, bool) {
	if delivered || !failure.Retryable || attempt >= attempts || failure.RetryAfterMS > 5000 {
		return 0, false
	}
	delay := min(5*time.Second, 200*time.Millisecond*time.Duration(1<<min(attempt-1, 5)))
	delay = min(5*time.Second, delay+time.Duration(randv2.Int64N(int64(delay/5)+1)))
	return max(delay, time.Duration(failure.RetryAfterMS)*time.Millisecond), true
}

func retryAfter(value string) int64 {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32); err == nil {
		return max(0, seconds) * 1000
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at).Milliseconds())
	}
	return 0
}

type idleReader struct {
	io.ReadCloser
	timeout time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	var expired atomic.Bool
	timer := time.AfterFunc(r.timeout, func() { expired.Store(true); r.ReadCloser.Close() })
	n, err := r.ReadCloser.Read(p)
	timer.Stop()
	if expired.Load() {
		return n, &Error{Code: "timeout", Phase: "stream", Message: "provider stream exceeded the idle timeout", cause: context.DeadlineExceeded}
	}
	return n, err
}
