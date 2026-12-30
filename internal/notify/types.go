package notify

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrChannelNotImplemented is returned by reserved notification channel stubs
// whose delivery implementations are deferred beyond v1.
var ErrChannelNotImplemented = errors.New("notification channel is not implemented")

// ErrUnknownChannel is returned when looking up or dispatching to an
// unregistered notification channel type.
var ErrUnknownChannel = errors.New("unknown notification channel type")

// AlertMessage represents a normalized alert notification payload delivered
// across all Notifier implementations.
type AlertMessage struct {
	Severity      string    `json:"severity"`
	Status        string    `json:"status"` // "firing" | "resolved"
	RuleType      string    `json:"rule_type"`
	ServerName    string    `json:"server_name"`
	ProviderLabel string    `json:"provider_label"`
	Title         string    `json:"title"`
	Summary       string    `json:"summary"`
	CurrentValue  string    `json:"current_value"`
	Threshold     string    `json:"threshold"`
	OccurredAt    time.Time `json:"occurred_at"`
	Timezone      string    `json:"timezone"`
	DashboardURL  string    `json:"dashboard_url"`
}

// ChannelMeta describes a notification channel type for UI discovery and API responses.
type ChannelMeta struct {
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
	Implemented bool   `json:"implemented"`
	Description string `json:"description"`
}

// Notifier is the pluggable notification channel contract.
type Notifier interface {
	Type() string
	Validate(cfg []byte) error
	Send(ctx context.Context, cfg []byte, msg AlertMessage) error
}

// stubNotifier reserves a channel type in the registry until its delivery logic is added.
type stubNotifier struct {
	channelType string
}

func (s *stubNotifier) Type() string {
	return s.channelType
}

func (s *stubNotifier) Validate(_ []byte) error {
	return ErrChannelNotImplemented
}

func (s *stubNotifier) Send(_ context.Context, _ []byte, _ AlertMessage) error {
	return ErrChannelNotImplemented
}

// Registry stores registered Notifier implementations and their channel metadata.
type Registry struct {
	mu        sync.RWMutex
	order     []string
	notifiers map[string]Notifier
	metas     map[string]ChannelMeta
}

// NewRegistry creates an empty notification registry.
func NewRegistry() *Registry {
	return &Registry{
		notifiers: make(map[string]Notifier),
		metas:     make(map[string]ChannelMeta),
	}
}

// NewDefaultRegistry returns a Registry pre-populated with the v1 SMTP email
// notifier and 5 reserved channel stubs (telegram, wecom, feishu, dingtalk, webhook).
func NewDefaultRegistry() *Registry {
	r := NewRegistry()

	r.Register(ChannelMeta{
		Type:        "email",
		DisplayName: "邮件 (SMTP)",
		Implemented: true,
		Description: "通过 SMTP 发送 HTML 与纯文本双格式告警邮件，支持 STARTTLS / SSL/TLS 与多收件人",
	}, NewEmailNotifier())

	reserved := []ChannelMeta{
		{
			Type:        "telegram",
			DisplayName: "Telegram Bot",
			Implemented: false,
			Description: "通过 Telegram Bot API 推送告警通知（接口已预留，待接入）",
		},
		{
			Type:        "wecom",
			DisplayName: "企业微信",
			Implemented: false,
			Description: "通过企业微信群机器人 Webhook 推送告警通知（接口已预留，待接入）",
		},
		{
			Type:        "feishu",
			DisplayName: "飞书",
			Implemented: false,
			Description: "通过飞书自定义机器人推送告警卡片（接口已预留，待接入）",
		},
		{
			Type:        "dingtalk",
			DisplayName: "钉钉",
			Implemented: false,
			Description: "通过钉钉自定义机器人推送告警通知（接口已预留，待接入）",
		},
		{
			Type:        "webhook",
			DisplayName: "Webhook",
			Implemented: false,
			Description: "向自定义 HTTP Endpoint 推送 JSON 告警载荷（接口已预留，待接入）",
		},
	}

	for _, meta := range reserved {
		r.Register(meta, &stubNotifier{channelType: meta.Type})
	}

	return r
}

// Register adds or updates a channel metadata entry and its Notifier implementation.
func (r *Registry) Register(meta ChannelMeta, n Notifier) {
	if meta.Type == "" && n != nil {
		meta.Type = n.Type()
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.metas[meta.Type]; !exists {
		r.order = append(r.order, meta.Type)
	}
	r.metas[meta.Type] = meta
	if n != nil {
		r.notifiers[meta.Type] = n
	}
}

// Get retrieves the Notifier registered for channelType.
func (r *Registry) Get(channelType string) (Notifier, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n, ok := r.notifiers[channelType]
	return n, ok
}

// GetMeta retrieves the ChannelMeta registered for channelType.
func (r *Registry) GetMeta(channelType string) (ChannelMeta, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.metas[channelType]
	return m, ok
}

// ListMeta returns all registered ChannelMeta entries in deterministic registration order.
func (r *Registry) ListMeta() []ChannelMeta {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ChannelMeta, 0, len(r.order))
	for _, t := range r.order {
		out = append(out, r.metas[t])
	}
	return out
}

// Validate validates channel configuration bytes using the registered notifier.
func (r *Registry) Validate(channelType string, cfg []byte) error {
	n, ok := r.Get(channelType)
	if !ok {
		return ErrUnknownChannel
	}
	return n.Validate(cfg)
}

// Send dispatches msg via the registered notifier for channelType.
func (r *Registry) Send(ctx context.Context, channelType string, cfg []byte, msg AlertMessage) error {
	n, ok := r.Get(channelType)
	if !ok {
		return ErrUnknownChannel
	}
	return n.Send(ctx, cfg, msg)
}
