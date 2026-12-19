// catalog 将固定 Pi 基线的模型数据转换成 Go 可嵌入的静态目录，不访问网络。
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/yy003x/sn-code/internal/infrastructure/config"
)

func main() {
	source := flag.String("source", "", "Pi providers/data directory")
	output := flag.String("output", "internal/infrastructure/config/catalog.json", "output file")
	flag.Parse()
	if *source == "" {
		fail(fmt.Errorf("--source is required"))
	}
	count, err := config.GenerateCatalog(*source, *output)
	if err != nil {
		fail(err)
	}
	fmt.Printf("generated %d models\n", count)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
