// Package diagnostic 只记录调用元数据，不保存提示词、工具参数、HTTP 头或错误正文。
package diagnostic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

type Log struct{ file *os.File }

func Open(dir string) (*Log, error) {
	dir = filepath.Join(dir, "logs", time.Now().Format("20060102"))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, "attempts-*.jsonl")
	if err != nil {
		return nil, err
	}
	return &Log{f}, nil
}
func (l *Log) Write(o ai.Observation) error { return json.NewEncoder(l.file).Encode(o) }
func (l *Log) Close() error                 { return l.file.Close() }
