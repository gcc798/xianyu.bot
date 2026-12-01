# Go 后端架构重构计划

## 背景与目标

本次重构依照实际 Go 源码重新划分基础设施、RAG、Service、Worker、Agent 和入口职责。外部 API、数据库语义、RabbitMQ 拓扑与消息、配置、任务状态机及业务策略保持兼容。

## 当前架构

- `internal/infra` 负责 PostgreSQL、RabbitMQ 通用 AMQP、对象存储/Embedding 客户端、向量存储技术适配、迁移、健康、日志、遥测和通用指标。
- `internal/rag` 及其 `build`、`cleanup`、`evaluation`、`retrieval`、`store` 子包负责 RAG 契约、知识库与任务存储、文档构建、授权检索、评估和产物清理。
- `internal/worker` 负责 RAG MQ 拓扑、Outbox Relay、Consumer、任务协调、重试/确认、恢复调度、健康服务和 RAG 业务指标。
- `internal/service` 编排 API 与 RAG/闲鱼业务；客服回复决策位于 Service，Worker 通过注入的执行器调用。
- 四个 `cmd` 入口负责 flags、配置和基础设施初始化、依赖组装、服务调用及进程生命周期。Server 的 `SELECT 1` 仅作技术健康检查。
- 评估命令的身份/语料校验、Profile 解析、检索请求组装、结果转换和指标计算均归属 `internal/rag/evaluation`；Embedding 评估也由该包运行。
- pgvector 与 Milvus 驱动保留在 infra，作为被 rag 契约消费的技术适配，不含客服/知识库流程决策。

## 依赖关系目标

```text
cmd -> infra + rag + service + worker + agent + api
api -> service
service -> rag + model + 业务存储
worker -> rag + service 业务执行器 + infra 通用消息能力
rag -> model + 注入的技术依赖
infra -> config + 通用技术依赖
```

禁止 infra 依赖 service、agent、worker；API 不调用 infra 业务类型；业务模块通过构造函数接收外部客户端。

## 迁移映射

| 原职责 | 当前目标 | 进展 |
| --- | --- | --- |
| `infra/rag_retrieval.go` | `rag/retrieval` | 已迁移，调用方显式注入 Embedding |
| `infra/rag_pipeline.go` | `rag/build` | 已迁移，Embedding、对象存储和 Tika 地址显式注入 |
| `infra/rag_knowledge.go`、`rag_profiles.go`、`rag_tasks.go` | `rag/store` | 已迁移；集成契约测试保留在 infra 测试包 |
| 两个评估命令的评估逻辑 | `rag/evaluation` | 已迁移；命令保留参数、初始化和输出 |
| Worker 执行及重试 | `internal/worker` | 已迁移，任务决策依赖 rag/service 的结果 |
| RAG 产物清理 | `rag/cleanup` | 已迁移，Worker 仅调度且注入资源 |
| RAG MQ 拓扑 | `internal/worker`；通用 AMQP 在 infra | 已迁移，拓扑常量、TTL 和路由契约不变 |
| RAG 业务指标 | `internal/worker` Collector | 已迁移，指标名与标签不变 |
| 向量存储驱动 | 当前 infra 技术适配 | 保留；满足职责约束，无需仅为目录统一迁移 |

## 分阶段计划

| 阶段 | 范围 | 状态 |
| --- | --- | --- |
| 一：全工程审查 | 扫描 Go 包、入口、依赖方向、测试和问题清单 | 已完成 |
| 二：基础设施与契约 | 显式初始化、业务契约迁移、向量适配边界 | 已完成 |
| 三：RAG 核心 | 检索、构建、存储、Profile、清理和测试迁移 | 已完成 |
| 四：任务与 Worker | 任务存储、Outbox、消费、拓扑、恢复和清理调度 | 已完成 |
| 五：Service/Agent/API | 消除 infra 业务依赖并保留权限与行为 | 已完成 |
| 六：程序入口 | 四个 main 仅做参数、初始化、组装和生命周期 | 已完成 |
| 七：清理与验收 | 删除兼容层、架构约束、完整 Go 与容器验证 | 已完成 |

## 兼容性与风险

- 不修改 HTTP、数据库结构/语义、配置键、MQ 拓扑与消息 Schema、指标名和评估报告格式。
- Outbox 事务原子性、PostgreSQL Advisory Lock、幂等领取、任务租约/心跳、ACK/NACK、重试与死信由现有契约/集成测试覆盖。
- 未运行真实账号或生产设施验收；本地容器验证不代表生产验收。

## 最终验收

- `gofmt`：本次涉及的 Go 文件已格式化。
- `go build ./...`、`go test ./...`、`go vet ./...`、`go test -race ./...`：全部通过。
- `git diff --check`：通过。
- `docker compose build server worker` 与 `docker compose up --no-deps -d server worker`：完成；只更新受影响服务。
- Server `/health` 返回 `ok`；Worker `/ready` 返回 `ready`，Worker `/metrics` 的依赖就绪值为 `1`，并包含 RAG 业务指标。
- Server 未配置独立 `/ready` 路由；该路径返回 404 属现有接口行为，Server `/health` 正常。
- 未使用真实闲鱼账号或生产设施验收；本地容器状态不代表生产业务验收。

## 最终重构报告

### 结论

目标已达到：infra 只提供技术设施；业务数据、RAG 算法、任务执行与调度归属明确；四个入口负责组装和生命周期。未改变外部业务契约或策略。

### 目录变化

```text
internal/infra/                     internal/rag/ 与 internal/worker/
  RAG 检索、知识库、任务存储   ->    retrieval/、store/、build/、cleanup/
  RAG Worker 消费/重试         ->    worker/tasks.go
  评估命令算法/编排             ->    rag/evaluation/
  通用客户端/驱动/健康/指标     ->    infra/（保留）
```

新增 `internal/architecture` 依赖方向测试；新增 Service 客服回复策略和 Worker 的业务指标、RabbitMQ 拓扑模块。集成契约测试保留在 `infra` 测试包，生产实现不再位于该包。

### 文件迁移清单

| 原文件 | 目标文件 | 职责变化 | 行为变化与验证 |
| --- | --- | --- | --- |
| `infra/rag_retrieval.go` | `rag/retrieval/retrieval.go` | 检索授权、召回、融合、重排、证据与运行记录 | 无策略变化；检索/API 契约测试、retrieval 测试 |
| `infra/rag_pipeline.go`、`infra/rag_parser_test.go` | `rag/build/pipeline.go`、`rag/build/parser_test.go` | 文档解析、切片、Embedding、索引发布 | 无；Pipeline/Milvus 契约测试与 Parser 测试 |
| `infra/rag_knowledge.go`、`infra/rag_profiles.go`、`infra/rag_tasks.go` | `rag/store/knowledge.go`、`profiles.go`、`tasks.go` | 知识库、Profile、任务与 Outbox 持久化 | 无；Service/API、任务状态和事务集成测试 |
| `infra/rag_cleanup.go` | `rag/cleanup/cleanup.go` | 退休索引及无引用对象清理 | 保留保护条件与保留期；由既有清理实现迁移，尚无独立 cleanup 单元测试 |
| `infra/rag_worker.go`、`infra/rag_worker_test.go` | `worker/tasks.go`、`worker/tasks_test.go` | Relay、消费、租约心跳、ACK/NACK、重试和恢复 | 无；Worker 集成测试覆盖消息/任务行为 |
| `cmd/rag-eval/main.go` | `rag/evaluation/embedding.go` | Embedding 与数据集评估执行 | CLI 参数和 JSON 报告保持；评估测试 |
| `cmd/rag-retrieval-eval/main.go` 内联逻辑 | `rag/evaluation/retrieval_identity.go` | 归属校验、文档 ID 转换、Profile 装载、检索回调及结果映射 | 保留既有排序与授权；新增归属/重复 ID 测试和 CLI 包测试 |
| `infra/metrics.go` 内业务采集 | `worker/metrics.go` | RAG/Agent 业务表与索引指标采集 | 指标名/标签保持；infra/worker Collector 测试 |
| `infra/rabbitmq.go` 内 RAG 拓扑 | `worker/rabbitmq.go` | 队列、路由和重试 TTL 定义归 Worker 所有 | 队列、Exchange、routing key、TTL 与消息语义保持；RabbitMQ/Worker 测试 |
| `rag/customer_tasks.go` 中实时闲鱼状态判断 | `service/customer_reply.go` | 客服策略归 Service | 规则集合与默认参数保持；Service 与 Worker 测试 |

其余涉及依赖注入的改动更新了 Service、Agent Resource 与四个入口的构造/资源传递；未改变 API、数据结构或业务决策。

### 依赖方向

重构前，API、Service、Worker 和评估入口直接调用包含业务实现的 infra。现在为 `cmd -> infra + api + service + rag + worker + agent`、`api -> service`、`service -> rag/model`、`worker -> rag/service 执行器 + infra 通用 MQ`、`rag -> model + 注入的技术依赖`、`infra -> config/技术依赖`。架构测试禁止 infra 反向依赖业务包，并禁止 API/Service/Agent/RAG 依赖 infra。

### infra 保留文件

| 文件 | 保留原因 |
| --- | --- |
| `postgres.go` | PostgreSQL 连接池初始化、驱动级设置和 Goose Migration 执行 |
| `rabbitmq.go` | 通用连接/Channel 生命周期、拓扑执行、发布消费、队列管理和 Trace Header |
| `object_store.go`、`embedding.go` | RustFS 与 Embedding 技术客户端初始化 |
| `vector_store.go`、`pgvector.go`、`milvus.go` | Provider 选择及 pgvector/Milvus 技术适配，实现 rag.VectorStore 契约 |
| `health_server.go`、`server_run.go` | 通用 HTTP 健康/就绪及服务启动、优雅关闭 |
| `metrics.go` | Prometheus 注册、Go/process、数据库/Broker 技术状态与通用就绪指标 |
| `telemetry.go`、`zap.go` | OpenTelemetry 和 Zap 初始化、Trace Context 传递 |
| `mail/mail.go` | 通用 SMTP 发信能力 |
| `migrations/init.sql`、`migrations/goose/*.sql` | 数据库初始 Schema 和版本化结构迁移，不承载运行时业务操作 |

测试文件不计入生产职责；其中 infra 下的 RAG 文件是跨 Postgres/VectorStore/对象存储的契约集成测试和测试依赖构造器。

### 程序入口

- `cmd/server/main.go`：载入配置、初始化 JWT/日志/Telemetry/DB/迁移/VectorStore/对象存储/Embedding、装配 Service/Agent/MCP/Xianyu/API、注册 Metrics 并启动 HTTP；负责资源关闭。
- `cmd/worker/main.go`：载入配置、初始化日志/Telemetry/DB/迁移/VectorStore/RabbitMQ/Embedding/RustFS，声明 Worker 所有的 RAG 拓扑，构建 RAG Pipeline 与客服执行器并启动 Worker。
- `cmd/rag-eval/main.go`：解析评估 CLI 参数并调用 `rag/evaluation.Run`，处理进程退出码。
- `cmd/rag-retrieval-eval/main.go`：解析 CLI 参数、读取数据集、初始化 DB/VectorStore/Embedding/RAG 依赖，调用评估模块并写 JSON 报告。

### 兼容性

- PostgreSQL Schema/Migration 与事务原子性、Advisory Lock、状态机均未改变。
- HTTP API、权限范围、隔离条件和响应契约未改变。
- RabbitMQ 拓扑名称、TTL、RoutingKey、消息 Schema、Confirm、ACK/NACK、重试和死信行为未改变。
- 配置键/环境变量、Compose 服务角色和依赖未改变；RustFS/Tika/Embedding 由统一配置和显式依赖注入创建。
- Agent Tool/MCP 与 RAG 检索行为、策略参数、降级、审计语义未改变。
- pgvector/Milvus Provider 切换及索引契约保持。

### 测试与环境限制

在 `server/` 执行的 `go test ./...`、`go vet ./...`、`go build ./...`、`go test -race ./...` 全部成功；在仓库根执行 `git diff --check` 成功。相关集成测试按已有测试实现的配置门控运行，未将本地模拟或容器检查等同于真实账号交易测试。只构建并更新 Server/Worker；Server `/health` 和 Worker `/ready` 返回成功，Worker 业务指标及依赖就绪值可读。Server 没有 `/ready` 路由，探测该路径返回 404 是既有路由事实。

### 后续事项

未发现阻碍本次重构验收的架构遗留。清理候选的危险边界主要依赖 PostgreSQL 语句和行锁，建议后续在隔离 PostgreSQL 集成环境增加 `rag/cleanup` 删除保护测试；本次没有对真实账号、生产数据库或生产 MQ 执行验收。工作区保留所有既有 staged/unstaged 改动，未提交、推送或合并。

## 遗留问题

没有待迁移的 infra 业务职责或命令入口业务逻辑。建议后续为 PostgreSQL 专属的 RAG 清理保护逻辑补充隔离集成测试；生产账号/生产设施验收不属于本地重构验证范围。
