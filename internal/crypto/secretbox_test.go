package crypto

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateMasterKey_AutoCreates0600FileAndReuses(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "keys", "master.key")

	key1, err := LoadOrCreateMasterKey("", keyPath)
	if err != nil {
		t.Fatalf("first LoadOrCreateMasterKey failed: %v", err)
	}
	if len(key1) != 32 {
		t.Fatalf("expected 32-byte key, got %d", len(key1))
	}

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file failed: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Fatalf("expected key file mode 0600, got %04o", mode)
	}

	key2, err := LoadOrCreateMasterKey("", keyPath)
	if err != nil {
		t.Fatalf("second LoadOrCreateMasterKey failed: %v", err)
	}
	if !bytes.Equal(key1, key2) {
		t.Fatalf("expected reused key to match original key")
	}
}

func TestLoadOrCreateMasterKey_EnvTakesPrecedence(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")

	raw := bytes.Repeat([]byte{0x42}, 32)
	hexEnv := hex.EncodeToString(raw)

	got, err := LoadOrCreateMasterKey(hexEnv, keyPath)
	if err != nil {
		t.Fatalf("hex env LoadOrCreateMasterKey failed: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("decoded hex key mismatch")
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("expected key file not to be created when env var is set")
	}

	b64Env := base64.StdEncoding.EncodeToString(raw)
	gotB64, err := LoadOrCreateMasterKey(b64Env, keyPath)
	if err != nil {
		t.Fatalf("base64 env LoadOrCreateMasterKey failed: %v", err)
	}
	if !bytes.Equal(gotB64, raw) {
		t.Fatalf("decoded base64 key mismatch")
	}

	if _, err := LoadOrCreateMasterKey("not-valid-hex-or-base64", keyPath); err == nil {
		t.Fatalf("expected error for invalid env master key")
	}
	if _, err := LoadOrCreateMasterKey(hex.EncodeToString(raw[:16]), keyPath); err == nil {
		t.Fatalf("expected error for short 16-byte hex master key")
	}
}

func TestSecretBox_EncryptDecryptAndTamperReject(t *testing.T) {
	if _, err := NewSecretBox([]byte("short")); err == nil {
		t.Fatalf("expected error for non-32-byte key")
	}

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatalf("NewSecretBox failed: %v", err)
	}

	plaintext := []byte(`{"api_key":"secret-key","api_hash":"secret-hash"}`)
	enc1, err := box.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("first Encrypt failed: %v", err)
	}
	enc2, err := box.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("second Encrypt failed: %v", err)
	}
	if enc1 == enc2 {
		t.Fatalf("expected random nonce to produce distinct ciphertexts")
	}

	dec1, err := box.Decrypt(enc1)
	if err != nil {
		t.Fatalf("Decrypt enc1 failed: %v", err)
	}
	if !bytes.Equal(dec1, plaintext) {
		t.Fatalf("decrypted plaintext mismatch: got %q", dec1)
	}

	raw, err := base64.StdEncoding.DecodeString(enc1)
	if err != nil {
		t.Fatalf("decode ciphertext failed: %v", err)
	}
	raw[len(raw)-1] ^= 0x01
	tampered := base64.StdEncoding.EncodeToString(raw)
	if _, err := box.Decrypt(tampered); err == nil {
		t.Fatalf("expected Decrypt to reject tampered ciphertext")
	}

	if _, err := box.Decrypt("!!!invalid-base64!!!"); err == nil {
		t.Fatalf("expected Decrypt to reject invalid base64")
	}
	if _, err := box.Decrypt(base64.StdEncoding.EncodeToString([]byte("tiny"))); err == nil {
		t.Fatalf("expected Decrypt to reject truncated ciphertext")
	}
}

func TestMaskSecretAndIsMaskedOrEmpty(t *testing.T) {
	if got := MaskSecret("abcdef123456"); got != "ab********56" {
		t.Fatalf("MaskSecret(abcdef123456) = %q, want ab********56", got)
	}
	if got := MaskSecret(""); got != "" {
		t.Fatalf("MaskSecret(\"\") = %q, want \"\"", got)
	}
	if got := MaskSecret("abc"); got != "********" {
		t.Fatalf("MaskSecret(\"abc\") = %q, want \"********\"", got)
	}
	if got := MaskSecret("abcd"); got != "********" {
		t.Fatalf("MaskSecret(\"abcd\") = %q, want \"********\"", got)
	}

	trueCases := []string{"", "   ", "********", "****", "ab********56"}
	for _, tc := range trueCases {
		if !IsMaskedOrEmpty(tc) {
			t.Fatalf("IsMaskedOrEmpty(%q) = false, want true", tc)
		}
	}

	falseCases := []string{"real-secret-value", "abcdef123456", "a*b", "secret********"}
	for _, tc := range falseCases {
		if IsMaskedOrEmpty(tc) {
			t.Fatalf("IsMaskedOrEmpty(%q) = true, want false", tc)
		}
	}
}
