package native

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const SessionMarksBucket = "envoy_session_marks"
const SessionMarkKeyPrefix = "mark."

const sessionMarkGet = "$JS.API.DIRECT.GET.KV_" + SessionMarksBucket + ".$KV." + SessionMarksBucket + "." + SessionMarkKeyPrefix

type SessionMarkRequest func(context.Context, string, []byte) (*nats.Msg, error)

// ReadSessionMark requests one literal key. It needs neither a bucket handle nor a write grant.
func ReadSessionMark(ctx context.Context, request SessionMarkRequest, id string) ([]byte, error) {
	if !ValidNativeSessionID(id) {
		return nil, nil
	}
	msg, err := request(ctx, sessionMarkGet+id, nil)
	if err != nil {
		return nil, err
	}
	switch status := msg.Header.Get("Status"); status {
	case "404":
		return nil, nil
	case "":
		if operation := msg.Header.Get("KV-Operation"); operation == "" || operation == "PUT" {
			return msg.Data, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("session mark lookup returned status %s", status)
	}
}

// SessionMarkState is the part of a mark that can decide whether a session is suspended.
type SessionMarkState struct {
	Standing *struct{} `json:"standing"`
	Removing *struct{} `json:"removing"`
	Ended    *struct{} `json:"ended"`
	MarkedAt string    `json:"marked_at"`
}

func (record SessionMarkState) StandingTime() string {
	if record.Standing == nil || record.Ended != nil || record.Removing != nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, record.MarkedAt)
	if err != nil || at.IsZero() || !strings.HasSuffix(record.MarkedAt, "Z") || strings.Contains(record.MarkedAt, ",") {
		return ""
	}
	return record.MarkedAt
}

// ReadSessionSuspendedSince does not return the host or title. Obtain those through a roster
// request whose viewer is allowed to see the session.
func ReadSessionSuspendedSince(ctx context.Context, request SessionMarkRequest, id string) (string, error) {
	data, err := ReadSessionMark(ctx, request, id)
	if err != nil {
		return "", err
	}
	var record SessionMarkState
	if json.Unmarshal(data, &record) != nil {
		return "", nil
	}
	return record.StandingTime(), nil
}
