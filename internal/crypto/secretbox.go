package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	keySize        = 32
	nonceSize      = 12
	MaskedSentinel = "********"
)

// LoadOrCreateMasterKey loads a 32-byte AES-256 master key from envValue (64-char hex or base64)
// when non-empty. Otherwise it reads keyFilePath, or generates and persists a new random 32-byte
// key with mode 0600 if the file does not exist.
func LoadOrCreateMasterKey(envValue, keyFilePath string) ([]byte, error) {
	if trimmed := strings.TrimSpace(envValue); trimmed != "" {
		return parseMasterKey(trimmed)
	}
	if strings.TrimSpace(keyFilePath) == "" {
		return nil, errors.New("crypto: master key file path is empty")
	}

	data, err := os.ReadFile(keyFilePath)
	if err == nil {
		key, parseErr := decodeKeyFile(data)
		if parseErr != nil {
			return nil, fmt.Errorf("crypto: invalid key file %q: %w", keyFilePath, parseErr)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("crypto: read key file %q: %w", keyFilePath, err)
	}

	key := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("crypto: generate master key: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(keyFilePath), 0700); err != nil {
		return nil, fmt.Errorf("crypto: create key directory: %w", err)
	}

	encoded := []byte(hex.EncodeToString(key) + "\n")
	if err := writeFileExclusive0600(keyFilePath, encoded); err != nil {
		return nil, err
	}
	return key, nil
}

func writeFileExclusive0600(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("crypto: create key file %q: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("crypto: write key file %q: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("crypto: close key file %q: %w", path, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("crypto: chmod key file %q: %w", path, err)
	}
	return nil
}

func decodeKeyFile(data []byte) ([]byte, error) {
	if len(data) == keySize {
		return append([]byte(nil), data...), nil
	}
	return parseMasterKey(strings.TrimSpace(string(data)))
}

func parseMasterKey(s string) ([]byte, error) {
	if len(s) == keySize*2 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == keySize {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == keySize {
			return b, nil
		}
	}
	return nil, errors.New("crypto: master key must be 64-char hex or base64 decoding to 32 bytes")
}

// SecretBox performs authenticated AES-256-GCM encryption and decryption.
type SecretBox struct {
	aead cipher.AEAD
}

// NewSecretBox constructs a SecretBox using a 32-byte AES-256 key.
func NewSecretBox(key []byte) (*SecretBox, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("crypto: expected %d-byte key, got %d", keySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: init AES cipher: %w", err)
	}
	aead, err := cipher.NewGCMWithNonceSize(block, nonceSize)
	if err != nil {
		return nil, fmt.Errorf("crypto: init GCM: %w", err)
	}
	return &SecretBox{aead: aead}, nil
}

// Encrypt encrypts plaintext with a fresh random 12-byte nonce and returns standard base64(nonce||ciphertext).
func (b *SecretBox) Encrypt(plain []byte) (string, error) {
	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("crypto: generate nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, plain, nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt decodes a base64(nonce||ciphertext) string and authenticates/decrypts it.
func (b *SecretBox) Decrypt(encoded string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("crypto: decode ciphertext: %w", err)
	}
	if len(raw) < nonceSize+b.aead.Overhead() {
		return nil, errors.New("crypto: ciphertext too short")
	}
	nonce := raw[:nonceSize]
	ciphertext := raw[nonceSize:]
	plain, err := b.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("crypto: decrypt failed: %w", err)
	}
	return plain, nil
}

// MaskSecret returns a redacted display version of s safe for API responses.
func MaskSecret(s string) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= 4 {
		return MaskedSentinel
	}
	return string(runes[:2]) + MaskedSentinel + string(runes[len(runes)-2:])
}

// IsMaskedOrEmpty reports whether s is empty, whitespace-only, all asterisks,
// equals MaskedSentinel, or matches the shape returned by MaskSecret.
func IsMaskedOrEmpty(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || trimmed == MaskedSentinel {
		return true
	}
	allStars := true
	for _, r := range trimmed {
		if r != '*' {
			allStars = false
			break
		}
	}
	if allStars {
		return true
	}
	runes := []rune(trimmed)
	return len(runes) == 12 && string(runes[2:10]) == MaskedSentinel
}
