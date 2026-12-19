package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// GenerateCatalog 把固定 Pi 基线的模型数据转换成可嵌入的静态目录，不访问网络。
// 只保留内置 Provider 支持的 API 和对话模型，并按选择器排序，保证重复生成结果稳定。
func GenerateCatalog(source, output string) (int, error) {
	var models []map[string]any
	for _, name := range []string{"openai", "anthropic", "openai-codex"} {
		b, err := os.ReadFile(filepath.Join(source, name+".json"))
		if err != nil {
			return 0, err
		}
		var groups map[string]map[string]map[string]any
		if err = json.Unmarshal(b, &groups); err != nil {
			return 0, err
		}
		for api, group := range groups {
			if api != "openai-responses" && api != "anthropic-messages" && api != "openai-codex-responses" {
				continue
			}
			for _, model := range group {
				if t, ok := model["type"]; ok && t != "chat" {
					continue
				}
				models = append(models, model)
			}
		}
	}
	sort.Slice(models, func(i, j int) bool {
		return fmt.Sprint(models[i]["provider"], "/", models[i]["id"]) < fmt.Sprint(models[j]["provider"], "/", models[j]["id"])
	})
	b, err := json.MarshalIndent(models, "", "  ")
	if err != nil {
		return 0, err
	}
	if err = os.WriteFile(output, append(b, '\n'), 0644); err != nil {
		return 0, err
	}
	return len(models), nil
}
