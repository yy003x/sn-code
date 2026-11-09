# Hycode

独立的 Go 编程 AI 工具，以固定 Pi 源码基线为行为参考，见 UPSTREAM.md。
遇到具体 Go 移植问题可参考 mozi-code，不整体搬入它的其他产品和服务层。
不导入 hycli 或 sn-runtime，不读取它们的配置、认证、数据库或会话。
TUI、print 和 JSON 复用 internal/agent 的同一个 AgentSession，不建立第二套循环。
核心运行不依赖 Node；TS 扩展兼容、完整 Pi RPC/SDK、server 本期不实现。
用户目录为 ~/.hycode/agent，可由 HYCODE_CODING_AGENT_DIR 覆盖。
项目 MCP 必须显式信任；凭据只归本产品所有，不进入源码、日志或发布包。

源码修改使用文件编辑工具；不要修改其他仓库，不提交或推送，除非用户要求。
构建 make build；相关测试 go test ./internal/<owner>；跨层变更 make check。
格式化 make fmt。安装变更运行 make build 和 sh scripts/check-install.sh。
测试使用临时 HOME 和 agent 目录，不读取用户凭据，不请求真实模型，除非已获明确授权。
没有真实模型/账号验证的能力须如实标明，不用假 Provider 代替端到端验收。
行为范围和暂缓能力维护在 docs/compatibility.md，不在多处建立重复设计清单。
