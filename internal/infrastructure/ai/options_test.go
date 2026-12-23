package ai

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// provider 记录收到的请求体并按 reply 回应，模拟各协议的整包或 SSE 响应。
func provider(t *testing.T, contentType, reply string) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("request body: %v", err)
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func testClient(srv *httptest.Server) *Client {
	c := &Client{MaxAttempts: 1, Credentials: func(context.Context, Model) (string, string, error) { return "test-key", "", nil }}
	if srv != nil {
		c.HTTP = srv.Client()
	}
	return c
}

func TestNonStreamingResponsesForEachProtocol(t *testing.T) {
	cases := []struct {
		api, reply, text, stop string
		calls                  int
		output                 int
	}{
		{"anthropic-messages", `{"type":"message","content":[{"type":"thinking","thinking":"hm","signature":"sig"},{"type":"text","text":"hi"},{"type":"tool_use","id":"c1","name":"read","input":{"path":"a"}}],"stop_reason":"tool_use","usage":{"input_tokens":5,"output_tokens":7}}`, "hi", "toolUse", 1, 7},
		{"openai-completions", `{"choices":[{"finish_reason":"stop","message":{"content":[{"type":"text","text":"he"},{"type":"text","text":"llo"}]}}],"usage":{"prompt_tokens":9,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`, "hello", "stop", 0, 3},
		{"openai-completions", `{"choices":[{"finish_reason":"stop","message":{"content":null,"refusal":"cannot answer"}}]}`, "cannot answer", "stop", 0, 0},
		{"anthropic-messages", `{"type":"message","stop_reason":"tool_use","content":[{"type":"tool_use","id":"c1","name":"ls","input":{}}]}`, "", "toolUse", 1, 0},
		{"openai-responses", `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]},{"type":"function_call","call_id":"c2","name":"ls","arguments":"{}"}],"usage":{"input_tokens":2,"output_tokens":1}}`, "ok", "toolUse", 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.api, func(t *testing.T) {
			srv, got := provider(t, "application/json", tc.reply)
			var deltas strings.Builder
			wire := &Wire{}
			m := Model{ID: "m", Provider: "p", API: tc.api, BaseURL: srv.URL, MaxTokens: 1000}
			msg, err := testClient(srv).Complete(context.Background(), Request{Model: m, Messages: []Message{Text("user", "q")}, NoStream: true, Wire: wire}, func(e Event) {
				if e.Type == "text_delta" {
					deltas.WriteString(e.Text)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if msg.Text() != tc.text || deltas.String() != tc.text || msg.StopReason != tc.stop || len(msg.Calls()) != tc.calls || msg.Usage.Output != tc.output {
				t.Fatalf("%+v deltas=%q", msg, deltas.String())
			}
			if (*got)["stream"] != false || (*got)["stream_options"] != nil {
				t.Fatalf("stream fields: %v", *got)
			}
			if wire.Stream || len(wire.Response) != 1 || !json.Valid(wire.Request) {
				t.Fatalf("wire: %+v", wire)
			}
		})
	}
}

func TestWholeResponseRejectsIncompleteToolCalls(t *testing.T) {
	for _, tc := range []struct{ api, reply, want string }{
		{"openai-completions", `{"choices":[{"message":{"tool_calls":[{"id":"c","function":{"name":"ls","arguments":"{}"}}]}}]}`, "finish_reason"},
		{"openai-completions", `{"choices":[{"finish_reason":null,"message":{"content":"partial"}}]}`, "finish_reason"},
		{"anthropic-messages", `{"type":"message","content":[{"type":"tool_use","id":"c","name":"ls","input":{}}]}`, "stop_reason"},
		{"anthropic-messages", `{"type":"message","stop_reason":"tool_use","content":[{"type":"tool_use","id":"c","name":"ls"}]}`, "incomplete tool call"},
		{"anthropic-messages", `{"type":"message","stop_reason":"tool_use","content":[{"type":"tool_use","id":"c","name":"ls","input":null}]}`, "incomplete tool call"},
	} {
		var m Message
		d := streamDecoder{api: tc.api, message: &m}
		if err := d.complete([]byte(tc.reply)); err == nil || !strings.Contains(err.Error(), tc.want) || d.done || len(m.Calls()) != 0 {
			t.Fatalf("%s: got %+v, %v", tc.reply, m, err)
		}
	}
}

func TestModelCompatDisablesStreamingButCodexRequiresIt(t *testing.T) {
	srv, got := provider(t, "application/json", `{"choices":[{"finish_reason":"stop","message":{"content":"x"}}]}`)
	m := Model{ID: "m", Provider: "p", API: "openai-completions", BaseURL: srv.URL, MaxTokens: 1000, Compat: map[string]any{"supportsStreaming": false}}
	if _, err := testClient(srv).Complete(context.Background(), Request{Model: m, Messages: []Message{Text("user", "q")}}, nil); err != nil || (*got)["stream"] != false {
		t.Fatalf("%v %v", err, *got)
	}
	codex := Model{ID: "m", Provider: "openai-codex", API: "openai-codex-responses", BaseURL: srv.URL, MaxTokens: 1000}
	_, err := testClient(srv).Complete(context.Background(), Request{Model: codex, Messages: []Message{Text("user", "q")}, NoStream: true}, nil)
	if e := ErrorInfo(err, ""); e == nil || e.Code != "invalid_request" || !strings.Contains(e.Message, "streaming") {
		t.Fatalf("%+v", e)
	}
	_, err = testClient(srv).Complete(context.Background(), Request{Model: codex, MaxTokens: 100}, nil)
	if e := ErrorInfo(err, ""); e == nil || e.Code != "invalid_request" || !strings.Contains(e.Message, "maxTokens") {
		t.Fatalf("explicit Codex maxTokens: %+v", e)
	}
}

func TestWholeResponseHeaderWaitUsesIdleTimeout(t *testing.T) {
	// 只监听，不发送响应头，验证默认传输会在总时限前按空闲时限退出。
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := testClient(nil)
	c.IdleTimeout, c.Timeout = 50*time.Millisecond, 3*time.Second
	model := Model{API: "openai-completions", BaseURL: "http://" + listener.Addr().String()}
	_, err = c.Complete(context.Background(), Request{Model: model, NoStream: true}, nil)
	if e := ErrorInfo(err, ""); e == nil || e.Code != "timeout" || !strings.Contains(e.Message, "awaiting response headers") {
		t.Fatalf("header timeout: %+v", e)
	}
}

func TestGenerationOptionsMapToEachProtocol(t *testing.T) {
	temp, topP := 0.2, 0.9
	stop := []string{"END"}
	extra := map[string]json.RawMessage{"seed": json.RawMessage(`7`)}
	anthropic := Request{Model: Model{API: "anthropic-messages"}, Temperature: &temp, TopP: &topP, Stop: stop, ExtraBody: extra}
	body := anthropicRequest(anthropic)
	if err := applyOptions(body, anthropic, true); err != nil || body["temperature"] != 0.2 || body["top_p"] != 0.9 || body["stop_sequences"] == nil || body["stop"] != nil || string(body["seed"].(json.RawMessage)) != "7" {
		t.Fatalf("%v %v", err, body)
	}
	completion := Request{Model: Model{API: "openai-completions"}, Stop: stop}
	body = completionRequest(completion)
	if err := applyOptions(body, completion, true); err != nil || body["stop"] == nil || body["stream"] != true {
		t.Fatalf("%v %v", err, body)
	}
	responses := Request{Model: Model{API: "openai-responses"}, Stop: stop}
	if err := validateOptions(responses); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("stop accepted for Responses: %v", err)
	}
}

func TestExtraBodyCannotOverrideManagedFields(t *testing.T) {
	for _, key := range []string{"model", "stream", "max_tokens", "temperature", "previous_response_id", "n", ""} {
		if CheckExtraKey(key) == nil {
			t.Fatalf("%q accepted", key)
		}
	}
	// store 由 sn-code 为 Responses 固定生成；extra body 只能新增字段。
	r := Request{Model: Model{API: "openai-responses"}, ExtraBody: map[string]json.RawMessage{"store": json.RawMessage(`true`)}}
	if err := applyOptions(responsesRequest(r), r, true); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("override accepted: %v", err)
	}
	for _, bad := range []Request{
		{Temperature: ptr(2.5)},
		{TopP: ptr(-0.1)},
		{Stop: []string{"a", "b", "c", "d", "e"}},
		{Stop: []string{""}},
		{ExtraBody: map[string]json.RawMessage{"x": json.RawMessage(`{`)}},
		{ExtraBody: map[string]json.RawMessage{"x": json.RawMessage(`"` + strings.Repeat("a", maxExtraBodyBytes) + `"`)}},
	} {
		if validateOptions(bad) == nil {
			t.Fatalf("accepted %+v", bad.Stop)
		}
	}
}

func TestWireCapturesStreamEventsAndErrorBodies(t *testing.T) {
	srv, _ := provider(t, "text/event-stream", "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\ndata: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\ndata: [DONE]\n\n")
	wire := &Wire{}
	m := Model{ID: "m", Provider: "p", API: "openai-completions", BaseURL: srv.URL, MaxTokens: 1000}
	if _, err := testClient(srv).Complete(context.Background(), Request{Model: m, Messages: []Message{Text("user", "q")}, Wire: wire}, nil); err != nil {
		t.Fatal(err)
	}
	if !wire.Stream || len(wire.Response) != 2 {
		t.Fatalf("%+v", wire)
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key test\u002dkey","headers":["Bearer test-key","Basic custom-secret","custom-secret"],"id":9007199254740993}}`)
	}))
	defer failing.Close()
	m.BaseURL = failing.URL
	m.Headers = map[string]string{"X-Auth": "Basic custom-secret"}
	_, err := testClient(failing).Complete(context.Background(), Request{Model: m, Messages: []Message{Text("user", "q")}, Wire: wire}, nil)
	if err == nil || len(wire.Response) != 1 || !json.Valid(wire.Response[0]) {
		t.Fatalf("%v %+v", err, wire)
	}
	for _, detail := range []string{err.Error(), string(wire.Response[0])} {
		if strings.Contains(detail, "test-key") || strings.Contains(detail, "custom-secret") || !strings.Contains(detail, "bad key [redacted]") || !strings.Contains(detail, "9007199254740993") {
			t.Fatalf("unexpected error detail: %s", detail)
		}
	}
}

func ptr(v float64) *float64 { return &v }
