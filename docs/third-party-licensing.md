# 第三方许可

本仓库使用根目录 `LICENSE` 中的 Apache License 2.0。

根许可证中的版权和署名声明按其适用范围保留。删除废弃源码不会消除仓库历史中已经产生的许可义务。

闲鱼协议只依据授权环境中观察到的端点、参数、消息和错误行为独立实现。未经许可证确认，不复制参考项目的源码、架构或数据。

测试 Fixture 必须脱敏，不得提交真实账号、Cookie、Token 或业务记录。

RAG 运行时使用 CloudWeGo Eino OpenAI Embedding 组件，许可证为 Apache License 2.0。文档解析使用 Apache Tika 3.3.0 Full 镜像；简体中文 OCR 模型来自 `tesseract-ocr/tessdata_fast` 固定提交，许可证为 Apache License 2.0，镜像分发时必须保留其许可和署名要求。Tika Sidecar 由 `scripts/rag-eval/tika/Dockerfile` 构建并在 Compose 中启动。

异步任务使用 RabbitMQ Server 4.4.1 官方镜像和 `rabbitmq/amqp091-go` v1.15.0 客户端。RabbitMQ Server 核心采用 Mozilla Public License 2.0，Go 客户端采用 BSD 2-Clause；分发镜像或依赖时必须保留对应许可文件和声明。

运维指标端点使用 `prometheus/client_golang` v1.23.2，许可证为 Apache License 2.0。仓库中的 Grafana Dashboard 和 Prometheus 告警规则仅为配置模板，不捆绑或分发 Prometheus/Grafana Server。

外部评估数据和文档样本只通过脚本按需下载到 `.codex-work/`，不随仓库分发；使用前必须审查上游许可和隐私要求。OmniDocBench 仅限研究评估，不得进入产品运行数据或商业数据集。EcomRetrieval 数据卡未声明明确许可证，在维护者或原始权利人确认许可范围前不得用于项目评估、分发或生成对外结论。

本文件只说明工程约束，不构成法律意见。
