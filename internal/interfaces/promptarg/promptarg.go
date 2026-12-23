// Package promptarg 解码命令行中的提示词参数，供 sn-code 与 sn-llm 两个入口共用同一套 @file 规则；
// 它不依赖任何 UI，sn-llm 引用时不会带入 TUI。
package promptarg

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

// 单个提示词文件上限；更大的内容应交给 Agent 的 read 工具按需读取。
const maxFileBytes = 2 << 20

// Text 原样返回普通文本；以 @ 开头时读取相对 cwd 的文本文件，拒绝超限或二进制内容。
func Text(value, cwd string) (string, error) {
	if !strings.HasPrefix(value, "@") {
		return value, nil
	}
	path := config.ExpandPath(strings.TrimPrefix(value, "@"))
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFileBytes {
		return "", fmt.Errorf("prompt file exceeds 2 MiB: %s", path)
	}
	if strings.ContainsRune(string(b), 0) {
		return "", fmt.Errorf("prompt attachment is binary; ask the read tool to inspect %s", path)
	}
	return string(b), nil
}
