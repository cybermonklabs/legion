package native

import (
	"fmt"
	"time"
)

// The verbs of the two calls by which a Legion daemon asks the read service about a session.
const (
	DaemonSessionReadVerb = "session_state"
	DaemonSessionStopVerb = "session_stop"
)

// DaemonSessionNotHere answers both calls for a session that the read service does not serve, and for one that the rule
// for private projects hides from the daemon. The two are one word, so that the answer tells of no private session.
const DaemonSessionNotHere = "not_here"

// DaemonSessionHere stands beside what the read service holds of a session that it serves.
const DaemonSessionHere = "here"

// What a stop can come to beside DaemonSessionNotHere.
const (
	DaemonStopStopped = "stopped"
	DaemonStopAbsent  = "absent"
	DaemonStopKept    = "kept"
)

// Why DaemonStopKept left the record of the process.
const (
	DaemonStopNewerWrite      = "newer_write"
	DaemonStopRegisteredAfter = "registered_after"
	DaemonStopOtherInstance   = "other_instance"
)

var (
	daemonStopStatuses = []string{DaemonStopStopped, DaemonStopAbsent, DaemonStopKept, DaemonSessionNotHere}
	daemonStopReasons  = []string{DaemonStopNewerWrite, DaemonStopRegisteredAfter, DaemonStopOtherInstance}
)

// DaemonSessionReadRequest asks which processes of Session the read service knows.
type DaemonSessionReadRequest struct {
	RequestID string
	Session   string
}

// DaemonSessionState is the answer to a read. Entries are the session's processes, and stand beside DaemonSessionHere
// alone. Without AbsenceKnown, neither a missing process nor one that is Gone says that the session is away: the read
// service was away itself.
type DaemonSessionState struct {
	Status       string
	AbsenceKnown bool
	Entries      []DaemonSessionEntry
}

// DaemonSessionEntry is what the read service holds of one process. ClientInstanceID is empty for a process without one.
// StoredAt is exact to the millisecond. Gone means that the process has been silent for longer than a session may be.
type DaemonSessionEntry struct {
	ClientInstanceID string
	Revision         uint64
	StoredAt         time.Time
	Gone             bool
}

// DaemonSessionStopRequest asks for the end of the one process that ClientInstanceID names, which is empty for a process
// without one. Revision is that of its entry, and EndedAt is when the process really ended: a record that was stored
// later is kept.
type DaemonSessionStopRequest struct {
	RequestID        string
	Session          string
	ClientInstanceID string
	Revision         uint64
	EndedAt          time.Time
}

// DaemonSessionStop is the answer to a stop. Reason stands beside DaemonStopKept alone.
type DaemonSessionStop struct {
	Status string
	Reason string
}

// DaemonSessionSubject is the subject on which the daemon of the project token asks the read service by verb.
func DaemonSessionSubject(verb, token string) (string, error) {
	if verb != DaemonSessionReadVerb && verb != DaemonSessionStopVerb {
		return "", fmt.Errorf("native: %q is no call of a daemon about a session", verb)
	}
	token, err := legionToken(token)
	if err != nil {
		return "", err
	}
	return CatchupPrefix + verb + ".daemon." + token, nil
}

// DaemonSessionReplyPrefix is the prefix below which the daemon of the project token takes the answers to these calls:
// each comes on the prefix, a dot and the request's id, whatever reply address the request names. The daemon still names
// that address as the reply, since the server tells it there that no service listens.
func DaemonSessionReplyPrefix(token string) (string, error) {
	prefix, err := DaemonReplyPrefix(token)
	if err != nil {
		return "", err
	}
	return prefix + "." + CatchupReplyToken, nil
}

// DecodeDaemonSessionReadRequest keeps the request's id beside an error.
func DecodeDaemonSessionReadRequest(raw []byte) (DaemonSessionReadRequest, error) {
	r := readRecord("daemon session read request", raw, 0)
	c := DaemonSessionReadRequest{RequestID: r.requestID(), Session: r.session("session")}
	if err := r.failed(); err != nil {
		return DaemonSessionReadRequest{RequestID: c.RequestID}, err
	}
	return c, nil
}

// EncodeDaemonSessionReadRequest is the text of c.
func EncodeDaemonSessionReadRequest(c DaemonSessionReadRequest) ([]byte, error) {
	return checked(newMarkObject().text("request_id", c.RequestID).text("session", c.Session).bytes(), DecodeDaemonSessionReadRequest)
}

// DecodeDaemonSessionStopRequest keeps the request's id beside an error.
func DecodeDaemonSessionStopRequest(raw []byte) (DaemonSessionStopRequest, error) {
	r := readRecord("daemon session stop request", raw, 0)
	c := DaemonSessionStopRequest{RequestID: r.requestID(), Session: r.session("session"), ClientInstanceID: r.anyText("client_instance_id")}
	c.Revision, c.EndedAt = r.integerWithin("revision", 1, JSONSequenceMax), r.milliseconds("ended_at")
	if err := r.failed(); err != nil {
		return DaemonSessionStopRequest{RequestID: c.RequestID}, err
	}
	if _, err := PresenceKey(c.Session, c.ClientInstanceID); err != nil {
		return DaemonSessionStopRequest{RequestID: c.RequestID}, err
	}
	return c, nil
}

// EncodeDaemonSessionStopRequest is the text of c, with EndedAt cut to the millisecond.
func EncodeDaemonSessionStopRequest(c DaemonSessionStopRequest) ([]byte, error) {
	o := newMarkObject().text("request_id", c.RequestID).text("session", c.Session).text("client_instance_id", c.ClientInstanceID).
		number("revision", c.Revision).number("ended_at", uint64(max(c.EndedAt.UnixMilli(), 0)))
	return checked(o.bytes(), DecodeDaemonSessionStopRequest)
}

// DecodeDaemonSessionReadAnswer reads the answer to a read. A status of a later release is an error.
func DecodeDaemonSessionReadAnswer(raw []byte) (SessionCallAnswer[DaemonSessionState], error) {
	return decodeSessionAnswer("daemon session read answer", raw, (*recordReader).daemonSessionState)
}

// EncodeDaemonSessionReadAnswer is the text of a, with each StoredAt cut to the millisecond.
func EncodeDaemonSessionReadAnswer(a SessionCallAnswer[DaemonSessionState]) ([]byte, error) {
	if a.Result != nil && a.Result.Status != DaemonSessionHere && (a.Result.AbsenceKnown || len(a.Result.Entries) != 0) {
		return nil, fmt.Errorf("native: the state %q of a session has a field of another one", a.Result.Status)
	}
	return encodeSessionAnswer(a, DaemonSessionState.object, DecodeDaemonSessionReadAnswer)
}

// DecodeDaemonSessionStopAnswer reads the answer to a stop. A status or a reason of a later release is an error.
func DecodeDaemonSessionStopAnswer(raw []byte) (SessionCallAnswer[DaemonSessionStop], error) {
	return decodeSessionAnswer("daemon session stop answer", raw, (*recordReader).daemonSessionStop)
}

// EncodeDaemonSessionStopAnswer is the text of a.
func EncodeDaemonSessionStopAnswer(a SessionCallAnswer[DaemonSessionStop]) ([]byte, error) {
	if a.Result != nil && (a.Result.Status == DaemonStopKept) != (a.Result.Reason != "") {
		return nil, fmt.Errorf("native: the stop %q has a field of another one, or lacks its own", a.Result.Status)
	}
	return encodeSessionAnswer(a, DaemonSessionStop.object, DecodeDaemonSessionStopAnswer)
}

func (r *recordReader) daemonSessionState() DaemonSessionState {
	out := DaemonSessionState{Status: r.word("status", []string{DaemonSessionHere, DaemonSessionNotHere})}
	if out.Status != DaemonSessionHere {
		return out
	}
	out.AbsenceKnown, out.Entries = r.boolean("absence_known"), []DaemonSessionEntry{}
	for _, raw := range r.array("entries") {
		entry := r.object("entry", raw)
		out.Entries = append(out.Entries, DaemonSessionEntry{
			ClientInstanceID: entry.anyText("client_instance_id"), Revision: entry.integerWithin("revision", 1, JSONSequenceMax),
			StoredAt: entry.milliseconds("stored_at"), Gone: entry.boolean("gone"),
		})
	}
	return out
}

func (s DaemonSessionState) object() *markObject {
	o := newMarkObject().text("status", s.Status)
	if s.Status != DaemonSessionHere {
		return o
	}
	return o.boolean("absence_known", s.AbsenceKnown).raw("entries", markList(s.Entries, func(e DaemonSessionEntry) []byte {
		return newMarkObject().text("client_instance_id", e.ClientInstanceID).number("revision", e.Revision).
			number("stored_at", uint64(max(e.StoredAt.UnixMilli(), 0))).boolean("gone", e.Gone).bytes()
	}))
}

func (r *recordReader) daemonSessionStop() DaemonSessionStop {
	out := DaemonSessionStop{Status: r.word("status", daemonStopStatuses)}
	if out.Status == DaemonStopKept {
		out.Reason = r.word("reason", daemonStopReasons)
	}
	return out
}

func (s DaemonSessionStop) object() *markObject {
	o := newMarkObject().text("status", s.Status)
	if s.Reason != "" {
		o.text("reason", s.Reason)
	}
	return o
}

func (r *recordReader) milliseconds(key string) time.Time {
	return time.UnixMilli(int64(r.integerWithin(key, 1, JSONSequenceMax)))
}
