package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// RabbitMQ 持有发布专用连接和启用 Confirm 的 Channel。
// 消费者使用独立连接，避免 Broker 流控同时阻塞消息确认和消费 Ack。
type RabbitMQ struct {
	url            string           // url 仅用于创建独立消费连接，不得写入日志。
	prefetch       int              // prefetch 限制单个 Consumer 的未确认消息数。
	publishTimeout time.Duration    // publishTimeout 限制等待 Broker Confirm 的时间。
	connection     *amqp.Connection // connection 是发布专用连接。
	publisher      *amqp.Channel    // publisher 是启用 Confirm 的发布 Channel。
	publishMu      sync.Mutex       // publishMu 串行化 Channel 声明和带 Confirm 的发布。
	state          atomic.Uint32    // state 保存发布连接的最新生命周期状态，供就绪探针读取。
	fatalErrors    chan error       // fatalErrors 通知调用方自动恢复已耗尽，需要重启进程。
}

// RabbitTaskMessage 是发布到任务 Exchange 的持久消息。
type RabbitTaskMessage struct {
	ID         string // ID 是 Outbox ID 等稳定幂等标识。
	Type       string // Type 是带版本的事件类型。
	Exchange   string // Exchange 由业务模块按任务路由规则提供。
	RoutingKey string // RoutingKey 选择主队列或某档重试队列。
	Body       []byte // Body 只包含任务定位字段，不得承载凭据或完整原文。
}

// RabbitQueueStats 保存运维采集所需的非敏感队列深度和消费者数量。
type RabbitQueueStats struct {
	Name      string // Name 是队列名。
	Messages  int    // Messages 是等待或未确认的消息数。
	Consumers int    // Consumers 是当前队列消费者数。
}

// ExchangeDeclaration 描述由业务模块选择的 AMQP Exchange。
type ExchangeDeclaration struct {
	Name string
	Kind string
}

// QueueDeclaration 描述队列耐久性及死信、TTL 等 Broker 参数。
type QueueDeclaration struct {
	Name      string
	Durable   bool
	Arguments amqp.Table
}

// QueueBinding 将队列与 Exchange 上的路由键绑定。
type QueueBinding struct {
	Queue      string
	Exchange   string
	RoutingKey string
}

// Topology 包含调用模块要求声明的通用 AMQP Exchange、队列和绑定。
type Topology struct {
	Exchanges []ExchangeDeclaration
	Queues    []QueueDeclaration
	Bindings  []QueueBinding
}

// RabbitDelivery 是需要由 Worker 显式 Ack 或 Reject 的 AMQP 投递。
type RabbitDelivery = amqp.Delivery

// RabbitConsumer 是使用手动 Ack 的独立 AMQP Consumer。
type RabbitConsumer struct {
	Deliveries <-chan RabbitDelivery // Deliveries 必须持续读取；成功后 Ack，失败时 Reject 或重试发布。
	connection *amqp.Connection      // connection 与发布连接隔离。
	channel    *amqp.Channel         // channel 持有 Consumer 和未确认投递。
}

// OpenRabbitMQ 建立发布连接并启用 Publisher Confirm。
func OpenRabbitMQ(settings config.RabbitMQ) (*RabbitMQ, error) {
	if err := validateRabbitMQSettings(settings); err != nil {
		return nil, err
	}
	properties := amqp.NewConnectionProperties()
	properties.SetClientConnectionName("xianyu-rag-worker-publisher")
	connection, err := amqp.DialConfig(settings.URL, amqp.Config{
		Properties: properties,
		Recovery:   new(amqp.Recovery),
	})
	if err != nil {
		return nil, fmt.Errorf("连接 RabbitMQ: %w", err)
	}
	publisher, err := connection.Channel()
	if err != nil {
		_ = connection.Close()
		return nil, fmt.Errorf("创建 RabbitMQ 发布 Channel: %w", err)
	}
	if err := publisher.Confirm(false); err != nil {
		_ = publisher.Close()
		_ = connection.Close()
		return nil, fmt.Errorf("启用 RabbitMQ Publisher Confirm: %w", err)
	}
	broker := &RabbitMQ{
		url: settings.URL, prefetch: settings.Prefetch,
		publishTimeout: time.Duration(settings.PublishTimeoutSeconds) * time.Second,
		connection:     connection, publisher: publisher,
		fatalErrors: make(chan error, 1),
	}
	broker.trackConnectionState()
	return broker, nil
}

// DeclareTopology idempotently declares exchanges, queues, and bindings supplied by the owning module.
func (b *RabbitMQ) DeclareTopology(topology Topology) error {
	if b == nil || b.publisher == nil {
		return errors.New("RabbitMQ 发布 Channel 未初始化")
	}
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	for _, exchange := range topology.Exchanges {
		if strings.TrimSpace(exchange.Name) == "" || strings.TrimSpace(exchange.Kind) == "" {
			return errors.New("RabbitMQ Exchange 声明缺少名称或类型")
		}
		if err := b.publisher.ExchangeDeclare(exchange.Name, exchange.Kind, true, false, false, false, nil); err != nil {
			return fmt.Errorf("声明 RabbitMQ Exchange %s: %w", exchange.Name, err)
		}
	}
	for _, queue := range topology.Queues {
		if strings.TrimSpace(queue.Name) == "" {
			return errors.New("RabbitMQ 队列声明缺少名称")
		}
		if _, err := b.publisher.QueueDeclare(queue.Name, queue.Durable, false, false, false, queue.Arguments); err != nil {
			return fmt.Errorf("声明 RabbitMQ 队列 %s: %w", queue.Name, err)
		}
	}
	for _, binding := range topology.Bindings {
		if strings.TrimSpace(binding.Queue) == "" || strings.TrimSpace(binding.Exchange) == "" || strings.TrimSpace(binding.RoutingKey) == "" {
			return errors.New("RabbitMQ 队列绑定缺少队列、Exchange 或路由键")
		}
		if err := b.publisher.QueueBind(binding.Queue, binding.RoutingKey, binding.Exchange, false, nil); err != nil {
			return fmt.Errorf("绑定 RabbitMQ 队列 %s: %w", binding.Queue, err)
		}
	}
	return nil
}

// QueueStats 读取调用方指定队列的深度和消费者数。
func (b *RabbitMQ) QueueStats(queueNames []string) ([]RabbitQueueStats, error) {
	if b == nil || b.publisher == nil {
		return nil, errors.New("RabbitMQ 发布 Channel 未初始化")
	}
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	stats := make([]RabbitQueueStats, 0, len(queueNames))
	for _, name := range queueNames {
		queue, err := b.publisher.QueueInspect(name)
		if err != nil {
			return nil, fmt.Errorf("检查 RabbitMQ 队列 %s: %w", name, err)
		}
		stats = append(stats, RabbitQueueStats{Name: name, Messages: queue.Messages, Consumers: queue.Consumers})
	}
	return stats, nil
}

// PurgeQueue 为运维维护清空指定队列中的就绪消息。
func (b *RabbitMQ) PurgeQueue(name string) error {
	if b == nil || b.publisher == nil || strings.TrimSpace(name) == "" {
		return errors.New("RabbitMQ queue purge requires an initialized publisher and queue name")
	}
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	_, err := b.publisher.QueuePurge(name, false)
	if err != nil {
		return fmt.Errorf("清空 RabbitMQ 队列 %s: %w", name, err)
	}
	return nil
}

// InspectQueue 查询指定队列的消息深度和消费者数。
func (b *RabbitMQ) InspectQueue(name string) (RabbitQueueStats, error) {
	if b == nil || b.publisher == nil || strings.TrimSpace(name) == "" {
		return RabbitQueueStats{}, errors.New("RabbitMQ queue inspection requires an initialized publisher and queue name")
	}
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	queue, err := b.publisher.QueueInspect(name)
	if err != nil {
		return RabbitQueueStats{}, fmt.Errorf("检查 RabbitMQ 队列 %s: %w", name, err)
	}
	return RabbitQueueStats{Name: queue.Name, Messages: queue.Messages, Consumers: queue.Consumers}, nil
}

// PublishTask 发布持久任务并等待 Broker Confirm；未确认时调用方必须保留 Outbox 待重试状态。
func (b *RabbitMQ) PublishTask(ctx context.Context, message RabbitTaskMessage) error {
	if b == nil || b.publisher == nil {
		return errors.New("RabbitMQ 发布 Channel 未初始化")
	}
	if strings.TrimSpace(message.ID) == "" || strings.TrimSpace(message.Type) == "" ||
		strings.TrimSpace(message.Exchange) == "" || strings.TrimSpace(message.RoutingKey) == "" {
		return errors.New("RabbitMQ 任务消息缺少 ID、类型、Exchange 或路由键")
	}
	if len(message.Body) == 0 {
		return errors.New("RabbitMQ 任务消息正文不能为空")
	}

	b.publishMu.Lock()
	defer b.publishMu.Unlock()

	publishCtx, cancel := context.WithTimeout(ctx, b.publishTimeout)
	defer cancel()
	confirmation, err := b.publisher.PublishWithDeferredConfirmWithContext(
		publishCtx,
		message.Exchange,
		message.RoutingKey,
		true,
		false,
		amqp.Publishing{
			DeliveryMode: amqp.Persistent,
			ContentType:  "application/json",
			MessageId:    message.ID,
			Type:         message.Type,
			Timestamp:    time.Now().UTC(),
			Headers:      injectTraceHeaders(publishCtx),
			Body:         message.Body,
		},
	)
	if err != nil {
		return fmt.Errorf("发布 RabbitMQ 任务消息: %w", err)
	}
	if confirmation == nil {
		return errors.New("RabbitMQ 未返回 Publisher Confirm 句柄")
	}
	acknowledged, err := confirmation.WaitContext(publishCtx)
	if err != nil {
		return fmt.Errorf("等待 RabbitMQ Publisher Confirm: %w", err)
	}
	if !acknowledged {
		return errors.New("RabbitMQ 拒绝任务消息")
	}
	return nil
}

func injectTraceHeaders(ctx context.Context) amqp.Table {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	if len(carrier) == 0 {
		return nil
	}
	headers := make(amqp.Table, len(carrier))
	for key, value := range carrier {
		headers[key] = value
	}
	return headers
}

// ExtractTraceContext restores W3C trace metadata from a generic AMQP delivery.
func ExtractTraceContext(ctx context.Context, headers amqp.Table) context.Context {
	carrier := propagation.MapCarrier{}
	for key, value := range headers {
		if text, ok := value.(string); ok {
			carrier[key] = text
		}
	}
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

// OpenConsumer 为调用方指定的队列创建独立连接和手动 Ack Consumer。
func (b *RabbitMQ) OpenConsumer(ctx context.Context, queueName, consumerName, connectionName string) (*RabbitConsumer, error) {
	if b == nil || strings.TrimSpace(b.url) == "" {
		return nil, errors.New("RabbitMQ 消费连接配置为空")
	}
	properties := amqp.NewConnectionProperties()
	properties.SetClientConnectionName(connectionName)
	connection, err := amqp.DialConfig(b.url, amqp.Config{
		Properties: properties,
		Recovery:   new(amqp.Recovery),
	})
	if err != nil {
		return nil, fmt.Errorf("连接 RabbitMQ Consumer: %w", err)
	}
	channel, err := connection.Channel()
	if err != nil {
		_ = connection.Close()
		return nil, fmt.Errorf("创建 RabbitMQ Consumer Channel: %w", err)
	}
	if err := channel.Qos(b.prefetch, 0, false); err != nil {
		_ = channel.Close()
		_ = connection.Close()
		return nil, fmt.Errorf("设置 RabbitMQ Consumer Prefetch: %w", err)
	}
	deliveries, err := channel.ConsumeWithContext(ctx, queueName, consumerName, false, false, false, false, nil)
	if err != nil {
		_ = channel.Close()
		_ = connection.Close()
		return nil, fmt.Errorf("启动 RabbitMQ Consumer: %w", err)
	}
	return &RabbitConsumer{Deliveries: deliveries, connection: connection, channel: channel}, nil
}

// Health 检查发布连接当前是否仍可用；连接恢复期间返回未就绪。
func (b *RabbitMQ) Health(context.Context) error {
	if b == nil || b.connection == nil || b.connection.IsClosed() || amqp.LifeCycleState(b.state.Load()) != amqp.StateOpen {
		return errors.New("RabbitMQ 连接不可用")
	}
	return nil
}

// FatalErrors 返回自动恢复耗尽等不可自愈连接错误；调用方应退出并交给进程管理器重启。
func (b *RabbitMQ) FatalErrors() <-chan error {
	return b.fatalErrors
}

func (b *RabbitMQ) trackConnectionState() {
	b.state.Store(uint32(amqp.StateOpen))
	stateChanges := make(chan *amqp.StateChanged, 1)
	b.connection.NotifyStateChange(stateChanges)
	go func() {
		for change := range stateChanges {
			b.state.Store(uint32(change.To))
			if change.To == amqp.StateClosed && change.Err != nil {
				select {
				case b.fatalErrors <- change.Err:
				default:
				}
			}
		}
	}()
}

// Close 关闭发布 Channel 和连接。
func (b *RabbitMQ) Close() error {
	if b == nil {
		return nil
	}
	var closeErrors []error
	if b.publisher != nil && !b.publisher.IsClosed() {
		closeErrors = append(closeErrors, b.publisher.Close())
	}
	if b.connection != nil && !b.connection.IsClosed() {
		closeErrors = append(closeErrors, b.connection.Close())
	}
	return errors.Join(closeErrors...)
}

// Close 取消 Consumer 并关闭其独立连接；未 Ack 的消息由 RabbitMQ 自动重新入队。
func (c *RabbitConsumer) Close() error {
	if c == nil {
		return nil
	}
	var closeErrors []error
	if c.channel != nil && !c.channel.IsClosed() {
		closeErrors = append(closeErrors, c.channel.Close())
	}
	if c.connection != nil && !c.connection.IsClosed() {
		closeErrors = append(closeErrors, c.connection.Close())
	}
	return errors.Join(closeErrors...)
}

func validateRabbitMQSettings(settings config.RabbitMQ) error {
	if strings.TrimSpace(settings.URL) == "" {
		return errors.New("RabbitMQ URL 不能为空")
	}
	if settings.Prefetch <= 0 {
		return errors.New("RabbitMQ Prefetch 必须大于零")
	}
	if settings.PublishTimeoutSeconds <= 0 {
		return errors.New("RabbitMQ 发布确认超时必须大于零")
	}
	return nil
}
