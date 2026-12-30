package tencent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	tc3Algorithm   = "TC3-HMAC-SHA256"
	tc3ContentType = "application/json; charset=utf-8"
	tc3SignedHdrs  = "content-type;host;x-tc-action"
)

// SignTC3 computes Tencent Cloud API v3 TC3-HMAC-SHA256 signature headers for a JSON POST request.
func SignTC3(secretID, secretKey, service, host, action, version, region string, payload []byte, ts time.Time) http.Header {
	utc := ts.UTC()
	timestamp := strconv.FormatInt(utc.Unix(), 10)
	date := utc.Format("2006-01-02")

	hostClean := strings.TrimSpace(host)
	actionClean := strings.TrimSpace(action)

	// Step 1: Canonical request.
	canonicalHeaders := fmt.Sprintf(
		"content-type:%s\nhost:%s\nx-tc-action:%s\n",
		tc3ContentType,
		strings.ToLower(hostClean),
		strings.ToLower(actionClean),
	)
	hashedPayload := sha256Hex(payload)
	canonicalRequest := fmt.Sprintf(
		"POST\n/\n\n%s\n%s\n%s",
		canonicalHeaders,
		tc3SignedHdrs,
		hashedPayload,
	)

	// Step 2: String to sign.
	credentialScope := fmt.Sprintf("%s/%s/tc3_request", date, service)
	hashedCanonicalRequest := sha256Hex([]byte(canonicalRequest))
	stringToSign := fmt.Sprintf(
		"%s\n%s\n%s\n%s",
		tc3Algorithm,
		timestamp,
		credentialScope,
		hashedCanonicalRequest,
	)

	// Step 3: Derived signing key and signature.
	secretDate := hmacSHA256([]byte("TC3"+secretKey), date)
	secretService := hmacSHA256(secretDate, service)
	secretSigning := hmacSHA256(secretService, "tc3_request")
	signature := hex.EncodeToString(hmacSHA256(secretSigning, stringToSign))

	// Step 4: Authorization header and standard X-TC-* headers.
	authorization := fmt.Sprintf(
		"%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		tc3Algorithm,
		secretID,
		credentialScope,
		tc3SignedHdrs,
		signature,
	)

	hdr := make(http.Header)
	hdr.Set("Authorization", authorization)
	hdr.Set("Content-Type", tc3ContentType)
	hdr.Set("Host", hostClean)
	hdr.Set("X-TC-Action", actionClean)
	hdr.Set("X-TC-Version", version)
	hdr.Set("X-TC-Timestamp", timestamp)
	if region != "" {
		hdr.Set("X-TC-Region", region)
	}
	return hdr
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
