# RAG 部署与运维

本文记录当前 RAG 服务的部署边界和可执行运维流程。默认部署使用 PostgreSQL/pgvector；只有显式选择 Milvus 时才启动 Milvus Profile。知识元数据、权限、关键词召回和任务状态始终以 PostgreSQL 为准。

可自动化的安全审计与隔离故障演练结果见 [RAG 安全与韧性验收记录](rag-security-resilience-verification.md)。
Phase 11 的迁移、备份、部署和隔离文件检索结果见 [RAG Phase 11 验收记录](rag-phase11-verification.md)。

## 服务组成

- `server` 提供登录保护的知识库管理和检索 API，不执行文档构建。
- `worker` 执行 Outbox 投递、文档构建、客服建议生成、租约恢复及旧产物清理。客服建议仅写入待审核任务，不调用闲鱼发送接口。
- `postgres` 保存业务数据、知识元数据、任务、审计和默认向量索引。
- `rustfs` 保存上传的不可变文档版本；`tika` 解析 PDF 与 Office 文件。
- 可选 `milvus` Profile 提供 Dense VectorStore；启用前必须将 `VECTOR_STORE_PROVIDER=milvus`，并确认 PostgreSQL/RustFS 仍有独立备份。

## 启动

先在 Compose 使用的环境文件中设置生产密钥与数据库、RabbitMQ、RustFS 凭据。不要使用仓库中的本地默认密钥部署公网服务；当前服务假设部署在可信内网。

默认 pgvector：

```sh
docker compose up -d --build
docker compose ps
curl --fail http://127.0.0.1:18889/ready
curl --fail http://127.0.0.1:18888/health
```

Milvus：

```sh
VECTOR_STORE_PROVIDER=milvus docker compose --profile milvus up -d --build
docker compose --profile milvus ps
curl --fail http://127.0.0.1:18889/ready
```

空数据库由 PostgreSQL 镜像初始化脚本建立基线；服务启动时通过 Goose 执行增量迁移，客服建议任务表由 `202611300017_customer_reply_tasks.sql` 创建，Outbox Trace Context 由 `202611300018_rag_outbox_trace_context.sql` 增加，`202611300019_rag_retrieval_token_usage.sql` 为脱敏检索运行记录增加回答 Token 用量。`trace_context` 仅允许保存 W3C traceparent/tracestate 元数据。已有数据库只允许由服务执行 Goose 升级，不要重放 `init.sql`，也不要用 GORM AutoMigrate 改写运行库。

## 备份与恢复

PostgreSQL 逻辑备份示例（在宿主机执行，输出文件需存放到受控备份目录）：

```sh
docker compose exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > xianyu-rag.dump
```

恢复前先停止会写入该库的 Server 和 Worker，并恢复到空的目标数据库。恢复完成后核对 Goose 版本、业务表数量和抽样数据，再启动服务：

```sh
docker compose exec -T postgres createdb -U xianyu_bot xianyu_rag_restore
docker compose exec -T postgres pg_restore -U xianyu_bot -d xianyu_rag_restore --no-owner --no-privileges < xianyu-rag.dump
```

`pg_restore` 从宿主机标准输入读取备份内容，目标 PostgreSQL 容器必须已启动。示例使用默认用户名 `xianyu_bot`；生产环境应替换为实际数据库用户和目标库名。恢复完成后核对 Goose 版本、业务表数量和抽样数据，再启动服务。不要向非空数据库恢复，也不要把生产备份放入仓库或 `.codex-work/`。

pgvector 索引和 RustFS 对象需要一起纳入备份策略。Milvus 被选为活动 Provider 时，PostgreSQL 备份不包含 Milvus 数据；应按 Milvus 官方一致性要求备份其持久化数据卷，或在恢复后依据 PostgreSQL 文档版本和 RustFS 对象重建索引。不得直接复制运行中的 Milvus/etcd/对象存储卷作为一致性备份。

当前 Goose 迁移采用前向升级；不保证 `Down` 迁移可无损撤销已产生的数据。升级失败时停止写入并恢复升级前的 PostgreSQL 与对象/向量存储备份，不要在生产环境重放初始化 SQL。

## 指标与告警

Server 的 `/metrics` 与 Worker 健康端口的 `/metrics` 以 Prometheus 文本格式公开运维指标。两者包含 Go/process、依赖和采集状态指标；RAG 业务记录及索引指标由 Worker Collector 提供。所有指标均不包含业务正文、查询或凭据：

- `xianyu_rag_records{kind,status}`：Worker 采集的构建任务、客服建议任务、Outbox、检索运行、Agent 运行和工具调用当前记录数。
- `xianyu_rag_index_versions{provider,state}`：Worker 采集的各 VectorStore Provider 索引版本状态。
- `xianyu_rag_rabbitmq_queue_messages` 与 `xianyu_rag_rabbitmq_queue_consumers`：Worker 所见的固定 RAG 主队列、重试队列和死信队列状态。
- `xianyu_rag_dependencies_ready`：进程必要依赖整体就绪状态。
- `xianyu_rag_metrics_scrape_success{source}`：PostgreSQL 或 RabbitMQ 指标采集是否成功。

生产环境应只允许监控网络访问 `/metrics`，不要直接暴露到公网。可导入 [RAG Dashboard](../deploy/observability/rag-dashboard.json)，并加载 [RAG 告警规则](../deploy/observability/rag-alerts.yml)。当前告警只覆盖确定性故障：指标采集失败、依赖未就绪、死信存在和队列有消息但无消费者。容量、延迟和积压阈值必须由真实压测数据确定，本模板不预设 SLO。

## 健康与故障处置

- Worker `/ready` 同时检查 PostgreSQL、RabbitMQ 和活动 VectorStore；未就绪时先看对应容器健康状态和 Worker 日志。
- RabbitMQ 暂时不可用时 Outbox 事件保留待重试；不要手工删除 Outbox 或构建任务记录。最终失败任务应从知识管理 API 显式重试，确认死信消息对应任务后再按 RabbitMQ 运维流程处置。
- 客服建议任务使用独立 RabbitMQ 主队列、重试队列和死信队列；检查 `xy_customer_reply_tasks` 的稳定 `error_code` 与消息 ID 后再处置。Worker 崩溃后未过期任务由租约恢复，超过任务尝试上限的过期任务会终结为 `failed`。建议必须由人工在工作台复核和发送，不能通过重放队列消息触发自动外发。
- 构建失败不会发布 staging 索引；检查任务阶段与错误分类后重试。不要手工把索引状态改为 `published`。
- Worker 每小时扫描一次清理候选；退休索引和已软删除来源对象需超过 30 天保留期，且不能仍被已发布索引、索引快照或活动任务引用。清理失败保留元数据以便后续重试。
- VectorStore 故障时先保持 API/Worker 未就绪并恢复 Provider；不要将未验证的空索引切为活动索引。索引复制、双读及切换应通过对应迁移流程完成。
- `rag_retrieval_runs` 仅保存查询摘要哈希、范围、配置/索引快照、证据 ID、降级状态和阶段耗时，不保存查询原文、回答或文档正文。数据库备份仍属于敏感数据，按业务数据策略加密和限制访问。

## 安全边界

管理 API 需要登录并由后端校验 owner。公网部署前必须增加网关认证、TLS、限流和网络隔离；不得把 PostgreSQL、RabbitMQ、RustFS 或 Milvus 管理端口直接暴露到公网。真实闲鱼账号自动发送还需要业务授权和人工定义的发送策略，模拟测试不代表真实业务验收。
