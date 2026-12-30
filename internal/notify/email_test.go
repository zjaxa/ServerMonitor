package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedSMTP struct {
	mu           sync.Mutex
	connected    bool
	mailFrom     string
	rcptTo       []string
	authCommands []string
	usedStartTLS bool
	usedTLS      bool
	rawData      string
}

type mockSMTPConfig struct {
	implicitTLS    bool
	allowStartTLS  bool
	tlsConfig      *tls.Config
	authMechanisms string // e.g. "PLAIN LOGIN"
	authFailMsg    string // if non-empty, reply 535 with this message
	hangOnConnect  bool
}

func startMockSMTPServer(t *testing.T, cfg mockSMTPConfig) (string, int, *capturedSMTP, func()) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock smtp: %v", err)
	}
	if cfg.implicitTLS {
		ln = tls.NewListener(ln, cfg.tlsConfig)
	}

	captured := &capturedSMTP{}
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				handleMockSMTPConn(c, cfg, captured)
			}(conn)
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}

	cleanup := func() {
		_ = ln.Close()
		wg.Wait()
	}
	return host, port, captured, cleanup
}

func handleMockSMTPConn(conn net.Conn, cfg mockSMTPConfig, cap *capturedSMTP) {
	cap.mu.Lock()
	cap.connected = true
	cap.mu.Unlock()

	if cfg.hangOnConnect {
		// Hold connection open until closed by peer/test cleanup.
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		return
	}

	if tc, ok := conn.(*tls.Conn); ok {
		if err := tc.Handshake(); err != nil {
			return
		}
		cap.mu.Lock()
		cap.usedTLS = true
		cap.mu.Unlock()
	}

	r := bufio.NewReader(conn)
	writeLine := func(s string) bool {
		_, err := fmt.Fprintf(conn, "%s\r\n", s)
		return err == nil
	}

	if !writeLine("220 mock.smtp.local ESMTP ServerMonitor") {
		return
	}

	inTLS := cfg.implicitTLS
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upper, "EHLO "):
			var caps []string
			caps = append(caps, "250-mock.smtp.local")
			if cfg.allowStartTLS && !inTLS {
				caps = append(caps, "250-STARTTLS")
			}
			if cfg.authMechanisms != "" {
				caps = append(caps, "250-AUTH "+cfg.authMechanisms)
			}
			caps = append(caps, "250 SIZE 10485760")
			for _, c := range caps {
				if !writeLine(c) {
					return
				}
			}

		case strings.HasPrefix(upper, "HELO "):
			if !writeLine("250 mock.smtp.local") {
				return
			}

		case upper == "STARTTLS":
			if !cfg.allowStartTLS || cfg.tlsConfig == nil {
				if !writeLine("454 TLS not available") {
					return
				}
				continue
			}
			if !writeLine("220 Ready to start TLS") {
				return
			}
			tlsConn := tls.Server(conn, cfg.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			r = bufio.NewReader(conn)
			inTLS = true
			cap.mu.Lock()
			cap.usedStartTLS = true
			cap.usedTLS = true
			cap.mu.Unlock()

		case strings.HasPrefix(upper, "AUTH PLAIN"):
			cap.mu.Lock()
			cap.authCommands = append(cap.authCommands, line)
			cap.mu.Unlock()
			if cfg.authFailMsg != "" {
				if !writeLine("535 " + cfg.authFailMsg) {
					return
				}
				continue
			}
			if !writeLine("235 Authentication successful") {
				return
			}

		case upper == "AUTH LOGIN":
			cap.mu.Lock()
			cap.authCommands = append(cap.authCommands, line)
			cap.mu.Unlock()
			if !writeLine("334 VXNlcm5hbWU6") {
				return
			}
			userLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cap.mu.Lock()
			cap.authCommands = append(cap.authCommands, strings.TrimSpace(userLine))
			cap.mu.Unlock()
			if !writeLine("334 UGFzc3dvcmQ6") {
				return
			}
			passLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cap.mu.Lock()
			cap.authCommands = append(cap.authCommands, strings.TrimSpace(passLine))
			cap.mu.Unlock()
			if cfg.authFailMsg != "" {
				if !writeLine("535 " + cfg.authFailMsg) {
					return
				}
				continue
			}
			if !writeLine("235 Authentication successful") {
				return
			}

		case strings.HasPrefix(upper, "MAIL FROM:"):
			addr := strings.TrimSpace(line[len("MAIL FROM:"):])
			cap.mu.Lock()
			cap.mailFrom = addr
			cap.mu.Unlock()
			if !writeLine("250 OK") {
				return
			}

		case strings.HasPrefix(upper, "RCPT TO:"):
			addr := strings.TrimSpace(line[len("RCPT TO:"):])
			cap.mu.Lock()
			cap.rcptTo = append(cap.rcptTo, addr)
			cap.mu.Unlock()
			if !writeLine("250 OK") {
				return
			}

		case upper == "DATA":
			if !writeLine("354 End data with <CR><LF>.<CR><LF>") {
				return
			}
			var sb strings.Builder
			for {
				dataLine, err := r.ReadString('\n')
				if err != nil {
					return
				}
				trimmed := strings.TrimRight(dataLine, "\r\n")
				if trimmed == "." {
					break
				}
				if strings.HasPrefix(trimmed, "..") {
					trimmed = trimmed[1:]
				}
				sb.WriteString(trimmed)
				sb.WriteString("\r\n")
			}
			cap.mu.Lock()
			cap.rawData = sb.String()
			cap.mu.Unlock()
			if !writeLine("250 Queued") {
				return
			}

		case upper == "RSET":
			if !writeLine("250 OK") {
				return
			}

		case upper == "QUIT":
			_ = writeLine("221 Bye")
			return

		default:
			if !writeLine("502 Command not implemented") {
				return
			}
		}
	}
}

func generateSelfSignedTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	serverTLS := &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
		}},
		MinVersion: tls.VersionTLS12,
	}
	clientTLS := &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return serverTLS, clientTLS
}

func parseMultipartEmail(t *testing.T, raw string) (mail.Header, string, string) {
	t.Helper()

	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("mail.ReadMessage failed: %v\nraw:\n%s", err, raw)
	}

	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("parse Content-Type: %v", err)
	}
	if mediaType != "multipart/alternative" {
		t.Fatalf("expected multipart/alternative, got %q", mediaType)
	}
	boundary := params["boundary"]
	if boundary == "" {
		t.Fatalf("missing multipart boundary")
	}

	mr := multipart.NewReader(msg.Body, boundary)
	var plainPart, htmlPart string
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}

		ct, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
		if err != nil {
			t.Fatalf("part Content-Type: %v", err)
		}

		var reader io.Reader = p
		switch strings.ToLower(p.Header.Get("Content-Transfer-Encoding")) {
		case "quoted-printable":
			reader = quotedprintable.NewReader(p)
		case "base64":
			reader = base64.NewDecoder(base64.StdEncoding, p)
		}

		bodyBytes, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read part %s: %v", ct, err)
		}
		switch ct {
		case "text/plain":
			plainPart = string(bodyBytes)
		case "text/html":
			htmlPart = string(bodyBytes)
		}
	}
	return msg.Header, plainPart, htmlPart
}

func TestRegistry_ListsEmailActiveAndFiveReservedChannels(t *testing.T) {
	reg := NewDefaultRegistry()

	metas := reg.ListMeta()
	if len(metas) != 6 {
		t.Fatalf("expected 6 channels, got %d: %+v", len(metas), metas)
	}

	metaByType := make(map[string]ChannelMeta, len(metas))
	for _, m := range metas {
		metaByType[m.Type] = m
	}

	emailMeta, ok := metaByType["email"]
	if !ok {
		t.Fatal("missing email channel meta")
	}
	if !emailMeta.Implemented {
		t.Fatal("expected email.Implemented == true")
	}
	if emailMeta.DisplayName == "" || emailMeta.Description == "" {
		t.Fatalf("expected non-empty email display name and description: %+v", emailMeta)
	}

	emailNotifier, ok := reg.Get("email")
	if !ok || emailNotifier == nil {
		t.Fatal("expected email notifier to be registered")
	}
	if emailNotifier.Type() != "email" {
		t.Fatalf("expected emailNotifier.Type() == email, got %q", emailNotifier.Type())
	}

	reserved := []string{"telegram", "wecom", "feishu", "dingtalk", "webhook"}
	for _, ch := range reserved {
		m, ok := metaByType[ch]
		if !ok {
			t.Fatalf("missing reserved channel %q", ch)
		}
		if m.Implemented {
			t.Fatalf("expected %q Implemented == false", ch)
		}
		if m.DisplayName == "" || m.Description == "" {
			t.Fatalf("expected non-empty metadata for %q: %+v", ch, m)
		}

		n, ok := reg.Get(ch)
		if !ok || n == nil {
			t.Fatalf("expected stub notifier registered for %q", ch)
		}
		if n.Type() != ch {
			t.Fatalf("expected stub Type() == %q, got %q", ch, n.Type())
		}
		if err := n.Send(context.Background(), []byte(`{}`), AlertMessage{}); !errors.Is(err, ErrChannelNotImplemented) {
			t.Fatalf("channel %q Send() err = %v, want ErrChannelNotImplemented", ch, err)
		}
		if err := n.Validate([]byte(`{}`)); !errors.Is(err, ErrChannelNotImplemented) {
			t.Fatalf("channel %q Validate() err = %v, want ErrChannelNotImplemented", ch, err)
		}
	}

	if _, ok := reg.Get("nonexistent"); ok {
		t.Fatal("expected nonexistent channel lookup to return false")
	}
	if err := reg.Send(context.Background(), "nonexistent", nil, AlertMessage{}); !errors.Is(err, ErrUnknownChannel) {
		t.Fatalf("expected ErrUnknownChannel for nonexistent channel, got %v", err)
	}

	// Verify concurrent read safety under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = reg.ListMeta()
			_, _ = reg.Get("email")
			_, _ = reg.GetMeta("telegram")
		}()
	}
	wg.Wait()
}

func TestEmailNotifier_ValidateRejectsInvalidConfigs(t *testing.T) {
	n := NewEmailNotifier()

	base := EmailConfig{
		Host:        "smtp.example.com",
		Port:        587,
		Encryption:  "starttls",
		Username:    "alert@example.com",
		Password:    "super-secret-password",
		FromAddress: "alert@example.com",
		FromName:    "ServerMonitor",
		ToAddresses: []string{"ops@example.com"},
	}

	validBytes, _ := json.Marshal(base)
	if err := n.Validate(validBytes); err != nil {
		t.Fatalf("expected valid config to pass, got: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*EmailConfig)
	}{
		{"missing host", func(c *EmailConfig) { c.Host = "" }},
		{"host with newline", func(c *EmailConfig) { c.Host = "smtp.example.com\r\nBcc:evil@x.com" }},
		{"port zero", func(c *EmailConfig) { c.Port = 0 }},
		{"port negative", func(c *EmailConfig) { c.Port = -1 }},
		{"port too large", func(c *EmailConfig) { c.Port = 70000 }},
		{"invalid encryption", func(c *EmailConfig) { c.Encryption = "ssl" }},
		{"empty encryption", func(c *EmailConfig) { c.Encryption = "" }},
		{"missing from", func(c *EmailConfig) { c.FromAddress = "" }},
		{"invalid from", func(c *EmailConfig) { c.FromAddress = "not-an-email" }},
		{"from header injection", func(c *EmailConfig) { c.FromAddress = "a@b.com\r\nBcc: c@d.com" }},
		{"from name injection", func(c *EmailConfig) { c.FromName = "Monitor\r\nBcc: evil@example.com" }},
		{"empty recipients", func(c *EmailConfig) { c.ToAddresses = nil }},
		{"invalid recipient", func(c *EmailConfig) { c.ToAddresses = []string{"ok@example.com", "bad-addr"} }},
		{"recipient injection", func(c *EmailConfig) { c.ToAddresses = []string{"ok@example.com\nX-Evil: 1"} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.ToAddresses = append([]string(nil), base.ToAddresses...)
			tc.mutate(&cfg)
			raw, _ := json.Marshal(cfg)
			err := n.Validate(raw)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if strings.Contains(err.Error(), base.Password) {
				t.Fatalf("error leaked password: %v", err)
			}
		})
	}

	t.Run("invalid json does not leak password", func(t *testing.T) {
		badJSON := []byte(`{"host":"smtp.example.com","password":"super-secret-password", broken`)
		err := n.Validate(badJSON)
		if err == nil {
			t.Fatal("expected error for invalid json")
		}
		if strings.Contains(err.Error(), "super-secret-password") {
			t.Fatalf("error leaked password: %v", err)
		}
	})
}

func TestEmailNotifier_SendDeliversMultipartHTMLAndTextInTimezone(t *testing.T) {
	host, port, captured, cleanup := startMockSMTPServer(t, mockSMTPConfig{})
	defer cleanup()

	cfg := EmailConfig{
		Host:        host,
		Port:        port,
		Encryption:  "none",
		FromAddress: "alerts@monitor.example.com",
		FromName:    "服务器监控中心",
		ToAddresses: []string{"admin@example.com", "oncall@example.com"},
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}

	// 2026-12-30 12:34:56 UTC == 2026-12-30 20:34:56 Asia/Shanghai (+08:00)
	occurredUTC := time.Date(2026, 12, 30, 12, 34, 56, 0, time.UTC)
	msg := AlertMessage{
		Severity:      "critical",
		Status:        "firing",
		RuleType:      "traffic_quota",
		ServerName:    "ddrn0",
		ProviderLabel: "RackNerd · New York",
		Title:         "流量已达 85% (1.65 TB / 1.95 TB)",
		Summary:       "当期官方流量配额已达到 85% 严重阈值，剩余 309 GB。",
		CurrentValue:  "85% (1.65 TB / 1.95 TB)",
		Threshold:     "80%",
		OccurredAt:    occurredUTC,
		Timezone:      "Asia/Shanghai",
		DashboardURL:  "https://monitor.example.com/servers/1",
	}

	n := NewEmailNotifier()
	if err := n.Send(context.Background(), cfgJSON, msg); err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	captured.mu.Lock()
	mailFrom := captured.mailFrom
	rcptTo := append([]string(nil), captured.rcptTo...)
	rawData := captured.rawData
	captured.mu.Unlock()

	if mailFrom != "<alerts@monitor.example.com>" {
		t.Fatalf("MAIL FROM = %q, want %q", mailFrom, "<alerts@monitor.example.com>")
	}
	if len(rcptTo) != 2 || rcptTo[0] != "<admin@example.com>" || rcptTo[1] != "<oncall@example.com>" {
		t.Fatalf("RCPT TO = %v, want [<admin@example.com> <oncall@example.com>]", rcptTo)
	}

	headers, plainBody, htmlBody := parseMultipartEmail(t, rawData)

	// Verify RFC 2047 encoded Subject decodes cleanly and contains "[严重] ddrn0"
	rawSubject := headers.Get("Subject")
	if !strings.Contains(rawSubject, "=?utf-8?") && !strings.Contains(strings.ToLower(rawSubject), "=?utf-8?") {
		t.Fatalf("expected RFC 2047 UTF-8 encoded Subject, got %q", rawSubject)
	}
	dec := new(mime.WordDecoder)
	decodedSubject, err := dec.DecodeHeader(rawSubject)
	if err != nil {
		t.Fatalf("DecodeHeader(Subject): %v", err)
	}
	if !strings.Contains(decodedSubject, "[严重] ddrn0") {
		t.Fatalf("decoded Subject = %q, want to contain %q", decodedSubject, "[严重] ddrn0")
	}
	if !strings.Contains(decodedSubject, "1.65 TB / 1.95 TB") {
		t.Fatalf("decoded Subject = %q, missing title detail", decodedSubject)
	}

	// Verify From header is RFC 2047 UTF-8 encoded on the wire and decodes cleanly.
	rawFrom := headers.Get("From")
	if !strings.Contains(strings.ToLower(rawFrom), "=?utf-8?") {
		t.Fatalf("expected RFC 2047 UTF-8 encoded From header, got %q", rawFrom)
	}
	parsedFrom, err := mail.ParseAddress(rawFrom)
	if err != nil {
		t.Fatalf("ParseAddress(From): %v (raw=%q)", err, rawFrom)
	}
	if parsedFrom.Address != "alerts@monitor.example.com" || parsedFrom.Name != "服务器监控中心" {
		t.Fatalf("From parsed = %+v, want name=服务器监控中心 addr=alerts@monitor.example.com", parsedFrom)
	}

	// Verify both plain text and HTML parts exist and contain Shanghai time + dashboard link + metrics
	expectedShanghaiTime := "2026-12-30 20:34:56"
	for label, body := range map[string]string{"text/plain": plainBody, "text/html": htmlBody} {
		if body == "" {
			t.Fatalf("%s part is empty", label)
		}
		for _, want := range []string{
			"ddrn0",
			"RackNerd · New York",
			"85% (1.65 TB / 1.95 TB)",
			"80%",
			expectedShanghaiTime,
			"Asia/Shanghai",
			"https://monitor.example.com/servers/1",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s body missing %q\nbody:\n%s", label, want, body)
			}
		}
	}

	// Verify HTML part has inline-CSS card markup
	if !strings.Contains(htmlBody, "<table") || !strings.Contains(htmlBody, "style=") {
		t.Errorf("expected inline-CSS HTML card in text/html part:\n%s", htmlBody)
	}
}

func TestEmailNotifier_HTMLEscapesUntrustedFields(t *testing.T) {
	host, port, captured, cleanup := startMockSMTPServer(t, mockSMTPConfig{})
	defer cleanup()

	cfgJSON, _ := json.Marshal(EmailConfig{
		Host:        host,
		Port:        port,
		Encryption:  "none",
		FromAddress: "alerts@monitor.example.com",
		ToAddresses: []string{"admin@example.com"},
	})

	msg := AlertMessage{
		Severity:     "warning",
		Status:       "firing",
		RuleType:     "offline",
		ServerName:   `<script>alert("xss")</script>`,
		Title:        `Node <b>down</b>`,
		Summary:      `Payload <img src=x onerror=alert(1)>`,
		OccurredAt:   time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
		DashboardURL: `javascript:alert(1)`,
	}

	n := NewEmailNotifier()
	if err := n.Send(context.Background(), cfgJSON, msg); err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	captured.mu.Lock()
	rawData := captured.rawData
	captured.mu.Unlock()

	_, _, htmlBody := parseMultipartEmail(t, rawData)
	if strings.Contains(htmlBody, "<script>") || strings.Contains(htmlBody, "<img src=x") {
		t.Fatalf("HTML part failed to escape untrusted input:\n%s", htmlBody)
	}
	if !strings.Contains(htmlBody, "&lt;script&gt;") {
		t.Fatalf("expected escaped script tag in HTML part:\n%s", htmlBody)
	}
	if strings.Contains(htmlBody, `href="javascript:`) {
		t.Fatalf("HTML part allowed javascript: URL in href:\n%s", htmlBody)
	}
}

func TestEmailNotifier_STARTTLSAndImplicitTLSWithAuth(t *testing.T) {
	serverTLS, clientTLS := generateSelfSignedTLS(t)

	cases := []struct {
		name      string
		mode      string
		authMechs string
		timezone  string
		wantTime  string
		wantTZ    string
	}{
		{
			name:      "starttls_plain_default_shanghai",
			mode:      "starttls",
			authMechs: "PLAIN LOGIN",
			timezone:  "", // defaults to Asia/Shanghai
			wantTime:  "2026-12-30 16:00:00",
			wantTZ:    "Asia/Shanghai",
		},
		{
			name:      "tls_plain_custom_ny",
			mode:      "tls",
			authMechs: "PLAIN",
			timezone:  "America/New_York",
			wantTime:  "2026-12-30 03:00:00",
			wantTZ:    "America/New_York",
		},
		{
			name:      "starttls_login_only",
			mode:      "starttls",
			authMechs: "LOGIN",
			timezone:  "Asia/Shanghai",
			wantTime:  "2026-12-30 16:00:00",
			wantTZ:    "Asia/Shanghai",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockCfg := mockSMTPConfig{
				implicitTLS:    tc.mode == "tls",
				allowStartTLS:  tc.mode == "starttls",
				tlsConfig:      serverTLS,
				authMechanisms: tc.authMechs,
			}
			host, port, captured, cleanup := startMockSMTPServer(t, mockCfg)
			defer cleanup()

			cfgJSON, _ := json.Marshal(EmailConfig{
				Host:        host,
				Port:        port,
				Encryption:  tc.mode,
				Username:    "smtp-user",
				Password:    "my-top-secret-pass",
				FromAddress: "alerts@monitor.example.com",
				ToAddresses: []string{"ops@example.com"},
			})

			n := NewEmailNotifier()
			n.tlsConfig = clientTLS

			msg := AlertMessage{
				Severity:   "info",
				Status:     "resolved",
				RuleType:   "offline",
				ServerName: "tx-sh-01",
				Title:      "服务器已恢复在线",
				OccurredAt: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC),
				Timezone:   tc.timezone,
			}
			if err := n.Send(context.Background(), cfgJSON, msg); err != nil {
				t.Fatalf("Send (%s) failed: %v", tc.name, err)
			}

			captured.mu.Lock()
			usedTLS := captured.usedTLS
			usedStartTLS := captured.usedStartTLS
			authCmds := append([]string(nil), captured.authCommands...)
			rawData := captured.rawData
			captured.mu.Unlock()

			if !usedTLS {
				t.Fatalf("%s: expected TLS connection", tc.name)
			}
			if tc.mode == "starttls" && !usedStartTLS {
				t.Fatalf("%s: expected STARTTLS upgrade", tc.name)
			}
			if len(authCmds) == 0 {
				t.Fatalf("%s: expected SMTP AUTH command to be sent", tc.name)
			}
			if tc.authMechs == "LOGIN" && authCmds[0] != "AUTH LOGIN" {
				t.Fatalf("%s: expected AUTH LOGIN, got %v", tc.name, authCmds)
			}

			headers, plainBody, _ := parseMultipartEmail(t, rawData)
			dec := new(mime.WordDecoder)
			subj, _ := dec.DecodeHeader(headers.Get("Subject"))
			if !strings.Contains(subj, "[已恢复]") {
				t.Fatalf("resolved alert Subject = %q, expected [已恢复] prefix", subj)
			}
			if !strings.Contains(plainBody, tc.wantTime) || !strings.Contains(plainBody, tc.wantTZ) {
				t.Fatalf("expected timestamp %q (%s), got:\n%s", tc.wantTime, tc.wantTZ, plainBody)
			}
		})
	}
}

func TestEmailNotifier_STARTTLSMissingExtensionFailsSafely(t *testing.T) {
	host, port, captured, cleanup := startMockSMTPServer(t, mockSMTPConfig{
		allowStartTLS:  false,
		authMechanisms: "PLAIN",
	})
	defer cleanup()

	cfgJSON, _ := json.Marshal(EmailConfig{
		Host:        host,
		Port:        port,
		Encryption:  "starttls",
		Username:    "user@example.com",
		Password:    "NeverSendPlaintext!99",
		FromAddress: "alerts@monitor.example.com",
		ToAddresses: []string{"ops@example.com"},
	})

	n := NewEmailNotifier()
	err := n.Send(context.Background(), cfgJSON, AlertMessage{Title: "starttls-required"})
	if err == nil {
		t.Fatal("expected error when server does not advertise STARTTLS")
	}
	if !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected STARTTLS error, got: %v", err)
	}

	captured.mu.Lock()
	connected := captured.connected
	authCount := len(captured.authCommands)
	mailFrom := captured.mailFrom
	captured.mu.Unlock()

	if !connected {
		t.Fatal("expected test to reach mock SMTP server")
	}
	if authCount != 0 || mailFrom != "" {
		t.Fatalf("must not send AUTH or MAIL FROM when STARTTLS fails: auth=%d mailFrom=%q", authCount, mailFrom)
	}
}

func TestEmailNotifier_AuthErrorNeverLeaksPassword(t *testing.T) {
	secretPass := "UltraSecretSMTPPass!9876"
	user := "user@example.com"
	b64Token := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + secretPass))
	serverTLS, clientTLS := generateSelfSignedTLS(t)

	// Intentionally echo both raw password and base64 token in server's 535 reply to verify scrubbing.
	host, port, captured, cleanup := startMockSMTPServer(t, mockSMTPConfig{
		allowStartTLS:  true,
		tlsConfig:      serverTLS,
		authMechanisms: "PLAIN",
		authFailMsg:    "Auth failed pass=" + secretPass + " token=" + b64Token,
	})
	defer cleanup()

	cfgJSON, _ := json.Marshal(EmailConfig{
		Host:        host,
		Port:        port,
		Encryption:  "starttls",
		Username:    user,
		Password:    secretPass,
		FromAddress: "alerts@monitor.example.com",
		ToAddresses: []string{"ops@example.com"},
	})

	n := NewEmailNotifier()
	n.tlsConfig = clientTLS

	err := n.Send(context.Background(), cfgJSON, AlertMessage{
		Severity: "info",
		Status:   "firing",
		Title:    "test",
	})
	if err == nil {
		t.Fatal("expected auth failure error, got nil")
	}

	captured.mu.Lock()
	authCount := len(captured.authCommands)
	captured.mu.Unlock()
	if authCount == 0 {
		t.Fatalf("expected mock SMTP server to receive AUTH command, got err: %v", err)
	}
	if !strings.Contains(err.Error(), "smtp auth failed") {
		t.Fatalf("expected smtp auth failed error, got: %v", err)
	}
	if strings.Contains(err.Error(), secretPass) || strings.Contains(err.Error(), b64Token) {
		t.Fatalf("returned error leaked SMTP credentials: %v", err)
	}
}

func TestEmailNotifier_RespectsContextCancelAndDialTimeout(t *testing.T) {
	host, port, captured, cleanup := startMockSMTPServer(t, mockSMTPConfig{
		hangOnConnect: true,
	})
	defer cleanup()

	cfgJSON, _ := json.Marshal(EmailConfig{
		Host:        host,
		Port:        port,
		Encryption:  "none",
		FromAddress: "alerts@monitor.example.com",
		ToAddresses: []string{"ops@example.com"},
	})

	n := NewEmailNotifier()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := n.Send(ctx, cfgJSON, AlertMessage{Title: "timeout-check"})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error on hanging SMTP server")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Send did not respect context timeout promptly: took %v", elapsed)
	}

	captured.mu.Lock()
	connected := captured.connected
	captured.mu.Unlock()
	if !connected {
		t.Fatal("expected test to connect to hanging mock SMTP server")
	}
}

func TestBuildSubject_SeverityPrefixesAndNoDuplication(t *testing.T) {
	cases := []struct {
		name string
		msg  AlertMessage
		want string
	}{
		{
			name: "critical firing adds prefix and server",
			msg:  AlertMessage{Severity: "critical", Status: "firing", ServerName: "ddrn0", Title: "流量已达 85% (1.65 TB / 1.95 TB)"},
			want: "[严重] ddrn0 流量已达 85% (1.65 TB / 1.95 TB)",
		},
		{
			name: "emergency firing",
			msg:  AlertMessage{Severity: "emergency", Status: "firing", ServerName: "ddrn0", Title: "流量已达 95%"},
			want: "[紧急] ddrn0 流量已达 95%",
		},
		{
			name: "warning firing without duplicating server name",
			msg:  AlertMessage{Severity: "warning", Status: "firing", ServerName: "ddrn0", Title: "ddrn0 带宽飙升至 80 Mbps"},
			want: "[警告] ddrn0 带宽飙升至 80 Mbps",
		},
		{
			name: "resolved overrides severity prefix",
			msg:  AlertMessage{Severity: "critical", Status: "resolved", ServerName: "tx-sh-01", Title: "服务器已恢复在线"},
			want: "[已恢复] tx-sh-01 服务器已恢复在线",
		},
		{
			name: "strips header injection newlines",
			msg:  AlertMessage{Severity: "info", Status: "firing", ServerName: "node1\r\nBcc:evil@x.com", Title: "测试\n邮件"},
			want: "[信息] node1  Bcc:evil@x.com 测试 邮件",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildSubject(tc.msg)
			if got != tc.want {
				t.Fatalf("buildSubject() = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("buildSubject() contains newline: %q", got)
			}
		})
	}
}
