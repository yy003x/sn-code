package ai

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestIdleStreamTimeoutClosesBlockedReader(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	r := idleReader{reader, 20 * time.Millisecond}
	_, err := r.Read(make([]byte, 1))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if e := ErrorInfo(err, "request"); e.Code != "timeout" || e.Phase != "stream" || e.Retryable {
		t.Fatalf("%+v", e)
	}
}

func TestRetriesStopAtOutputBudgetAndLongProviderDelay(t *testing.T) {
	failure := httpError("p", 429, "limited", 2000)
	if delay, ok := retryDelay(failure, false, 1, 3); !ok || delay < 2*time.Second {
		t.Fatal("Retry-After ignored")
	}
	if _, ok := retryDelay(failure, true, 1, 3); ok {
		t.Fatal("would replay output")
	}
	if _, ok := retryDelay(failure, false, 3, 3); ok {
		t.Fatal("attempt budget exceeded")
	}
	failure.RetryAfterMS = 60000
	if _, ok := retryDelay(failure, false, 1, 3); ok {
		t.Fatal("would retry before provider's long Retry-After")
	}
	if _, ok := retryDelay(httpError("p", 401, "auth", 0), false, 1, 3); ok {
		t.Fatal("authentication failure retried")
	}
}

func TestErrorClassificationAndCredentialRedaction(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 502, 503, 504, 400} {
		e := httpError("p", status, "detail", 1200)
		want := status == 429 || status >= 500
		if e.Retryable != want || e.RetryAfterMS != 1200 {
			t.Fatalf("%+v", e)
		}
	}
	s := SafeText("request https://alice:pass@example.test/v1?token=private&model=x: header-secret api-secret", "header-secret", "api-secret")
	for _, secret := range []string{"alice", "pass", "private", "header-secret", "api-secret"} {
		if strings.Contains(s, secret) {
			t.Fatal(s)
		}
	}
	if retryAfter("2") != 2000 || retryAfter("-1") != 0 || retryAfter("bad") != 0 {
		t.Fatal("Retry-After parsing")
	}
	e := Terminal("s", "", Usage{}, context.Canceled)
	if e.Result.Status != "cancelled" || e.SchemaVersion != 1 {
		t.Fatalf("%+v", e)
	}
}
