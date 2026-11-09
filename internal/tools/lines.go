package tools

import (
	"bufio"
	"fmt"
	"io"
)

// 单行设上限，避免读取二进制或超长生成文件时耗尽内存。
func newLineReader(r io.Reader) func() (string, error) {
	reader := bufio.NewReader(r)
	return func() (string, error) {
		var line []byte
		for {
			part, err := reader.ReadSlice('\n')
			line = append(line, part...)
			if len(line) > 16<<20 {
				return "", fmt.Errorf("line exceeds 16 MiB; inspect a byte range using bash")
			}
			if err != bufio.ErrBufferFull {
				return string(line), err
			}
		}
	}
}
