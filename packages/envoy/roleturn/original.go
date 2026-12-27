package roleturn

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	takeoverFrameMark       = ":frame:"
	withdrawnFrameKeyPrefix = "withdrawn."
)

// OriginalSenderKey recovers a verified takeover key, then removes one role-forward
// prefix and one publish prefix, in that order. An empty key remains empty.
func OriginalSenderKey(item contracts.Envelope, msgID, role string) string {
	key := originalDedupeKey(item.DedupeKey, msgID, role)
	return strings.TrimPrefix(strings.TrimPrefix(key, contracts.RoleForwardDedupePrefix), bus.PublishDedupePrefix)
}

// OriginalEnvelope restores a verified takeover's original dedupe key without
// stripping prefixes or changing any other envelope field.
func OriginalEnvelope(item contracts.Envelope, msgID, role string) contracts.Envelope {
	item.DedupeKey = originalDedupeKey(item.DedupeKey, msgID, role)
	return item
}

func originalDedupeKey(dedupeKey, msgID, role string) string {
	key, seq, ok := TakeoverFrame(msgID, role)
	if !ok || !takeoverKeyIs(dedupeKey, key, seq) {
		return dedupeKey
	}
	return key
}

// TakeoverDedupeKey identifies a takeover copy by its original key and frame sequence.
// Dispatch publish keys use the non-minted publish.takeover. spelling.
func TakeoverDedupeKey(dedupeKey, source string, seq uint64) string {
	sum := sha256.Sum256([]byte(dedupeKey + takeoverFrameMark + strconv.FormatUint(seq, 10)))
	prefix := "agent.takeover."
	if strings.HasPrefix(dedupeKey, bus.PublishDedupePrefix) {
		prefix = bus.PublishDedupePrefix
		if source == "dispatch" {
			prefix += "takeover."
		}
	}
	return prefix + hex.EncodeToString(sum[:16])
}

// TakeoverFrame reads the original key and frame sequence from a role's takeover message ID.
func TakeoverFrame(msgID, role string) (key string, seq uint64, ok bool) {
	suffix := ":" + bus.KeptRoleSubject(role) + takeoverFrameMark
	at := strings.LastIndex(msgID, suffix)
	if at <= 0 {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(msgID[at+len(suffix):], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return msgID[:at], seq, true
}

// WithdrawnFrame reads the source frame sequence from a verified withdrawal mark's
// dedupe key and takeover message ID for role.
func WithdrawnFrame(dedupeKey, msgID, role string) (uint64, bool) {
	candidate, withdrawn := strings.CutPrefix(dedupeKey, withdrawnFrameKeyPrefix)
	if !withdrawn {
		return 0, false
	}
	key, seq, ok := TakeoverFrame(msgID, role)
	if !ok || !takeoverKeyIs(candidate, key, seq) {
		return 0, false
	}
	return seq, true
}

func takeoverKeyIs(candidate, frameKey string, seq uint64) bool {
	return candidate == TakeoverDedupeKey(frameKey, "", seq) || candidate == TakeoverDedupeKey(frameKey, "dispatch", seq)
}
