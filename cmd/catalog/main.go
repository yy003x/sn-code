// catalog 将固定 Pi 基线的模型数据转换成 Go 可嵌入的静态目录，不访问网络。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	source := flag.String("source", "", "Pi providers/data directory")
	output := flag.String("output", "internal/config/catalog.json", "output file")
	flag.Parse()
	if *source == "" {
		fail(fmt.Errorf("--source is required"))
	}
	var models []map[string]any
	for _, name := range []string{"openai", "anthropic", "openai-codex"} {
		b, err := os.ReadFile(filepath.Join(*source, name+".json"))
		if err != nil {
			fail(err)
		}
		var groups map[string]map[string]map[string]any
		if err = json.Unmarshal(b, &groups); err != nil {
			fail(err)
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
		fail(err)
	}
	if err = os.WriteFile(*output, append(b, '\n'), 0644); err != nil {
		fail(err)
	}
	fmt.Printf("generated %d models\n", len(models))
}
func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
