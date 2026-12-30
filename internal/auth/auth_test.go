package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/storage"
)

func openTestDB(t *testing.T) *storage.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth-test.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func TestSetupAdmin_FirstRunOnlyAndMinPasswordLen(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	mgr := NewManager(db, []byte("0123456789abcdef0123456789abcdef"), false)

	needs, err := mgr.NeedsSetup(ctx)
	if err != nil {
		t.Fatalf("NeedsSetup: %v", err)
	}
	if !needs {
		t.Fatal("expected NeedsSetup == true on empty db")
	}

	// Empty username should fail.
	if err := mgr.SetupAdmin(ctx, "   ", "strongpass123"); !errors.Is(err, ErrInvalidUsername) {
		t.Fatalf("expected ErrInvalidUsername for blank username, got %v", err)
	}

	// Pipe delimiter in username should fail.
	if err := mgr.SetupAdmin(ctx, "bad|user", "strongpass123"); !errors.Is(err, ErrInvalidUsername) {
		t.Fatalf("expected ErrInvalidUsername for pipe in username, got %v", err)
	}

	// Password shorter than 8 characters must fail.
	if err := mgr.SetupAdmin(ctx, "admin", "short7!"); !errors.Is(err, ErrPasswordTooShort) {
		t.Fatalf("expected ErrPasswordTooShort, got %v", err)
	}

	// Password longer than 72 bytes must fail.
	if err := mgr.SetupAdmin(ctx, "admin", strings.Repeat("a", 73)); !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("expected ErrPasswordTooLong, got %v", err)
	}

	// Still needs setup after failed attempts.
	needs, err = mgr.NeedsSetup(ctx)
	if err != nil || !needs {
		t.Fatalf("expected NeedsSetup == true after failed setup, got needs=%v err=%v", needs, err)
	}

	// Valid setup succeeds.
	if err := mgr.SetupAdmin(ctx, "admin", "SuperSecret123!"); err != nil {
		t.Fatalf("SetupAdmin valid: %v", err)
	}

	needs, err = mgr.NeedsSetup(ctx)
	if err != nil {
		t.Fatalf("NeedsSetup after setup: %v", err)
	}
	if needs {
		t.Fatal("expected NeedsSetup == false after SetupAdmin")
	}

	// Second SetupAdmin must fail with ErrAlreadySetup.
	if err := mgr.SetupAdmin(ctx, "admin2", "AnotherSecret123!"); !errors.Is(err, ErrAlreadySetup) {
		t.Fatalf("expected ErrAlreadySetup on second SetupAdmin, got %v", err)
	}

	// Verify stored password hash is bcrypt, not plaintext.
	user, err := db.GetUserByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	if user.PasswordHash == "SuperSecret123!" || !strings.HasPrefix(user.PasswordHash, "$2") {
		t.Fatalf("expected bcrypt hash in DB, got %q", user.PasswordHash)
	}
}

func TestSetupAdmin_ConcurrentOnlyOneSucceeds(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	mgr := NewManager(db, []byte("0123456789abcdef0123456789abcdef"), false)

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs <- mgr.SetupAdmin(ctx, "admin", "ValidPassword123!")
		}(i)
	}
	wg.Wait()
	close(errs)

	successes := 0
	alreadySetup := 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrAlreadySetup):
			alreadySetup++
		default:
			t.Fatalf("unexpected concurrent SetupAdmin error: %v", err)
		}
	}
	if successes != 1 || alreadySetup != workers-1 {
		t.Fatalf("expected 1 success and %d ErrAlreadySetup, got successes=%d alreadySetup=%d", workers-1, successes, alreadySetup)
	}
}

func TestAuthenticateAndSessionCookie_ValidAndTampered(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(db, []byte("super-secret-signing-key-32bytes!"), true)
	mgr.now = func() time.Time { return now }

	if err := mgr.SetupAdmin(ctx, "admin", "MyStrongPassword!9"); err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}

	// Wrong password fails.
	if _, err := mgr.Authenticate(ctx, "10.0.0.1", "admin", "WrongPassword"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for wrong password, got %v", err)
	}

	// Wrong username fails.
	if _, err := mgr.Authenticate(ctx, "10.0.0.1", "ghost", "MyStrongPassword!9"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for wrong username, got %v", err)
	}

	// Valid login succeeds and returns signed token.
	token, err := mgr.Authenticate(ctx, "10.0.0.1", "admin", "MyStrongPassword!9")
	if err != nil {
		t.Fatalf("Authenticate valid: %v", err)
	}
	if token == "" || !strings.Contains(token, ".") {
		t.Fatalf("expected dot-separated signed token, got %q", token)
	}

	// SetSessionCookie sets HttpOnly, SameSite=Lax, Secure, 7d expiry.
	rec := httptest.NewRecorder()
	mgr.SetSessionCookie(rec, token)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != SessionCookieName {
		t.Fatalf("cookie name = %q, want %q", c.Name, SessionCookieName)
	}
	if !c.HttpOnly {
		t.Fatal("expected HttpOnly cookie")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("SameSite = %v, want Lax", c.SameSite)
	}
	if !c.Secure {
		t.Fatal("expected Secure cookie when secureCookie=true")
	}
	if c.MaxAge != int((7 * 24 * time.Hour).Seconds()) {
		t.Fatalf("MaxAge = %d, want 7 days (%d)", c.MaxAge, int((7 * 24 * time.Hour).Seconds()))
	}

	// VerifyRequest accepts valid cookie.
	req := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	req.AddCookie(c)
	gotUser, ok := mgr.VerifyRequest(req)
	if !ok || gotUser != "admin" {
		t.Fatalf("VerifyRequest valid = (%q, %v), want (admin, true)", gotUser, ok)
	}

	// VerifyRequest rejects tampered payload.
	parts := strings.Split(token, ".")
	tamperedPayload := "YWRtaW4y" + "." + parts[1]
	reqTampered := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	reqTampered.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tamperedPayload})
	if u, ok := mgr.VerifyRequest(reqTampered); ok {
		t.Fatalf("expected tampered payload to be rejected, got user=%q", u)
	}

	// VerifyRequest rejects tampered signature.
	badSig := parts[1]
	if badSig[0] == 'A' {
		badSig = "B" + badSig[1:]
	} else {
		badSig = "A" + badSig[1:]
	}
	reqBadSig := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	reqBadSig.AddCookie(&http.Cookie{Name: SessionCookieName, Value: parts[0] + "." + badSig})
	if u, ok := mgr.VerifyRequest(reqBadSig); ok {
		t.Fatalf("expected tampered signature to be rejected, got user=%q", u)
	}

	// VerifyRequest rejects token signed by a different key.
	otherMgr := NewManager(db, []byte("different-signing-key-32-bytes!!"), true)
	otherMgr.now = func() time.Time { return now }
	if u, ok := otherMgr.VerifyRequest(req); ok {
		t.Fatalf("expected wrong-key token to be rejected, got user=%q", u)
	}

	// VerifyRequest rejects expired cookie after 7d.
	now = now.Add(7*24*time.Hour + time.Second)
	if u, ok := mgr.VerifyRequest(req); ok {
		t.Fatalf("expected expired cookie to be rejected, got user=%q", u)
	}

	// ClearSessionCookie expires the cookie.
	clearRec := httptest.NewRecorder()
	mgr.ClearSessionCookie(clearRec)
	cleared := clearRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Value != "" || !cleared[0].HttpOnly {
		t.Fatalf("ClearSessionCookie produced unexpected cookie: %+v", cleared)
	}

	// Verify Secure=false when manager is configured for HTTP dev mode.
	insecureMgr := NewManager(db, []byte("super-secret-signing-key-32bytes!"), false)
	recInsecure := httptest.NewRecorder()
	insecureMgr.SetSessionCookie(recInsecure, token)
	if insecureCookies := recInsecure.Result().Cookies(); len(insecureCookies) != 1 || insecureCookies[0].Secure {
		t.Fatalf("expected Secure=false cookie when secureCookie=false, got %+v", insecureCookies)
	}
}

func TestLoginRateLimiter_BlocksAfter5Failures(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(db, []byte("rate-limit-signing-key-32-bytes!"), false)
	mgr.now = func() time.Time { return now }

	if err := mgr.SetupAdmin(ctx, "admin", "CorrectPass123!"); err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}

	// 5 failed attempts from 1.2.3.4 (even with different ephemeral ports).
	ports := []string{"1.2.3.4:10001", "1.2.3.4:10002", "1.2.3.4", "1.2.3.4:10004", "::ffff:1.2.3.4"}
	for i, ip := range ports {
		_, err := mgr.Authenticate(ctx, ip, "admin", "BadPassword")
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d from %s: got err=%v, want ErrInvalidCredentials", i+1, ip, err)
		}
		now = now.Add(10 * time.Second)
	}

	// 6th attempt from 1.2.3.4 returns ErrRateLimited even with the CORRECT password!
	if _, err := mgr.Authenticate(ctx, "1.2.3.4:55555", "admin", "CorrectPass123!"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("6th attempt from 1.2.3.4: got err=%v, want ErrRateLimited", err)
	}

	// Different IP 5.6.7.8 is still allowed.
	tok, err := mgr.Authenticate(ctx, "5.6.7.8:44444", "admin", "CorrectPass123!")
	if err != nil || tok == "" {
		t.Fatalf("different IP 5.6.7.8 should be allowed, got tok=%q err=%v", tok, err)
	}

	// After the 5-minute sliding window elapses, 1.2.3.4 can log in again.
	now = now.Add(RateLimitWindow + time.Second)
	tok, err = mgr.Authenticate(ctx, "1.2.3.4", "admin", "CorrectPass123!")
	if err != nil || tok == "" {
		t.Fatalf("1.2.3.4 after window expiry should succeed, got tok=%q err=%v", tok, err)
	}
}

func TestRequireAuthMiddleware_Returns401WhenUnauthenticated(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	mgr := NewManager(db, []byte("middleware-signing-key-32-bytes!"), false)

	if err := mgr.SetupAdmin(ctx, "admin", "CorrectPass123!"); err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	token, err := mgr.Authenticate(ctx, "127.0.0.1", "admin", "CorrectPass123!")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}

	called := false
	var gotUser string
	protected := mgr.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		gotUser, _ = UsernameFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	// Unauthenticated request -> 401 and inner handler NOT called.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	protected.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec1.Code)
	}
	if called {
		t.Fatal("inner handler must not be called when unauthenticated")
	}

	// Tampered cookie -> 401 and inner handler NOT called.
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	reqBad.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "tampered.token"})
	protected.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("tampered cookie status = %d, want 401", recBad.Code)
	}
	if called {
		t.Fatal("inner handler must not be called with tampered cookie")
	}

	// Authenticated request -> 200 and username injected into context.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/servers", nil)
	req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	protected.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d, want 200", rec2.Code)
	}
	if !called || gotUser != "admin" {
		t.Fatalf("expected inner handler called with admin, got called=%v user=%q", called, gotUser)
	}
}
