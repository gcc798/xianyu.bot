# 架构

## 组成

| 模块 | 职责 |
| --- | --- |
| `server/cmd/server` | 进程入口和依赖组装 |
| `server/cmd/worker` | RAG 异步任务进程入口、依赖就绪探针和后台任务装配 |
| `server/internal/api` | HTTP Handler 与 Router |
| `server/internal/service` | 基础能力和闲鱼业务 |
| `server/internal/model` | 持久化模型与 API 契约 |
| `server/internal/agent` | Agent、MCP、Tool、统一资源目录和轨迹 |
| `server/internal/rag` | 与闲鱼业务解耦的知识、检索算法、Profile、评估契约及其业务持久化实现 |
| `server/internal/xianyu` | 闲鱼协议、连接和 Tool 适配 |
| `server/internal/infra` | PostgreSQL、RabbitMQ、日志、邮件和 HTTP 运行设施；RAG 数据访问实现位于 `rag/store` |
| `server/internal/worker` | Worker 后台循环、健康服务与进程内任务协调 |
| `agent-web` | 唯一维护的 Web 前端 |
| `telegram.bot` | Telegram 连接、来源检索和文件下载执行器 |

## 依赖方向

```text
Router -> API -> Service -> Model
                 -> Xianyu
                 -> RAG Task Store

API -> Agent -> Tool
             -> MCP
             -> Model

Xianyu Tool -> Service

Worker -> RAG Task Store -> PostgreSQL
       -> Outbox Relay -> RabbitMQ
       -> RAG Build Pipeline -> Embedding / Tika / VectorStore
```

- `cmd/server` 负责组装，不承载业务。
- Service 不依赖 Gin，也不持有 Agent。
- Agent 通过 Tool 使用闲鱼业务；进程内调用不走 MCP。
- 闲鱼本地 Tool 通过 Service 提供商品、订单、消息、自动化规则、发货库存与任务、续售任务和业务事件能力；账号配置、扫码登录及 Cookie/Token 等凭据不开放给 Agent。
- 闲鱼写 Tool 先持久化为待审批调用，只有用户批准后才以当前 run 的 owner 执行；用户可拒绝，拒绝会记录轨迹且不调用业务 Service。续售仅允许重试明确失败的任务。
- 卡密值不进入 Agent Tool 参数或轨迹；导入由发货规则页面直接提交给受 owner 校验和加密保护的 Service。
- 外部资源能力通过 MCP 接入。MCP 控制面把服务配置、健康探测和 Tool 目录刷新相互分离：健康探测使用独立短连接且不刷新目录，目录快照持久化后原子发布到内存，服务暂时离线时仍保留最近一次成功目录。
- Agent 路由先在权限、启停和 allow/deny 过滤后选择 MCP，再选择 Tool；默认只向模型提供小型工作集，低置信度或复杂任务扩大候选，运行中的受控 Tool Search 可加载同一已选 MCP 的其他获准工具。路由 Card 和轨迹不包含凭据、完整外部指令或未压缩 Schema。
- MCP 执行面按配置使用共享连接或 Owner 隔离连接，首次建连合并、调用并发执行，可选服务级并发槽；空闲连接按 TTL 回收，不设置全局活跃连接数量上限。健康检查和目录刷新不进入执行连接缓存。
- MCP 写 Tool 提议保存当时的目录和策略摘要，用户批准前重新校验；定义、启停或 allow/deny 已变化时旧审批失效，不能以新能力执行旧参数。
- Telegram 批量采集任务、来源目录、选源策略和任务 worker 由 Go 管理；Go 通过 Telegram MCP 搜索消息，并使用短期对象上传地址调用 Python 下载文件，随后按用户归属登记到 `resources` 和 `resource_sources`。
- Python 仍管理 Telegram Session，并暂时保留会话扫描/退群、成人模式设置和历史文件运维所需的数据库访问；这些业务数据尚未全部迁移到 Go。Python 的旧批量采集 worker 已停止启动，避免与 Go 同时消费 `tg_resource_tasks`。
- Telegram API 应用凭据和 FloodWait 截止时间由 Go 管理，Hash 使用现有凭据加密；Telegram Python 服务按配置模式通过 Compose 自动生成、随专用卷持久保存的服务令牌从 Go 内部接口取得最高且未限流的 API ID，任务遇到 FloodWait 后切换配置并继续，连续 5 个不同 API ID 限流时失败。
- Agent 从配置快照读取按优先级排序的模型，使用 Eino 模型 Failover 在同次运行内降级；轨迹只记录模型名称和失败摘要，不记录凭据。
- PostgreSQL 由依赖注入传递，不使用包级数据库。
- RAG 复用 Eino Embedding 与文档接口，以独立 `VectorStore` 统一 pgvector 与 Milvus；默认 pgvector，Milvus 由 Compose Profile 按需启用。知识库、不可变文档/索引版本、商品绑定和 Chunk 元数据由 PostgreSQL 管理。Worker 从 RustFS 读取原文件，Office/PDF 交给 Tika Sidecar，完成清理、切片、Embedding、向量/关键词写入和 staging 完整性校验后再事务发布索引指针。
- 检索由 Service 根据 owner、账号和商品归属解析已发布索引，执行 Dense/关键词召回、RRF、可选 Query Rewrite、Parent-Child 扩展及可选 Reranker，再按 Token 预算构造引用证据。只读 RAG Tool 复用同一授权检索服务；每次检索写入只含查询摘要哈希、授权范围、索引/Profile/模型快照、证据 ID、降级及阶段耗时的脱敏 Retrieval Run 审计。
- API 与 Worker 使用同一镜像的不同入口。Worker 独立连接 PostgreSQL 和 RabbitMQ，暴露 `/health` 与 `/ready`；RabbitMQ 使用持久 Topic Exchange、构建与客服建议独立主队列、TTL 重试队列和死信队列，发布必须取得 Publisher Confirm，消费使用独立连接和手动 Ack。连接中断时客户端自动恢复连接与拓扑，恢复期间 `/ready` 返回未就绪；重试耗尽后 Worker 退出并交由进程管理器重启，避免永久处于失效状态。
- 构建任务与 Outbox 在同一数据库事务内创建。Outbox Relay 使用 `FOR UPDATE SKIP LOCKED` 竞争领取，Confirm 后才标记已发布；发布结果不确定时由过期租约触发重复投递。Consumer 以任务终态和租约幂等处理重复消息，运行期间续租，崩溃后由扫描器重新排队；可重试错误进入分级 TTL 队列，不可重试或超限任务同时写入 PostgreSQL 失败终态并进入死信队列。
- `rag_outbox.trace_context` 只持久化 W3C `traceparent`/`tracestate`；Relay 基于原始上下文创建 Producer Span，RabbitMQ Header 将上下文传给 Worker Consumer。客服建议 Worker 当前只写入待人工审核结果，不调用闲鱼发送接口；消息、任务与检索/生成 Span 可关联，完整 Agent/Event/审批/最终发送 Trace 尚未实现。
- 单个 Worker 通过配置限制并行构建数，Embedding、Reranker 等外部 Provider 使用相互独立的命名并发配额。任务查询、取消和显式重试经鉴权 API 进入 Service，并始终以 `owner_id` 过滤；显式重试保留原终态任务，创建带来源链路的新任务与 Outbox，不直接操作 Broker 队列。
- Worker 注册知识构建 Pipeline 和客服建议 Consumer；客服任务在消息入库事务中创建 Outbox，任务租约、重试、取消和恢复由 PostgreSQL 状态驱动。建议经 owner 隔离 API 提供给工作台轮询并预填人工草稿；真实账号授权及业务策略未确认前不会自动发送 RAG 建议。

## Web 前端

`agent-web` 使用 React 19、TypeScript、Vite、React Router 和 Ant Design。应用入口负责全局主题与鉴权上下文，Router 负责页面懒加载和权限守卫，Layout 提供唯一的控制台导航；资源库、采集任务和文件运维归于资源中心，Telegram 菜单只保留连接、会话和设置。

前端只实现当前 Go API 合同，不保留废弃路由、字段或响应结构的运行时兼容逻辑。

系统设置的 MCP 页面分别呈现服务健康和缓存目录状态。管理员可并发检查全部服务健康，也可单独刷新某个服务目录；健康不可用但仍有缓存目录是有效且可辨识的状态。

## 运行

Docker Compose 启动 Web、Server、Worker、pgvector PostgreSQL、RabbitMQ、RustFS、Tika Sidecar 和 Telegram。Milvus Standalone 属可选 `milvus` Profile。服务只面向可信内网，日志写入标准输出。RabbitMQ 管理端口只用于本地运维，生产部署应在基础设施层限制访问并覆盖默认凭据。

发货在发送买家消息后记录发送时间，再确认平台发货。重试已记录发送时间的任务只执行确认。单实例重启时，发送结果无法确定的任务进入待核对状态。
