package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yy003x/sn-code/internal/application/call"
	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

// callEnv 在临时 agent 目录中配置一个指向本地服务的模型，不读取用户凭据，也不访问真实 Provider。
func callEnv(t *testing.T, reply func(body map[string]any) (string, string)) (*os.File, *[]map[string]any) {
	t.Helper()
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization header %q", r.Header.Get("Authorization"))
		}
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("request body: %v", err)
		}
		requests = append(requests, body)
		contentType, text := reply(body)
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	agentDir := filepath.Join(home, "agent")
	t.Setenv("HOME", home)
	t.Setenv("SN_CODE_AGENT_DIR", agentDir)
	t.Setenv("CALL_TEST_KEY", "test-key")
	models := `{"providers":{"local":{"api":"openai-completions","baseUrl":"` + srv.URL + `","apiKey":"CALL_TEST_KEY","models":[{"id":"chat","input":["text","image"],"maxTokens":4096}]}}}`
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close() })
	return stdin, &requests
}

func completion(content string) func(map[string]any) (string, string) {
	return func(map[string]any) (string, string) {
		return "application/json", `{"choices":[{"finish_reason":"stop","message":{"content":` + content + `}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`
	}
}

func TestCallTextAndJSONModes(t *testing.T) {
	stdin, requests := callEnv(t, completion(`"pong"`))
	var out, stderr bytes.Buffer
	args := []string{"--model", "local/chat", "--no-stream", "--system", "be brief", "--temperature", "0.3", "--stop", "END", "--param", "seed=7", "--param", `metadata={"a":1}`, "ping"}
	if err := Run(context.Background(), args, stdin, &out, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	if out.String() != "pong\n" {
		t.Fatalf("%q", out.String())
	}
	body := (*requests)[0]
	if body["temperature"] != 0.3 || body["seed"] != float64(7) || body["stream"] != false || body["metadata"] == nil {
		t.Fatalf("%v", body)
	}
	messages := body["messages"].([]any)
	if messages[0].(map[string]any)["content"] != "be brief" || len(messages) != 2 {
		t.Fatalf("%v", messages)
	}
	out.Reset()
	if err := Run(context.Background(), []string{"--model", "local/chat", "--no-stream", "--mode", "json", "ping"}, stdin, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	var result call.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.State != call.StateCompleted || result.Message.Text() != "pong" || result.Message.Usage.Output != 2 {
		t.Fatalf("%s %v", out.String(), err)
	}
}

func TestCallReturnsToolCallsWithoutExecutingThem(t *testing.T) {
	stdin, requests := callEnv(t, func(map[string]any) (string, string) {
		return "text/event-stream", "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":1}\"}}]}}]}\n\ndata: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\ndata: [DONE]\n\n"
	})
	dir := t.TempDir()
	request := `{"system":"s","messages":[{"role":"user","content":"find"}],"tools":[{"name":"lookup","description":"d","parameters":{"type":"object"}}],"options":{"maxTokens":100,"extraBody":{"user":"u1"}}}`
	path := filepath.Join(dir, "req.json")
	if err := os.WriteFile(path, []byte(request), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := Run(context.Background(), []string{"--model", "chat", "--mode", "json", "--request-file", path}, stdin, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	var result call.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.State != call.StateRequiresAction || len(result.Message.Calls()) != 1 || result.Message.Calls()[0].Name != "lookup" {
		t.Fatalf("%s %v", out.String(), err)
	}
	if body := (*requests)[0]; body["max_tokens"] != float64(100) || body["user"] != "u1" || body["tools"] == nil {
		t.Fatalf("%v", body)
	}
	// 继续一轮：带回工具结果，文本模式输出最终回答。
	out.Reset()
	next := `{"messages":[{"role":"user","content":"find"},{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"lookup","arguments":{"q":1}}]},{"role":"toolResult","toolCallId":"c1","content":"42"}],"tools":[{"name":"lookup","parameters":{"type":"object"}}]}`
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), []string{"--model", "chat", "--request-file", path}, stdin, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "lookup") {
		t.Fatalf("text mode hid the tool request: %v", err)
	}
	if last := (*requests)[1]["messages"].([]any); last[len(last)-1].(map[string]any)["role"] != "tool" {
		t.Fatalf("%v", last)
	}
}

func TestCallEventsRawAndImageInput(t *testing.T) {
	stdin, requests := callEnv(t, completion(`"seen"`))
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	image := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(image, png, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := Run(context.Background(), []string{"--model", "local/chat", "--no-stream", "--mode", "events", "--image", image, "what"}, stdin, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var final ai.Event
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &final); err != nil || final.Type != "result" || final.Result.Status != "success" || final.Message.Text() != "seen" {
		t.Fatalf("%s %v", out.String(), err)
	}
	content := (*requests)[0]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(content) != 2 || !strings.HasPrefix(content[1].(map[string]any)["image_url"].(map[string]any)["url"].(string), "data:image/png;base64,") {
		t.Fatalf("%v", content)
	}
	out.Reset()
	if err := Run(context.Background(), []string{"--model", "local/chat", "--no-stream", "--mode", "raw", "x"}, stdin, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	var wire ai.Wire
	if err := json.Unmarshal(out.Bytes(), &wire); err != nil || wire.Stream || len(wire.Response) != 1 || !strings.Contains(string(wire.Request), `"model":"chat"`) {
		t.Fatalf("%s %v", out.String(), err)
	}
}

func TestCallRejectsInvalidInputBeforeAnyRequest(t *testing.T) {
	stdin, requests := callEnv(t, completion(`"x"`))
	cases := [][]string{
		{"--model", "local/chat"},
		{"--model", "local/chat", "--request-file", "r.json", "prompt"},
		{"--model", "local/chat", "--param", "model=\"x\"", "q"},
		{"--model", "local/chat", "--param", "seed=1", "--param", "seed=2", "q"},
		{"--model", "local/chat", "--param", "seed=nope", "q"},
		{"--model", "local/chat", "--param", "seed=7]", "q"},
		{"--model", "local/chat", "--param", "seed=7}", "q"},
		{"--model", "local/chat", "--param", "seed=7 8", "q"},
		{"--model", "local/chat", "--temperature", "3", "q"},
		{"--model", "local/chat", "--mode", "stream", "q"},
	}
	for _, args := range cases {
		var out, stderr bytes.Buffer
		if err := Run(context.Background(), args, stdin, &out, &stderr); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	// 未知模型和缺少提示词都属于无效请求，结构化输出给出同一错误码。
	for _, args := range [][]string{
		{"--mode", "json", "--model", "missing/model", "q"},
		{"--mode", "json", "--model", "local/chat"},
		{"--mode", "json", "--stop", "--mode=text", "--model", "missing/abc", "q"},
		{"--attempts", "0", "--mode=json", "--system", "--mode=events"},
		{"--bad", "--mode=json", "--", "--mode=text"},
	} {
		var out, stderr bytes.Buffer
		if err := Run(context.Background(), args, stdin, &out, &stderr); err == nil {
			t.Fatalf("accepted %v", args)
		}
		var failure struct {
			State string    `json:"state"`
			Error *ai.Error `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &failure); err != nil || failure.State != "failed" || failure.Error.Code != "invalid_request" {
			t.Fatalf("%v: %s %v", args, out.String(), err)
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("invalid input reached the provider: %v", *requests)
	}
}

func TestRequestRejectsUnknownNestedFieldsAndTrailingData(t *testing.T) {
	const valid = `{"messages":[{"role":"user","content":"question"},{"role":"assistant","content":[{"type":"text","text":"answer"}]}]}`
	var in call.Input
	if err := decodeRequest([]byte(valid+" \n"), &in); err != nil || len(in.Messages) != 2 || in.Messages[0].Text() != "question" || in.Messages[1].Text() != "answer" {
		t.Fatalf("valid message forms: %+v %v", in, err)
	}
	for _, raw := range []string{
		`{"messages":[{"role":"user","content":"q","typo":true}]}`,
		`{"messages":[{"role":"user","content":[{"type":"text","txt":"hi"}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"text","text":"hi","typo":true}]}]}`,
		`{"messages":[{"role":"user","content":"q","usage":{"typo":0}}]}`,
		valid + "]", valid + "}", valid + " {}",
	} {
		if err := decodeRequest([]byte(raw), &call.Input{}); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestCallRejectsTruncatedToolResponse(t *testing.T) {
	stdin, _ := callEnv(t, func(map[string]any) (string, string) {
		return "application/json", `{"choices":[{"finish_reason":"length","message":{"tool_calls":[{"id":"c","function":{"name":"ls","arguments":"{}"}}]}}]}`
	})
	for _, mode := range []string{"text", "json", "events"} {
		var out bytes.Buffer
		err := Run(context.Background(), []string{"--model", "local/chat", "--no-stream", "--mode", mode, "q"}, stdin, &out, io.Discard)
		if e := ai.ErrorInfo(err, ""); e == nil || e.Code != "output_limit_exceeded" {
			t.Fatalf("%s: %v %s", mode, err, out.String())
		}
		if mode != "text" && (!strings.Contains(out.String(), `"failed"`) || !strings.Contains(out.String(), `"output_limit_exceeded"`)) {
			t.Fatalf("%s: %s", mode, out.String())
		}
	}
}

func TestCancelWhileReadingStdin(t *testing.T) {
	for _, path := range []string{"", "-"} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := readInput(ctx, options{requestFile: path}, "", r)
			done <- err
		}()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("requestFile=%q: %v", path, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("requestFile=%q: still reading after cancellation", path)
		}
	}
}
