package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const SessionMarksBucket = "envoy_session_marks"
const SessionMarkKeyPrefix = "mark."

// SessionMark is the display and presence projection of the fan-out mark record.
type SessionMark struct {
	Standing   bool
	MarkedAt   string
	Host       string
	Title      string
	Visibility json.RawMessage
}

// DecodeSessionMark distinguishes an ended mark from a record whose state is unknown.
// A standing mark can keep a claim even if its source time cannot be displayed.
func DecodeSessionMark(data []byte) (SessionMark, error) {
	var wire struct {
		State      map[string]json.RawMessage `json:"state"`
		MarkedAt   string                     `json:"marked_at"`
		Host       string                     `json:"host"`
		Title      string                     `json:"title"`
		Visibility json.RawMessage            `json:"visibility"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || len(wire.State) != 1 {
		return SessionMark{}, errors.New("session mark has an unreadable state")
	}
	if data, ok := wire.State["standing"]; ok {
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil || fields == nil || len(fields) != 0 {
			return SessionMark{}, errors.New("session mark standing state must be an empty object")
		}
		return SessionMark{
			Standing: true, MarkedAt: standingTime(wire.MarkedAt), Host: wire.Host, Title: wire.Title, Visibility: wire.Visibility,
		}, nil
	}
	var ended struct {
		Case    string  `json:"case"`
		N       *uint64 `json:"n"`
		Applied *struct {
			StreamID string  `json:"stream_id"`
			Seq      *uint64 `json:"seq"`
		} `json:"applied"`
		At       string          `json:"at"`
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if json.Unmarshal(wire.State["ended"], &ended) != nil || ended.N == nil || ended.Applied == nil ||
		ended.Applied.StreamID == "" || ended.Applied.Seq == nil || ended.At == "" || len(ended.Snapshot) == 0 || bytes.Equal(ended.Snapshot, []byte("null")) {
		return SessionMark{}, errors.New("session mark has an unreadable end")
	}
	switch ended.Case {
	case "a", "b", "c", "m":
		return SessionMark{}, nil
	default:
		return SessionMark{}, errors.New("session mark has an unknown end case")
	}
}

func standingTime(value string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || at.IsZero() || !strings.HasSuffix(value, "Z") || strings.Contains(value, ",") {
		return ""
	}
	return value
}
