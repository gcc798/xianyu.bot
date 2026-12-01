package service

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino/components/embedding"
	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"
)

// Service 汇总 HTTP 层直接使用的系统与闲鱼业务服务。
type Service struct {
	User             *UserService             // User 管理系统用户。
	Dictionary       *DictionaryService       // Dictionary 管理系统字典。
	DictionaryDetail *DictionaryDetailService // DictionaryDetail 管理字典条目。
	LoginLog         *LoginLogService         // LoginLog 管理登录审计。
	Status           *Status                  // Status 提供健康状态与仪表盘统计。
	Account          *Account                 // Account 管理闲鱼账号与凭据。
	Product          *Product                 // Product 管理闲鱼商品。
	ReplyRule        *ReplyRule               // ReplyRule 管理自动回复规则。
	DeliveryRule     *DeliveryRule            // DeliveryRule 管理自动发货规则。
	Delivery         *Delivery                // Delivery 调度自动发货。
	Relist           *Relist                  // Relist 调度商品自动重发。
	Order            *Order                   // Order 管理闲鱼订单。
	Message          *Message                 // Message 管理闲鱼消息与自动回复。
	QRLogin          *QRLogin                 // QRLogin 管理二维码登录会话。
	WebSocket        *WebSocketService        // WebSocket 管理闲鱼消息连接。
	BusinessEvent    *BusinessEvent           // BusinessEvent 记录业务审计事件。
	TelegramAPI      *TelegramAPIConfig       // TelegramAPI 管理 Telegram 应用凭据。
	RAGTask          *RAGTask                 // RAGTask 管理知识构建任务状态、取消和显式重试。
	RAGKnowledge     *RAGKnowledge            // RAGKnowledge 管理知识库、来源和构建请求。
}

// RAGKnowledgeSettings 固定用户提交来源时使用的索引 Provider 与 Embedding 模型。
type RAGKnowledgeSettings struct {
	Provider       string             // Provider 是当前启用的 VectorStore。
	EmbeddingModel string             // EmbeddingModel 是 Worker 固定使用的模型名。
	Dimensions     int                // Dimensions 是模型输出向量维度。
	VectorStore    rag.VectorStore    // VectorStore 执行经授权的 Dense Search。
	Embedding      config.Embedding   // Embedding 固定查询使用的兼容 API 和模型快照。
	ObjectStore    *minio.Client      // ObjectStore 由进程入口初始化，知识库模块不创建外部客户端。
	ObjectBucket   string             // ObjectBucket 是知识附件上传及索引读取使用的存储桶。
	Embedder       embedding.Embedder // Embedder 是入口初始化并共享的 Embedding Provider。
}

// New 组装共享同一数据库和根上下文的全部业务服务。
func New(ctx context.Context, db *gorm.DB, sendNotificationEmail func(string, string) error, ragSettings ...RAGKnowledgeSettings) (*Service, error) {
	root := contextOrBackground(ctx)
	events := NewBusinessEvent(db)
	accounts := NewAccount(db, events)
	rules := NewReplyRule(db)
	deliveryRules := NewDeliveryRule(db)
	orders := NewOrder(db, events)
	products := NewProduct(db, events)
	relists := NewRelist(db, events, products)
	deliveries := NewDelivery(root, db, events, orders, deliveryRules, relists)
	orders.planner = deliveries
	messages := NewMessage(root, db, events, rules, orders, deliveries)
	webSocket := NewWebSocketService(root, db, events, messages, sendNotificationEmail)
	webSocket.accounts = accounts
	accounts.webSocket = webSocket
	messages.sender = webSocket
	orders.sender = webSocket
	webSocket.delivery = deliveries
	var knowledgeSettings RAGKnowledgeSettings
	if len(ragSettings) > 0 {
		knowledgeSettings = ragSettings[0]
	}
	knowledge, err := NewRAGKnowledge(db, knowledgeSettings)
	if err != nil {
		return nil, fmt.Errorf("initialize knowledge service: %w", err)
	}
	messages.assistant = knowledge.Search
	return &Service{
		User:       NewUserService(db),
		Dictionary: NewDictionaryService(db), DictionaryDetail: NewDictionaryDetailService(db), LoginLog: NewLoginLogService(db),
		Status: NewStatus(db), Account: accounts, Product: products, ReplyRule: rules, DeliveryRule: deliveryRules,
		Delivery: deliveries, Relist: relists, Order: orders, Message: messages,
		QRLogin: NewQRLogin(root, accounts), WebSocket: webSocket, BusinessEvent: events,
		TelegramAPI:  NewTelegramAPIConfig(db),
		RAGTask:      NewRAGTask(db),
		RAGKnowledge: knowledge,
	}, nil
}

// contextOrBackground 保留有效根上下文，nil 时回退到后台上下文。
func contextOrBackground(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}
