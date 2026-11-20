# 源码与行为基线

主要参考：https://github.com/earendil-works/pi

固定提交：`085c84e98e7f4c950f2be606466fff4f75d8fe7c`，Pi 1.5.0。
本地参考来自用户指定的 `/Users/yang/mycode/pi-`。

本仓只保留 Go 产品源码；原 TS 实现、依赖和迁移归档已清理。
原始 Pi 仓库仍作为独立的只读行为参考，不参与本产品构建或运行。

Go 核心由本仓独立实现，主要对照：

- `packages/agent`：模型响应、工具执行和继续推理的循环。
- `packages/ai/src/api`：Anthropic Messages、OpenAI Completions/Responses、Codex Responses 的协议转换与流式事件。
- `packages/ai/src/auth/oauth/openai-codex.ts`：PKCE、设备码、刷新和账户标识。
- `packages/coding-agent/src/core`：模型配置、Skills、项目指令、Pi v3 核心会话记录与压缩语义。
- `packages/mcp`：mcpServers 配置与工具交互；Go 实现使用官方 MCP Go SDK。

终端组件使用 Bubble Tea / Bubbles / Lip Gloss。依赖版本固定在 go.mod/go.sum。
mozi-code 是具体移植问题的第二参考，不是运行依赖，也没有整体导入它的源码。
sn-runtime 保持原样，不作为 Go sn-code 的依赖。

`internal/config/catalog.json` 由本仓 `cmd/catalog` 从上述 Pi 基线的模型数据生成，包含首版已支持协议的 Anthropic/OpenAI/Codex 模型。普通构建不联网刷新目录。更新目录使用：

```sh
make catalog PI_MODEL_DATA=/path/to/pi/packages/ai/src/providers/data
```

原始 Pi MIT 许可保留于 LICENSE。功能范围及明确暂缓项见 docs/compatibility.md；不能因名称或会话 version 相同宣称完整 Pi 兼容。
