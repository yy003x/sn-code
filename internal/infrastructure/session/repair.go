package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

type RepairResult struct {
	Path         string `json:"path"`
	Action       string `json:"action"`
	DroppedBytes int    `json:"droppedBytes"`
	Applied      bool   `json:"applied"`
	Backup       string `json:"backup,omitempty"`
}

// 仅修复缺少换行的最后一条记录。中间损坏或不支持的语义必须人工处理。
func Repair(path string, apply bool) (RepairResult, error) {
	path, err := filepath.Abs(path)
	r := RepairResult{Path: path}
	if err != nil {
		return r, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() {
		return r, fmt.Errorf("repair requires a regular session file")
	}
	if apply {
		lock := flock.New(path + ".lock")
		ok, err := lock.TryLock()
		if err != nil {
			return r, err
		}
		if !ok {
			return r, fmt.Errorf("session is already open: %s", path)
		}
		defer lock.Unlock()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if _, err = readFrom(bytes.NewReader(b), path); err == nil {
		r.Action = "none"
		return r, nil
	}
	if len(b) == 0 || b[len(b)-1] == '\n' {
		return r, fmt.Errorf("repair only handles an unterminated final record: %w", err)
	}
	next := append(bytes.Clone(b), '\n')
	if _, err = readFrom(bytes.NewReader(next), path); err == nil {
		r.Action = "append_newline"
	} else {
		cut := bytes.LastIndexByte(b, '\n') + 1
		next = b[:cut]
		if _, err = readFrom(bytes.NewReader(next), path); err != nil {
			return r, fmt.Errorf("cannot repair: prefix is invalid: %w", err)
		}
		// 完整 JSON 但语义不支持的末条不能作为半条记录丢掉。
		if json.Valid(b[cut:]) {
			return r, fmt.Errorf("final record is valid JSON with unsupported semantics; refusing to discard it")
		}
		r.Action = "remove_incomplete_tail"
		r.DroppedBytes = len(b) - cut
	}
	if !apply {
		return r, nil
	}
	r.Backup = path + ".backup-" + time.Now().UTC().Format("20060102T150405.000000000")
	f, err := os.OpenFile(r.Backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return r, err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return r, err
	}
	if closeErr != nil {
		return r, closeErr
	}
	stage, err := os.CreateTemp(filepath.Dir(path), ".sn-code-repair-*")
	if err != nil {
		return r, err
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	if _, err = stage.Write(next); err != nil {
		return r, err
	}
	if err = stage.Sync(); err != nil {
		return r, err
	}
	if err = stage.Close(); err != nil {
		return r, err
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if !bytes.Equal(actual, b) {
		return r, fmt.Errorf("session changed during repair; original preserved")
	}
	if err = os.Rename(stage.Name(), path); err != nil {
		return r, err
	}
	r.Applied = true
	return r, nil
}
