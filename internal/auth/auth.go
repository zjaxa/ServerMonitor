package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/jay/servermonitor/internal/storage"
)

const (
	// SessionCookieName is the HTTP cookie name carrying the signed admin session token.
	SessionCookieName = "sm_session"
	// SessionTTL is the lifetime of an authenticated admin session cookie.
	SessionTTL = 7 * 24 * time.Hour
	// MinPasswordLength is the minimum required admin password length in characters.
	MinPasswordLength = 8
	// MaxPasswordLength matches bcrypt's 72-byte input ceiling.
	MaxPasswordLength = 72
	// MaxLoginFailures is the maximum failed login attempts allowed per IP within RateLimitWindow.
	MaxLoginFailures = 5
	// RateLimitWindow is the sliding window duration for login brute-force protection.
	RateLimitWindow = 5 * time.Minute
)

var (
	// ErrAlreadySetup is returned by SetupAdmin when an admin account already exists.
	ErrAlreadySetup = errors.New("admin account is already configured")
	// ErrInvalidCredentials is returned when username or password verification fails.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrRateLimited is returned when an IP exceeds MaxLoginFailures within RateLimitWindow.
	ErrRateLimited = errors.New("too many failed login attempts, please try again later")
	// ErrInvalidUsername is returned when an admin username is empty or contains disallowed characters.
	ErrInvalidUsername = errors.New("invalid username")
	// ErrPasswordTooShort is returned when a password has fewer than MinPasswordLength characters.
	ErrPasswordTooShort = errors.New("password must be at least 8 characters")
	// ErrPasswordTooLong is returned when a password exceeds bcrypt's 72-byte limit.
	ErrPasswordTooLong = errors.New("password must be at most 72 bytes")
)

type contextKeyUsername struct{}

var (
	dummyHashOnce sync.Once
	dummyHash     []byte
)

func getDummyBcryptHash() []byte {
	dummyHashOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte("servermonitor-timing-dummy-secret"), bcrypt.DefaultCost)
		if err == nil {
			dummyHash = h
		}
	})
	return dummyHash
}

// Manager coordinates single-admin setup, credential verification, signed session
// cookies, and per-IP login rate limiting.
type Manager struct {
	db           *storage.DB
	signingKey   []byte
	secureCookie bool
	now          func() time.Time
	setupMu      sync.Mutex
	limiter      *ipRateLimiter
}

// NewManager creates an auth Manager backed by db with an HMAC-SHA256 key derived
// from signingKey and cookie Secure flag controlled by secureCookie.
func NewManager(db *storage.DB, signingKey []byte, secureCookie bool) *Manager {
	mac := hmac.New(sha256.New, signingKey)
	_, _ = mac.Write([]byte("servermonitor:auth:session-cookie:v1"))
	derivedKey := mac.Sum(nil)

	return &Manager{
		db:           db,
		signingKey:   derivedKey,
		secureCookie: secureCookie,
		now:          time.Now,
		limiter:      newIPRateLimiter(MaxLoginFailures, RateLimitWindow),
	}
}

// NeedsSetup returns true when no administrator account exists yet.
func (m *Manager) NeedsSetup(ctx context.Context) (bool, error) {
	count, err := m.db.CountUsers(ctx)
	if err != nil {
		return false, fmt.Errorf("count users: %w", err)
	}
	return count == 0, nil
}

// SetupAdmin creates the single administrator account on first run.
// It returns ErrAlreadySetup if a user already exists, ErrInvalidUsername for
// invalid usernames, and ErrPasswordTooShort/ErrPasswordTooLong for invalid passwords.
func (m *Manager) SetupAdmin(ctx context.Context, username, password string) error {
	m.setupMu.Lock()
	defer m.setupMu.Unlock()

	count, err := m.db.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if count > 0 {
		return ErrAlreadySetup
	}

	cleanUser, err := validateUsername(username)
	if err != nil {
		return err
	}
	if err := validatePassword(password); err != nil {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return ErrPasswordTooLong
		}
		return errors.New("failed to hash password")
	}

	if _, err := m.db.CreateUser(ctx, cleanUser, string(hash)); err != nil {
		// Re-check count in case another process/handle completed setup concurrently.
		if c, cerr := m.db.CountUsers(ctx); cerr == nil && c > 0 {
			return ErrAlreadySetup
		}
		return fmt.Errorf("create admin user: %w", err)
	}
	return nil
}

// Authenticate validates admin credentials and returns a signed stateless session token.
// After 5 failed attempts from the same normalized IP within 5 minutes, Authenticate
// returns ErrRateLimited even if the credentials would otherwise be valid.
func (m *Manager) Authenticate(ctx context.Context, remoteIP, username, password string) (string, error) {
	ip := normalizeClientIP(remoteIP)
	now := m.now().UTC()

	if !m.limiter.allow(ip, now) {
		return "", ErrRateLimited
	}

	cleanUser := strings.TrimSpace(username)
	if cleanUser == "" || password == "" {
		m.limiter.recordFailure(ip, now)
		return "", ErrInvalidCredentials
	}

	user, err := m.db.GetUserByUsername(ctx, cleanUser)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Match bcrypt work to reduce username-enumeration timing differences.
			if h := getDummyBcryptHash(); len(h) > 0 {
				_ = bcrypt.CompareHashAndPassword(h, []byte(password))
			}
			m.limiter.recordFailure(ip, now)
			return "", ErrInvalidCredentials
		}
		return "", fmt.Errorf("lookup user: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		m.limiter.recordFailure(ip, now)
		return "", ErrInvalidCredentials
	}

	m.limiter.reset(ip)
	return m.signSessionToken(user.Username, now.Add(SessionTTL)), nil
}

// SetSessionCookie attaches an HttpOnly, SameSite=Lax signed session cookie with 7-day expiry.
func (m *Manager) SetSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  m.now().UTC().Add(SessionTTL),
		MaxAge:   int(SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   m.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires and clears the admin session cookie.
func (m *Manager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   m.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// VerifyRequest extracts and verifies the signed session cookie on r.
func (m *Manager) VerifyRequest(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return m.verifySessionToken(cookie.Value)
}

// RequireAuth is HTTP middleware that rejects unauthenticated requests with 401
// and injects the authenticated username into the request context.
func (m *Manager) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, ok := m.VerifyRequest(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		ctx := context.WithValue(r.Context(), contextKeyUsername{}, username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// UsernameFromContext retrieves the authenticated username attached by RequireAuth.
func UsernameFromContext(ctx context.Context) (string, bool) {
	u, ok := ctx.Value(contextKeyUsername{}).(string)
	return u, ok && u != ""
}

func (m *Manager) signSessionToken(username string, exp time.Time) string {
	payload := username + "|" + strconv.FormatInt(exp.UTC().Unix(), 10)
	encodedPayload := base64.RawURLEncoding.EncodeToString([]byte(payload))
	sig := m.computeHMAC(encodedPayload)
	encodedSig := base64.RawURLEncoding.EncodeToString(sig)
	return encodedPayload + "." + encodedSig
}

func (m *Manager) verifySessionToken(token string) (string, bool) {
	encodedPayload, encodedSig, ok := strings.Cut(token, ".")
	if !ok || encodedPayload == "" || encodedSig == "" || strings.Contains(encodedSig, ".") {
		return "", false
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(encodedSig)
	if err != nil {
		return "", false
	}
	expectedSig := m.computeHMAC(encodedPayload)
	if !hmac.Equal(gotSig, expectedSig) {
		return "", false
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(encodedPayload)
	if err != nil {
		return "", false
	}
	payloadStr := string(rawPayload)
	sep := strings.LastIndexByte(payloadStr, '|')
	if sep <= 0 || sep == len(payloadStr)-1 {
		return "", false
	}

	username := payloadStr[:sep]
	expUnix, err := strconv.ParseInt(payloadStr[sep+1:], 10, 64)
	if err != nil {
		return "", false
	}
	if m.now().UTC().Unix() >= expUnix {
		return "", false
	}
	return username, true
}

func (m *Manager) computeHMAC(encodedPayload string) []byte {
	mac := hmac.New(sha256.New, m.signingKey)
	_, _ = mac.Write([]byte(encodedPayload))
	return mac.Sum(nil)
}

func validateUsername(username string) (string, error) {
	clean := strings.TrimSpace(username)
	if clean == "" || len(clean) > 64 {
		return "", ErrInvalidUsername
	}
	for _, r := range clean {
		if r == '|' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", ErrInvalidUsername
		}
	}
	return clean, nil
}

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	if len(password) > MaxPasswordLength {
		return ErrPasswordTooLong
	}
	return nil
}

func normalizeClientIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "unknown"
	}
	if first, _, ok := strings.Cut(s, ","); ok {
		s = strings.TrimSpace(first)
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().String()
	}
	return strings.ToLower(s)
}

type ipRateLimiter struct {
	mu       sync.Mutex
	maxFails int
	window   time.Duration
	attempts map[string][]time.Time
}

func newIPRateLimiter(maxFails int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{
		maxFails: maxFails,
		window:   window,
		attempts: make(map[string][]time.Time),
	}
}

func (l *ipRateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	active := l.pruneLocked(ip, now)
	return len(active) < l.maxFails
}

func (l *ipRateLimiter) recordFailure(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	active := l.pruneLocked(ip, now)
	l.attempts[ip] = append(active, now)

	// Opportunistically evict expired keys if map grows large under distributed probing.
	if len(l.attempts) > 1024 {
		cutoff := now.Add(-l.window)
		for k, times := range l.attempts {
			if len(times) == 0 || !times[len(times)-1].After(cutoff) {
				delete(l.attempts, k)
			}
		}
	}
}

func (l *ipRateLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, ip)
}

func (l *ipRateLimiter) pruneLocked(ip string, now time.Time) []time.Time {
	times := l.attempts[ip]
	if len(times) == 0 {
		return nil
	}
	cutoff := now.Add(-l.window)
	idx := 0
	for idx < len(times) && !times[idx].After(cutoff) {
		idx++
	}
	if idx == len(times) {
		delete(l.attempts, ip)
		return nil
	}
	if idx > 0 {
		active := append([]time.Time(nil), times[idx:]...)
		l.attempts[ip] = active
		return active
	}
	return times
}
