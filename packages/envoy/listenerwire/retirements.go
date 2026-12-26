package listenerwire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type retirementField[T any] struct {
	json  string
	text  func(*T) *string
	at    func(*T) *time.Time
	build func(*T) *LegacyRelayRetirementBuild
}

func retirementError(format string, args ...any) error {
	return fmt.Errorf("listenerwire: legacy relay retirement: "+format, args...)
}

func retirementText(text string) bool {
	return text != "" && len(text) <= LegacyRelayRetirementMaxBytes && utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}

func retirementTime(text string) (time.Time, bool) {
	instant, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || instant.IsZero() || instant.UTC().Format(time.RFC3339Nano) != text {
		return time.Time{}, false
	}
	return instant.UTC(), true
}

func appendRetirementFields[T any](dst []byte, record *T, fields []retirementField[T], first bool) ([]byte, error) {
	for _, field := range fields {
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = native.AppendJSONString(dst, field.json)
		dst = append(dst, ':')
		switch {
		case field.text != nil:
			text := *field.text(record)
			if !retirementText(text) {
				return nil, retirementError("%s is not nonempty UTF-8 text without control characters", field.json)
			}
			dst = native.AppendJSONString(dst, text)
		case field.at != nil:
			text := field.at(record).UTC().Format(time.RFC3339Nano)
			if _, ok := retirementTime(text); !ok {
				return nil, retirementError("%s is not a canonical RFC 3339 time in UTC", field.json)
			}
			dst = native.AppendJSONString(dst, text)
		case field.build != nil:
			dst = append(dst, '{')
			var err error
			dst, err = appendRetirementFields(dst, field.build(record), retirementBuildFields[:], true)
			if err != nil {
				return nil, err
			}
			dst = append(dst, '}')
		}
	}
	return dst, nil
}

// EncodeLegacyRelayRetirementRecord writes the supported compact layout without cutting or
// replacing a field. It writes instants in UTC and refuses invalid fields, reversed times or an
// encoding longer than LegacyRelayRetirementMaxBytes, including JSON syntax and escapes.
func EncodeLegacyRelayRetirementRecord(record LegacyRelayRetirementRecord) ([]byte, error) {
	if record.WaitEndedAt.UTC().Before(record.LastRestartAt.UTC()) {
		return nil, retirementError("wait_ended_at precedes last_restart_at")
	}
	raw := make([]byte, 0, LegacyRelayRetirementMaxBytes)
	raw = append(raw, `{"v":`...)
	raw = strconv.AppendInt(raw, legacyRelayRetirementVersion, 10)
	raw, err := appendRetirementFields(raw, &record, retirementRecordFields[:], false)
	if err != nil {
		return nil, err
	}
	raw = append(raw, '}')
	if len(raw) > LegacyRelayRetirementMaxBytes {
		return nil, retirementError("an encoding of %d bytes, past %d", len(raw), LegacyRelayRetirementMaxBytes)
	}
	return raw, nil
}

func readRetirementFields[T any](raw []byte, out *T, fields []retirementField[T], versioned bool) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return retirementError("not a JSON object")
	}
	if versioned {
		version, ok := native.WholeNumber(members["v"], legacyRelayRetirementVersion)
		if !ok || version != legacyRelayRetirementVersion {
			return retirementError("unsupported or missing version")
		}
		delete(members, "v")
	}
	for _, field := range fields {
		value, ok := members[field.json]
		if !ok {
			return retirementError("missing field %s", field.json)
		}
		delete(members, field.json)
		switch {
		case field.text != nil:
			var text string
			if json.Unmarshal(value, &text) != nil || !retirementText(text) {
				return retirementError("%s is not nonempty UTF-8 text without control characters", field.json)
			}
			*field.text(out) = text
		case field.at != nil:
			var text string
			if json.Unmarshal(value, &text) != nil {
				return retirementError("%s is not a time string", field.json)
			}
			instant, ok := retirementTime(text)
			if !ok {
				return retirementError("%s is not a canonical RFC 3339 time in UTC", field.json)
			}
			*field.at(out) = instant
		case field.build != nil:
			if err := readRetirementFields(value, field.build(out), retirementBuildFields[:], false); err != nil {
				return err
			}
		}
	}
	if len(members) != 0 {
		return retirementError("unknown field")
	}
	return nil
}

// DecodeLegacyRelayRetirementRecord reads one supported complete record and returns the zero
// record on every error. It refuses duplicate and unknown members, invalid fields, reversed
// times and raw encodings longer than LegacyRelayRetirementMaxBytes, including whitespace.
func DecodeLegacyRelayRetirementRecord(raw []byte) (LegacyRelayRetirementRecord, error) {
	var record LegacyRelayRetirementRecord
	if len(raw) > LegacyRelayRetirementMaxBytes {
		return record, retirementError("an encoding of %d bytes, past %d", len(raw), LegacyRelayRetirementMaxBytes)
	}
	if err := native.CheckJSONMembers(raw); err != nil {
		return record, retirementError("%v", err)
	}
	if err := readRetirementFields(raw, &record, retirementRecordFields[:], true); err != nil {
		return LegacyRelayRetirementRecord{}, err
	}
	if record.WaitEndedAt.Before(record.LastRestartAt) {
		return LegacyRelayRetirementRecord{}, retirementError("wait_ended_at precedes last_restart_at")
	}
	return record, nil
}

// LegacyRelayRetirementDirectGetSubject is the sole subject-form direct get of the fixed legacy
// relay retirement key, with no stream or key option.
func LegacyRelayRetirementDirectGetSubject() string {
	return "$JS.API.DIRECT.GET." + LegacyRelayRetirementStream + ".$KV." + LegacyRelayRetirementBucket + "." + LegacyRelayRetirementKey
}
