// Package buildinfo 保存构建期注入的版本号；MCP 客户端等低层包不能依赖 CLI 包，统一从这里读取。
package buildinfo

var Version = "0.2.0-dev"
