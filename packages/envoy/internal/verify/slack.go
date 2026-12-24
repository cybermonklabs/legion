package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

func Slack(secret string, body []byte, timestamp string, signature string, now time.Time) bool {
	if secret == "" || !strings.HasPrefix(signature, "v0=") || timestamp == "" {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if delta := now.Unix() - ts; delta > 300 || delta < -300 {
		return false
	}
	return hmac.Equal([]byte(SlackSignature(secret, timestamp, body)), []byte(signature))
}

func SlackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}
