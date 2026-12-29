package nativeclient

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func mailJudge(session string, capabilities []string) func(native.SessionMailCopy) (*native.SessionRefuseReason, bool) {
	return func(c native.SessionMailCopy) (*native.SessionRefuseReason, bool) {
		refuse := func(kind string, silent bool) (*native.SessionRefuseReason, bool) {
			return &native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: kind}}, silent
		}
		if c.Fault != "" {
			return refuse(native.RefuseKindUnreadable, false)
		}
		if c.Kind != native.SessionMailCopyKindMessage && c.Kind != native.SessionMailCopyKindTooLarge {
			return refuse(native.RefuseKindNewerFormat, false)
		}
		var input *native.AgentInputRefusal
		if _, err := native.ReadOrigin("", c.OriginSubject, c.OriginProject, session); errors.As(err, &input) {
			return &native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.AgentInputRefused, Case: input.Case}}, true
		}
		envelope, err := listenerwire.DecodeEnvelope([]byte(c.Body))
		var newer *listenerwire.UnsupportedEnvelopeFormatError
		if errors.As(err, &newer) {
			return &native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindNewerFormat}, Format: uint64(newer.Format)}, false
		}
		if err != nil {
			return refuse(native.RefuseKindUnreadable, false)
		}
		_, _, dispatch := native.ParseDispatchAgentSubject(c.OriginSubject)
		if (strings.HasPrefix(c.OriginSubject, contracts.AgentTopicPrefix) || dispatch) && !mailModeAllowed(envelope.Payload, capabilities) {
			return refuse(native.RefuseKindHostRefused, true)
		}
		return nil, false
	}
}

func mailModeAllowed(payload string, capabilities []string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &top) != nil {
		return true
	}
	raw, has := top["delivery"]
	if !has {
		return true
	}
	unambiguous := func(fields map[string]json.RawMessage, exact string) bool {
		for key := range fields {
			if key != exact && strings.EqualFold(key, exact) {
				return false
			}
		}
		return true
	}
	var delivery map[string]json.RawMessage
	if !unambiguous(top, "delivery") || json.Unmarshal(raw, &delivery) != nil {
		return false
	}
	var mode string
	if !unambiguous(delivery, "mode") || json.Unmarshal(delivery["mode"], &mode) != nil {
		return false
	}
	return (mode == "aside" || mode == "btw" || mode == "steer") && slices.Contains(capabilities, mode)
}
