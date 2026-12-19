package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yy003x/sn-code/internal/infrastructure/ai"
	"github.com/yy003x/sn-code/internal/infrastructure/config"
	"github.com/yy003x/sn-code/internal/infrastructure/tools"
)

// 使用真实 SDK 服务端和真实文件系统验证互操作，不替换 Provider 或产品工具实现。
func filesystemServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "filesystem-integration", Version: "1.0.0"}, nil)
	type args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "write_file", Description: "Write a real file"}, func(ctx context.Context, req *mcp.CallToolRequest, in args) (*mcp.CallToolResult, any, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(in.Path, []byte(in.Content), 0600); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}, nil, nil
	})
	return s
}

func TestMCPFileServer(t *testing.T) {
	if os.Getenv("SN_CODE_MCP_INTEGRATION_CHILD") != "1" {
		return
	}
	if err := filesystemServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestStdioAndStreamableHTTPExecuteRealTool(t *testing.T) {
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return filesystemServer() }, &mcp.StreamableHTTPOptions{Stateless: true}))
	defer server.Close()
	for _, transport := range []string{"stdio", "http"} {
		t.Run(transport, func(t *testing.T) {
			dir := t.TempDir()
			c := &config.Config{Dir: filepath.Join(dir, "agent"), CWD: dir}
			r, err := tools.New(dir, filepath.Join(dir, "output"))
			if err != nil {
				t.Fatal(err)
			}
			var conf map[string]any
			if transport == "stdio" {
				conf = map[string]any{"command": os.Args[0], "args": []string{"-test.run=^TestMCPFileServer$"}, "env": map[string]string{"SN_CODE_MCP_INTEGRATION_CHILD": "1"}}
			} else {
				conf = map[string]any{"url": server.URL}
			}
			if err = config.WriteJSON(filepath.Join(c.Dir, "mcp.json"), map[string]any{"mcpServers": map[string]any{"files": conf}}); err != nil {
				t.Fatal(err)
			}
			manager, err := Connect(context.Background(), c, r, false)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			path := filepath.Join(dir, "result.txt")
			args, _ := json.Marshal(map[string]string{"path": path, "content": "真实 MCP 工具结果"})
			denied := r.Run(context.Background(), ai.Block{ID: "denied", Name: "mcp__files__write_file", Arguments: args})
			if !denied.IsError {
				t.Fatal("MCP call executed without permission")
			}
			r.Mode = "trusted"
			m := r.Run(context.Background(), ai.Block{ID: "1", Name: "mcp__files__write_file", Arguments: args})
			if m.IsError {
				t.Fatal(m.Text())
			}
			b, err := os.ReadFile(path)
			if err != nil || string(b) != "真实 MCP 工具结果" {
				t.Fatalf("tool result: %q %v", b, err)
			}
		})
	}
}

func TestProjectMCPRequiresTrust(t *testing.T) {
	dir := t.TempDir()
	c := &config.Config{Dir: filepath.Join(dir, "agent"), CWD: dir}
	if err := config.WriteJSON(filepath.Join(dir, ".sn", "agents", "mcp.json"), map[string]any{"mcpServers": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	r, err := tools.New(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := Connect(context.Background(), c, r, false); err == nil {
		m.Close()
		t.Fatal("project configuration loaded without trust")
	}
}
