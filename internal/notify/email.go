package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultDialTimeout is the default TCP/TLS dial timeout for SMTP connections.
	DefaultDialTimeout = 15 * time.Second
	// DefaultIOTimeout caps total SMTP protocol exchange time when ctx has no earlier deadline.
	DefaultIOTimeout = 30 * time.Second
	// DefaultTimezone is the fallback timezone for rendering alert timestamps.
	DefaultTimezone = "Asia/Shanghai"
)

// EmailConfig holds SMTP connection and addressing configuration for EmailNotifier.
type EmailConfig struct {
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Encryption  string   `json:"encryption"` // "starttls" | "tls" | "none"
	Username    string   `json:"username"`
	Password    string   `json:"password"`
	FromAddress string   `json:"from_address"`
	FromName    string   `json:"from_name"`
	ToAddresses []string `json:"to_addresses"`
}

// EmailNotifier delivers alerts via SMTP using Go stdlib net/smtp and crypto/tls.
type EmailNotifier struct {
	dialTimeout time.Duration
	ioTimeout   time.Duration
	tlsConfig   *tls.Config // optional test hook; nil uses standard TLS 1.2+ verification
}

// NewEmailNotifier creates a new SMTP EmailNotifier with a 15-second dial timeout.
func NewEmailNotifier() *EmailNotifier {
	return &EmailNotifier{
		dialTimeout: DefaultDialTimeout,
		ioTimeout:   DefaultIOTimeout,
	}
}

// Type returns the channel identifier "email".
func (n *EmailNotifier) Type() string {
	return "email"
}

// Validate parses and validates JSON-encoded EmailConfig without leaking credentials.
func (n *EmailNotifier) Validate(cfg []byte) error {
	_, err := parseAndValidateEmailConfig(cfg)
	return err
}

// Send formats msg as a multipart/alternative (text/plain + text/html) RFC 5322 email
// and delivers it to all configured recipients over SMTP.
func (n *EmailNotifier) Send(ctx context.Context, cfgJSON []byte, msg AlertMessage) error {
	cfg, err := parseAndValidateEmailConfig(cfgJSON)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	rawMessage, err := buildEmailMessage(cfg, msg)
	if err != nil {
		return fmt.Errorf("build email message: %w", err)
	}

	dialTimeout := n.dialTimeout
	if dialTimeout <= 0 {
		dialTimeout = DefaultDialTimeout
	}
	ioTimeout := n.ioTimeout
	if ioTimeout <= 0 {
		ioTimeout = DefaultIOTimeout
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: dialTimeout}

	var tlsCfg *tls.Config
	if cfg.Encryption == "tls" || cfg.Encryption == "starttls" {
		if n.tlsConfig != nil {
			tlsCfg = n.tlsConfig.Clone()
		} else {
			tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		if tlsCfg.MinVersion == 0 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
		tlsCfg.ServerName = cfg.Host
	}

	var conn net.Conn
	if cfg.Encryption == "tls" {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return sanitizeSMTPError("smtp dial failed", err, cfg.Username, cfg.Password)
	}

	deadline := time.Now().Add(ioTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	// Unblock in-flight I/O immediately if ctx is canceled mid-session.
	done := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watchDone
	}()

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sanitizeSMTPError("smtp handshake failed", err, cfg.Username, cfg.Password)
	}

	closed := false
	defer func() {
		if !closed {
			_ = client.Close()
		}
	}()

	if cfg.Encryption == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("smtp server does not advertise STARTTLS")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return sanitizeSMTPError("smtp STARTTLS failed", err, cfg.Username, cfg.Password)
		}
	}

	if cfg.Username != "" {
		ok, mechs := client.Extension("AUTH")
		if !ok {
			return errors.New("smtp server does not advertise AUTH")
		}
		auth, err := selectSMTPAuth(mechs, cfg)
		if err != nil {
			return err
		}
		if err := client.Auth(auth); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return sanitizeSMTPError("smtp auth failed", err, cfg.Username, cfg.Password)
		}
	}

	if err := client.Mail(cfg.FromAddress); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sanitizeSMTPError("smtp MAIL FROM failed", err, cfg.Username, cfg.Password)
	}

	for _, rcpt := range cfg.ToAddresses {
		if err := client.Rcpt(rcpt); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return sanitizeSMTPError("smtp RCPT TO failed", err, cfg.Username, cfg.Password)
		}
	}

	wc, err := client.Data()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sanitizeSMTPError("smtp DATA failed", err, cfg.Username, cfg.Password)
	}
	if _, err := wc.Write(rawMessage); err != nil {
		_ = wc.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sanitizeSMTPError("smtp write message failed", err, cfg.Username, cfg.Password)
	}
	if err := wc.Close(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sanitizeSMTPError("smtp finish DATA failed", err, cfg.Username, cfg.Password)
	}

	closed = true
	if err := client.Quit(); err != nil {
		_ = client.Close()
		if !errors.Is(err, io.EOF) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return sanitizeSMTPError("smtp QUIT failed", err, cfg.Username, cfg.Password)
		}
	}
	return nil
}

func parseAndValidateEmailConfig(raw []byte) (EmailConfig, error) {
	var cfg EmailConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		// Never include raw config bytes or json details that could expose credentials.
		return EmailConfig{}, errors.New("invalid email config json")
	}

	cfg.Host = strings.TrimSpace(cfg.Host)
	if cfg.Host == "" {
		return EmailConfig{}, errors.New("smtp host is required")
	}
	if strings.ContainsAny(cfg.Host, "\r\n\t ") {
		return EmailConfig{}, errors.New("smtp host contains invalid characters")
	}

	if cfg.Port < 1 || cfg.Port > 65535 {
		return EmailConfig{}, errors.New("smtp port must be between 1 and 65535")
	}

	cfg.Encryption = strings.ToLower(strings.TrimSpace(cfg.Encryption))
	switch cfg.Encryption {
	case "starttls", "tls", "none":
	default:
		return EmailConfig{}, errors.New("smtp encryption must be one of starttls, tls, or none")
	}

	if containsCRLF(cfg.FromName) {
		return EmailConfig{}, errors.New("from_name must not contain newline characters")
	}
	cfg.FromName = strings.TrimSpace(cfg.FromName)

	fromAddr, err := validatePlainEmailAddress(cfg.FromAddress)
	if err != nil {
		return EmailConfig{}, fmt.Errorf("invalid from_address: %w", err)
	}
	cfg.FromAddress = fromAddr

	if len(cfg.ToAddresses) == 0 {
		return EmailConfig{}, errors.New("at least one recipient in to_addresses is required")
	}
	seen := make(map[string]struct{}, len(cfg.ToAddresses))
	cleaned := make([]string, 0, len(cfg.ToAddresses))
	for _, rcpt := range cfg.ToAddresses {
		addr, err := validatePlainEmailAddress(rcpt)
		if err != nil {
			return EmailConfig{}, fmt.Errorf("invalid to_addresses entry: %w", err)
		}
		key := strings.ToLower(addr)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, addr)
	}
	cfg.ToAddresses = cleaned

	return cfg, nil
}

func validatePlainEmailAddress(raw string) (string, error) {
	if containsCRLF(raw) {
		return "", errors.New("address must not contain newline characters")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("address is empty")
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil {
		return "", errors.New("malformed email address")
	}
	if parsed.Address != trimmed || strings.ContainsAny(parsed.Address, "<>\r\n ") {
		return "", errors.New("address must be a plain email without display name or angle brackets")
	}
	parts := strings.Split(parsed.Address, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", errors.New("malformed email address")
	}
	return parsed.Address, nil
}

func containsCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

func selectSMTPAuth(mechs string, cfg EmailConfig) (smtp.Auth, error) {
	requireTLS := cfg.Encryption != "none"
	hasPlain := false
	hasLogin := false
	for _, f := range strings.Fields(strings.ToUpper(mechs)) {
		switch f {
		case "PLAIN":
			hasPlain = true
		case "LOGIN":
			hasLogin = true
		}
	}
	if hasPlain {
		return &plainSMTPAuth{
			username:   cfg.Username,
			password:   cfg.Password,
			host:       cfg.Host,
			requireTLS: requireTLS,
		}, nil
	}
	if hasLogin {
		return &loginSMTPAuth{
			username:   cfg.Username,
			password:   cfg.Password,
			host:       cfg.Host,
			requireTLS: requireTLS,
		}, nil
	}
	return nil, errors.New("smtp server does not support PLAIN or LOGIN authentication")
}

type plainSMTPAuth struct {
	username   string
	password   string
	host       string
	requireTLS bool
}

func (a *plainSMTPAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if a.requireTLS && !server.TLS {
		return "", nil, errors.New("refusing SMTP AUTH over unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("smtp host mismatch during authentication")
	}
	resp := []byte("\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *plainSMTPAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected SMTP PLAIN challenge")
	}
	return nil, nil
}

type loginSMTPAuth struct {
	username   string
	password   string
	host       string
	requireTLS bool
}

func (a *loginSMTPAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if a.requireTLS && !server.TLS {
		return "", nil, errors.New("refusing SMTP AUTH over unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("smtp host mismatch during authentication")
	}
	return "LOGIN", nil, nil
}

func (a *loginSMTPAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "user"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "pass"):
		return []byte(a.password), nil
	default:
		return nil, errors.New("unexpected SMTP LOGIN challenge")
	}
}

func sanitizeSMTPError(prefix string, err error, username, password string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if password != "" {
		plainToken := base64.StdEncoding.EncodeToString([]byte("\x00" + username + "\x00" + password))
		passB64 := base64.StdEncoding.EncodeToString([]byte(password))
		if plainToken != "" {
			msg = strings.ReplaceAll(msg, plainToken, "[REDACTED]")
		}
		if len(password) >= 4 {
			msg = strings.ReplaceAll(msg, passB64, "[REDACTED]")
			msg = strings.ReplaceAll(msg, password, "[REDACTED]")
		} else if strings.Contains(msg, password) {
			// For very short passwords, avoid exposing the raw server message entirely.
			return errors.New(prefix)
		}
	}
	return fmt.Errorf("%s: %s", prefix, msg)
}

type emailTemplateData struct {
	StatusLabel    string
	SeverityLabel  string
	RuleLabel      string
	AccentColor    string
	BadgeBgColor   string
	BadgeTextColor string
	SubjectText    string
	Title          string
	Summary        string
	ServerName     string
	ProviderLabel  string
	CurrentValue   string
	Threshold      string
	FormattedTime  string
	DashboardURL   string
	SafeLinkURL    string
}

var alertEmailHTMLTemplate = template.Must(template.New("alert_email").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>{{.SubjectText}}</title>
</head>
<body style="margin:0;padding:24px 12px;background-color:#f4f6f9;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'PingFang SC','Microsoft YaHei',sans-serif;color:#1f2937;">
  <table role="presentation" cellpadding="0" cellspacing="0" width="100%" style="max-width:600px;margin:0 auto;background-color:#ffffff;border-radius:10px;border:1px solid #e5e7eb;overflow:hidden;">
    <tr>
      <td style="height:4px;background-color:{{.AccentColor}};font-size:0;line-height:0;">&nbsp;</td>
    </tr>
    <tr>
      <td style="padding:24px 28px 16px 28px;">
        <span style="display:inline-block;padding:4px 10px;border-radius:9999px;font-size:12px;font-weight:600;background-color:{{.BadgeBgColor}};color:{{.BadgeTextColor}};">{{.StatusLabel}} · {{.SeverityLabel}}</span>
        <h1 style="margin:14px 0 8px 0;font-size:20px;line-height:1.4;color:#111827;">{{.Title}}</h1>
        {{- if .Summary}}
        <p style="margin:0;font-size:14px;line-height:1.6;color:#4b5563;">{{.Summary}}</p>
        {{- end}}
      </td>
    </tr>
    <tr>
      <td style="padding:0 28px 20px 28px;">
        <table role="presentation" cellpadding="0" cellspacing="0" width="100%" style="border-collapse:collapse;border-top:1px solid #f3f4f6;">
          {{- if .ServerName}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">服务器</td>
            <td style="padding:10px 0;font-size:13px;font-weight:600;color:#111827;border-bottom:1px solid #f3f4f6;">{{.ServerName}}</td>
          </tr>
          {{- end}}
          {{- if .ProviderLabel}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">运营商</td>
            <td style="padding:10px 0;font-size:13px;color:#111827;border-bottom:1px solid #f3f4f6;">{{.ProviderLabel}}</td>
          </tr>
          {{- end}}
          {{- if .RuleLabel}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">告警类型</td>
            <td style="padding:10px 0;font-size:13px;color:#111827;border-bottom:1px solid #f3f4f6;">{{.RuleLabel}}</td>
          </tr>
          {{- end}}
          {{- if .CurrentValue}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">当前指标</td>
            <td style="padding:10px 0;font-size:13px;font-weight:600;color:{{.AccentColor}};border-bottom:1px solid #f3f4f6;">{{.CurrentValue}}</td>
          </tr>
          {{- end}}
          {{- if .Threshold}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">触发阈值</td>
            <td style="padding:10px 0;font-size:13px;color:#111827;border-bottom:1px solid #f3f4f6;">{{.Threshold}}</td>
          </tr>
          {{- end}}
          <tr>
            <td style="padding:10px 0;width:110px;font-size:13px;color:#6b7280;border-bottom:1px solid #f3f4f6;">发生时间</td>
            <td style="padding:10px 0;font-size:13px;color:#111827;border-bottom:1px solid #f3f4f6;">{{.FormattedTime}}</td>
          </tr>
        </table>
      </td>
    </tr>
    {{- if .SafeLinkURL}}
    <tr>
      <td style="padding:0 28px 24px 28px;">
        <a href="{{.SafeLinkURL}}" style="display:inline-block;padding:10px 18px;background-color:{{.AccentColor}};color:#ffffff;text-decoration:none;border-radius:6px;font-size:14px;font-weight:600;">查看监控面板</a>
        <p style="margin:10px 0 0 0;font-size:12px;color:#6b7280;word-break:break-all;">{{.SafeLinkURL}}</p>
      </td>
    </tr>
    {{- end}}
    <tr>
      <td style="padding:14px 28px;background-color:#f9fafb;border-top:1px solid #f3f4f6;font-size:12px;color:#9ca3af;">
        ServerMonitor 自动告警通知 · 请勿直接回复此邮件
      </td>
    </tr>
  </table>
</body>
</html>`))

func buildEmailMessage(cfg EmailConfig, msg AlertMessage) ([]byte, error) {
	loc, tzLabel := resolveTimezone(msg.Timezone)
	occurredAt := msg.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	localTime := occurredAt.In(loc)
	formattedTime := fmt.Sprintf("%s (%s)", localTime.Format("2006-01-02 15:04:05 -07:00"), tzLabel)

	subject := buildSubject(msg)
	data := buildTemplateData(msg, subject, formattedTime)

	plainText := renderPlainText(data)
	var htmlBuf bytes.Buffer
	if err := alertEmailHTMLTemplate.Execute(&htmlBuf, data); err != nil {
		return nil, fmt.Errorf("render html template: %w", err)
	}

	boundary, err := generateBoundary()
	if err != nil {
		return nil, fmt.Errorf("generate mime boundary: %w", err)
	}

	fromName := cfg.FromName
	if fromName == "" {
		fromName = "ServerMonitor"
	}
	fromHeader := (&mail.Address{Name: fromName, Address: cfg.FromAddress}).String()
	encodedSubject := encodeRFC2047(subject)
	messageID := generateMessageID(cfg.FromAddress)

	var out bytes.Buffer
	fmt.Fprintf(&out, "From: %s\r\n", fromHeader)
	fmt.Fprintf(&out, "To: %s\r\n", strings.Join(cfg.ToAddresses, ", "))
	fmt.Fprintf(&out, "Subject: %s\r\n", encodedSubject)
	fmt.Fprintf(&out, "Date: %s\r\n", localTime.Format(time.RFC1123Z))
	fmt.Fprintf(&out, "Message-ID: %s\r\n", messageID)
	fmt.Fprintf(&out, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&out, "Content-Type: multipart/alternative; boundary=%q\r\n", boundary)
	out.WriteString("\r\n")

	mw := multipart.NewWriter(&out)
	if err := mw.SetBoundary(boundary); err != nil {
		return nil, err
	}

	if err := writeQPPart(mw, "text/plain; charset=UTF-8", plainText); err != nil {
		return nil, err
	}
	if err := writeQPPart(mw, "text/html; charset=UTF-8", htmlBuf.String()); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

func writeQPPart(mw *multipart.Writer, contentType, body string) error {
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", contentType)
	header.Set("Content-Transfer-Encoding", "quoted-printable")
	part, err := mw.CreatePart(header)
	if err != nil {
		return err
	}
	qpw := quotedprintable.NewWriter(part)
	if _, err := io.WriteString(qpw, body); err != nil {
		return err
	}
	return qpw.Close()
}

func renderPlainText(d emailTemplateData) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s\r\n", d.SubjectText)
	sb.WriteString(strings.Repeat("=", 48) + "\r\n")
	fmt.Fprintf(&sb, "状态: %s (%s)\r\n", d.StatusLabel, d.SeverityLabel)
	if d.ServerName != "" {
		fmt.Fprintf(&sb, "服务器: %s\r\n", d.ServerName)
	}
	if d.ProviderLabel != "" {
		fmt.Fprintf(&sb, "运营商: %s\r\n", d.ProviderLabel)
	}
	if d.RuleLabel != "" {
		fmt.Fprintf(&sb, "告警类型: %s\r\n", d.RuleLabel)
	}
	if d.CurrentValue != "" {
		fmt.Fprintf(&sb, "当前指标: %s\r\n", d.CurrentValue)
	}
	if d.Threshold != "" {
		fmt.Fprintf(&sb, "触发阈值: %s\r\n", d.Threshold)
	}
	fmt.Fprintf(&sb, "发生时间: %s\r\n", d.FormattedTime)
	if d.Summary != "" {
		fmt.Fprintf(&sb, "\r\n详情:\r\n%s\r\n", d.Summary)
	}
	if d.SafeLinkURL != "" {
		fmt.Fprintf(&sb, "\r\n面板直达链接:\r\n%s\r\n", d.SafeLinkURL)
	}
	sb.WriteString("\r\n-- ServerMonitor\r\n")
	return sb.String()
}

func buildTemplateData(msg AlertMessage, subject, formattedTime string) emailTemplateData {
	isResolved := strings.EqualFold(strings.TrimSpace(msg.Status), "resolved")
	statusLabel := "告警触发"
	if isResolved {
		statusLabel = "告警恢复"
	}

	severityLabel, accent, badgeBg, badgeText := styleForSeverity(msg.Severity, isResolved)

	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = subject
	}

	safeURL := ""
	if isSafeHTTPURL(msg.DashboardURL) {
		safeURL = strings.TrimSpace(msg.DashboardURL)
	}

	return emailTemplateData{
		StatusLabel:    statusLabel,
		SeverityLabel:  severityLabel,
		RuleLabel:      ruleTypeLabel(msg.RuleType),
		AccentColor:    accent,
		BadgeBgColor:   badgeBg,
		BadgeTextColor: badgeText,
		SubjectText:    subject,
		Title:          title,
		Summary:        strings.TrimSpace(msg.Summary),
		ServerName:     strings.TrimSpace(msg.ServerName),
		ProviderLabel:  strings.TrimSpace(msg.ProviderLabel),
		CurrentValue:   strings.TrimSpace(msg.CurrentValue),
		Threshold:      strings.TrimSpace(msg.Threshold),
		FormattedTime:  formattedTime,
		DashboardURL:   strings.TrimSpace(msg.DashboardURL),
		SafeLinkURL:    safeURL,
	}
}

func buildSubject(msg AlertMessage) string {
	prefix := subjectPrefix(msg.Severity, msg.Status)
	server := sanitizeHeaderValue(msg.ServerName)
	title := sanitizeHeaderValue(msg.Title)
	if title == "" {
		title = sanitizeHeaderValue(msg.Summary)
	}
	if title == "" {
		title = "服务器监控告警通知"
	}

	if strings.HasPrefix(title, prefix) {
		return title
	}
	if server != "" && !strings.Contains(title, server) {
		return fmt.Sprintf("%s %s %s", prefix, server, title)
	}
	return fmt.Sprintf("%s %s", prefix, title)
}

func subjectPrefix(severity, status string) string {
	if strings.EqualFold(strings.TrimSpace(status), "resolved") {
		return "[已恢复]"
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "emergency", "fatal", "p0", "紧急":
		return "[紧急]"
	case "critical", "severe", "error", "high", "严重":
		return "[严重]"
	case "warning", "warn", "medium", "警告":
		return "[警告]"
	case "info", "notice", "low", "test", "信息":
		return "[信息]"
	default:
		clean := sanitizeHeaderValue(severity)
		if clean == "" {
			return "[告警]"
		}
		return "[" + clean + "]"
	}
}

func styleForSeverity(severity string, isResolved bool) (label, accent, badgeBg, badgeText string) {
	if isResolved {
		return "已恢复", "#059669", "#ecfdf5", "#047857"
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "emergency", "fatal", "p0", "紧急":
		return "紧急", "#b91c1c", "#fef2f2", "#991b1b"
	case "critical", "severe", "error", "high", "严重":
		return "严重", "#dc2626", "#fef2f2", "#b91c1c"
	case "warning", "warn", "medium", "警告":
		return "警告", "#d97706", "#fffbeb", "#b45309"
	case "info", "notice", "low", "test", "信息":
		return "信息", "#2563eb", "#eff6ff", "#1d4ed8"
	default:
		clean := strings.TrimSpace(severity)
		if clean == "" {
			clean = "告警"
		}
		return clean, "#dc2626", "#fef2f2", "#b91c1c"
	}
}

func ruleTypeLabel(ruleType string) string {
	switch strings.ToLower(strings.TrimSpace(ruleType)) {
	case "offline":
		return "服务器离线 (offline)"
	case "traffic_quota":
		return "流量配额告警 (traffic_quota)"
	case "bandwidth_spike":
		return "带宽异常飙升 (bandwidth_spike)"
	case "provider_sync_error":
		return "运营商同步异常 (provider_sync_error)"
	case "test":
		return "测试通知 (test)"
	default:
		return strings.TrimSpace(ruleType)
	}
}

func resolveTimezone(tz string) (*time.Location, string) {
	tzName := strings.TrimSpace(tz)
	if tzName == "" {
		tzName = DefaultTimezone
	}
	if loc, err := time.LoadLocation(tzName); err == nil {
		return loc, tzName
	}
	if tzName == DefaultTimezone {
		return time.FixedZone(DefaultTimezone, 8*3600), DefaultTimezone
	}
	if loc, err := time.LoadLocation(DefaultTimezone); err == nil {
		return loc, DefaultTimezone
	}
	return time.FixedZone(DefaultTimezone, 8*3600), DefaultTimezone
}

func isSafeHTTPURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || containsCRLF(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func encodeRFC2047(s string) string {
	return mime.BEncoding.Encode("utf-8", s)
}

func generateBoundary() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sm-" + hex.EncodeToString(b[:]), nil
}

func generateMessageID(fromAddr string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	domain := "servermonitor.local"
	if parts := strings.Split(fromAddr, "@"); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	return fmt.Sprintf("<%s.%d@%s>", hex.EncodeToString(b[:]), time.Now().UnixNano(), domain)
}
