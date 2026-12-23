# Go 首版功能范围

执行依据：用户确认核心使用 Go，首版保留 Skills/MCP，先覆盖当前日常能力，其余 Pi 能力逐项补齐。sn-code 与 sn-cli 保持独立仓库及独立配置。

| 能力 | 当前实现 | 后续范围 |
| --- | --- | --- |
| Agent 循环 | 一个 AgentSession，流式响应、JSON Schema 参数校验、顺序执行工具、轮次/工具预算、任务超时、取消、稳定终态结果、TUI 运行中追加输入 | 独立 follow-up 调度、并发工具调度、完整扩展 hooks |
| TUI | 多行输入/粘贴、历史、滚动、模型与会话选择、工具进度、命令、取消 | Pi 主题/快捷键配置、完整 Markdown 与 diff 渲染、扩展 UI |
| 工具 | read/write/edit/bash/grep/find/ls；图片读取；原子写入、批量精确编辑/BOM/CRLF/改动预览；Git ignore；read-only、workspace、confirm、trusted 权限模式；命令超时与进程组取消 | PowerShell、模糊 edit、非 Git 的 .ignore、更多图片处理、OS 沙箱 |
| Skills | 元数据发现、正文按需读取、显式 /skill、手动调用标记、项目指令 | 扩展动态注册和包管理集成 |
| MCP | stdio / Streamable HTTP、工具发现调用、环境引用、超时取消、项目信任开关 | OAuth、sampling/elicitation、resources/prompts UI、动态工具刷新及 exposure/auth 高级字段 |
| Provider | Anthropic Messages、OpenAI Completions/Responses、Codex Responses；SSE 与整包响应；temperature/top_p/stop 与受限 extra body；总时限、空闲流超时、输出前有限重试、错误分类/脱敏、可选元数据日志 | 其他原生协议、WebSocket transport、结构化输出等其余供应商参数 |
| 认证 | API key/env、Codex 浏览器/设备码 OAuth、刷新、隔离存储 | 其他订阅 Provider OAuth |
| 配置 | models.json 的 provider/model 核心字段与 overrides；settings 核心字段；auth.json | shell 求值、远程模型发现、Pi 全量配置字段 |
| 会话 | Pi v3 核心记录、恢复、分支、命名、持久锁、同步追加、有界分块手动/自动压缩、损坏文件隔离、带备份的显式尾部修复 | 上下文编辑、扩展消息、跨目录 resume、完整 tree/branch summary 交互 |
| 非交互 | --print、JSONL 流及版本化 result、stdin、文本 @file、离线 doctor、ACP v1 编辑器接入、sn-cli 进程启动；独立命令 `sn-llm` 单次 API 调用（请求文件、图片、工具调用以 requires_action 返回、text/json/events/raw 输出） | 完整 Pi RPC/SDK、sn-cli 深度 harness 集成 |
| 分发 | macOS/Linux arm64/amd64 独立归档、SHA-256、标签触发 draft release 工作流、本地原子安装 | Windows、self-update；远端发布须实际推送标签并验收 |
| TS 生态 | 检测配置并报错；可用 --no-extensions 显式忽略 | JS/TS 扩展与 npm 包兼容单独设计 |
| 服务端 | 本期不实现 | 等产品需求明确后再设计 |

会话兼容只覆盖此表的核心类型。遇到 custom_message、context_edit 等尚未实现语义的内容时，直接拒绝恢复，避免静默丢失上下文。模型切换记录必须带 provider 与 modelId，缺少时拒绝恢复。

压缩依据是当前工作目标、约束、已完成工作、文件变化、验证结果和下一步；保留近期完整工具轮次，历史条目不删除。本地 token 预算估计不是供应商精确 tokenizer。

验证分层：离线协议解析、真实本地工具、真实 SDK MCP、会话与安装检查不能替代真实模型验收。Codex OAuth 的浏览器授权需要用户账户参与；未完成账户登录时不能宣称 OAuth 远端端到端通过。
