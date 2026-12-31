package nativeclient

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type mailFault struct {
	reason native.SessionRefuseReason
	format float64
	silent bool
	isMode bool
}

func wireFormat(format float64) uint64 {
	if format < 1 || format > native.JSONSequenceMax || format != math.Trunc(format) {
		return 0
	}
	return uint64(format)
}

func mailJudge(session string, capabilities []string) func(native.SessionMailCopy) *mailFault {
	return func(c native.SessionMailCopy) *mailFault {
		refuse := func(kind string, silent bool) *mailFault {
			return &mailFault{reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: kind}}, silent: silent}
		}
		if c.Fault != "" {
			return refuse(native.RefuseKindUnreadable, false)
		}
		if c.Kind != native.SessionMailCopyKindMessage && c.Kind != native.SessionMailCopyKindTooLarge {
			return refuse(native.RefuseKindNewerFormat, false)
		}
		var input *native.AgentInputRefusal
		if _, err := native.ReadOrigin("", c.OriginSubject, c.OriginProject, session); errors.As(err, &input) {
			fault := refuse(native.AgentInputRefused, true)
			fault.reason.Case = input.Case
			return fault
		}
		envelope, err := listenerwire.DecodeEnvelope([]byte(c.Body))
		var newer *listenerwire.UnsupportedEnvelopeFormatError
		if errors.As(err, &newer) {
			fault := refuse(native.RefuseKindNewerFormat, false)
			fault.format, fault.reason.Format = newer.Format, wireFormat(newer.Format)
			return fault
		}
		if err != nil {
			return refuse(native.RefuseKindUnreadable, false)
		}
		_, _, dispatch := native.ParseDispatchAgentSubject(c.OriginSubject)
		if (strings.HasPrefix(c.OriginSubject, contracts.AgentTopicPrefix) || dispatch) && !mailModeAllowed(envelope.Payload, capabilities) {
			fault := refuse(native.RefuseKindHostRefused, true)
			fault.isMode = true
			return fault
		}
		return nil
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
