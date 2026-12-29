// Package jsaudit reads the events nats-server publishes on $JS.EVENT.ADVISORY.API for answers of
// its JetStream API, and tells which of them answer a write of a stream: a create, an update, a
// delete or a restore. It also tells which other ones say that the hub lacks the stream they were
// asked for. It reports nothing of a request's body, and of an answer only the stream's name and a
// refusal.
package jsaudit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Event struct {
	ID      string
	Time    time.Time
	Server  string
	Subject string
	Client  Client

	answer json.RawMessage
}

// Client is the requester, as the server that answered it knew it. Start is nil where the event
// gives no start of the requester's connection.
type Client struct {
	User  string     `json:"user"`
	Host  string     `json:"host"`
	Name  string     `json:"name"`
	Start *time.Time `json:"start"`
}

type Verb string

const (
	Create  Verb = "create"
	Update  Verb = "update"
	Delete  Verb = "delete"
	Restore Verb = "restore"
)

// StreamWrite is an answer to a request to write a stream. Refusal is nil where the write succeeded.
// Stream is empty where neither the event's subject nor its answer names one. ByAccount says that the
// request was for the whole account, as a purge of it: the event then names the stream's last writer
// as its client, not the requester.
type StreamWrite struct {
	Verb      Verb
	Stream    string
	ByAccount bool
	Refusal   *Refusal
}

type Refusal struct {
	Code        int
	Description string
}

// Finding is what an audited answer says of a stream: that it answers a write of one, or that the hub
// lacks the one that was asked for. At most one of the two is set.
type Finding struct {
	Write   *StreamWrite
	Missing *MissingStream
}

// MissingStream is an answer "stream not found" to a request that is no stream write. Stream is the
// one that was asked for, and empty where the request is none that this package lists.
type MissingStream struct{ Stream string }

const auditType = "io.nats.jetstream.advisory.v1.api_audit"

func Read(data []byte) (Event, error) {
	var raw struct {
		Type     string          `json:"type"`
		ID       string          `json:"id"`
		Time     time.Time       `json:"timestamp"`
		Server   string          `json:"server"`
		Subject  string          `json:"subject"`
		Client   Client          `json:"client"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Event{}, fmt.Errorf("jsaudit: the event is no JSON of the audit's form: %w", err)
	}
	if raw.Type != auditType || raw.ID == "" {
		return Event{}, errors.New("jsaudit: the event has another type than an audit's, or no id")
	}
	return Event{ID: raw.ID, Time: raw.Time, Server: raw.Server, Subject: raw.Subject, Client: raw.Client, answer: raw.Response}, nil
}

const (
	streamAPI  = "$JS.API.STREAM."
	accountAPI = "$JS.API.ACCOUNT."
)

var verbs = map[string]Verb{"CREATE": Create, "UPDATE": Update, "DELETE": Delete, "RESTORE": Restore}

var answerVerbs = map[string]Verb{
	"io.nats.jetstream.api.v1.stream_create_response":  Create,
	"io.nats.jetstream.api.v1.stream_update_response":  Update,
	"io.nats.jetstream.api.v1.stream_delete_response":  Delete,
	"io.nats.jetstream.api.v1.stream_restore_response": Restore,
}

type answer struct {
	DeliverSubject string `json:"deliver_subject"`
	Config         struct {
		Name string `json:"name"`
	} `json:"config"`
	Error *struct {
		Code        int    `json:"err_code"`
		Description string `json:"description"`
	} `json:"error"`
}

// Finding is what e's answer says of a stream. An error means that e may say something of one that
// cannot be told.
//
// For a write, the subject decides where it names a stream request, whatever the answer's type: a
// cluster answers a failed update and a finished restore with a create's answer, and a client can ask
// for a create's answer to an info request. A cluster's first answer to a restore has no subject
// (nats-server 2.15.4, processStreamRestore), and nor has its own answer to a move of a stream or a
// consumer that no client asked for. Then the answer's type decides, as it does for a request on a
// whole account. Every answer of the JetStream API names its type, so an event whose answer names none
// was not read whole, whatever its subject.
//
// A stream that the hub lacks is named by the place that nats-server 2.15.4 gives it in each request
// that can say so. Two answers are left out, and their errors are not read: one with no subject, which
// is the hub's own to its move of a consumer, and one to a read of a message.
func (e Event) Finding() (Finding, error) {
	text, kind, failure, err := e.typedAnswer()
	if err != nil {
		return Finding{}, err
	}
	write, is, err := e.streamWrite(text, kind)
	switch {
	case err != nil:
		return Finding{}, err
	case is:
		return Finding{Write: &write}, nil
	case failure == nil || e.Subject == "" || strings.HasPrefix(e.Subject, streamAPI+"MSG.GET."):
		return Finding{}, nil
	}
	var read struct {
		Code int `json:"err_code"`
	}
	if err := json.Unmarshal(failure, &read); err != nil {
		return Finding{}, fmt.Errorf("jsaudit: read the error in the answer of the event %s: %w", e.ID, err)
	}
	if read.Code != streamNotFound {
		return Finding{}, nil
	}
	return Finding{Missing: &MissingStream{Stream: askedFor(e.Subject)}}, nil
}

const streamNotFound = 10059

var streamFollows = [...]string{
	"STREAM.INFO.", "STREAM.PURGE.", "STREAM.SNAPSHOT.", "STREAM.CANCEL_MOVE.",
	"STREAM.MSG.DELETE.", "STREAM.LEADER.STEPDOWN.", "STREAM.PEER.REMOVE.", "STREAM.PEER.EVACUATE.",
	"CONSUMER.CREATE.", "CONSUMER.NAMES.", "CONSUMER.LIST.", "CONSUMER.INFO.", "CONSUMER.DELETE.", "CONSUMER.PAUSE.", "CONSUMER.UNPIN.",
	"CONSUMER.DURABLE.CREATE.", "CONSUMER.LEADER.STEPDOWN.", "CONSUMER.PEER.REMOVE.", "CONSUMER.PEER.EVACUATE.",
	accountCancelMove,
}

const accountCancelMove = "ACCOUNT.STREAM.CANCEL_MOVE."

func askedFor(subject string) string {
	request, ok := strings.CutPrefix(subject, "$JS.API.")
	if !ok {
		return ""
	}
	for _, prefix := range streamFollows {
		named, ok := strings.CutPrefix(request, prefix)
		if !ok {
			continue
		}
		if prefix == accountCancelMove {
			_, named, _ = strings.Cut(named, ".")
		}
		stream, _, _ := strings.Cut(named, ".")
		return stream
	}
	return ""
}

func (e Event) streamWrite(text []byte, kind string) (StreamWrite, bool, error) {
	if request, ok := strings.CutPrefix(e.Subject, streamAPI); ok {
		name, stream, _ := strings.Cut(request, ".")
		verb, ok := verbs[name]
		if !ok {
			return StreamWrite{}, false, nil
		}
		read, err := e.readAnswer(text)
		if err != nil {
			return StreamWrite{}, false, err
		}
		return StreamWrite{Verb: verb, Stream: stream, Refusal: read.refusal()}, true, nil
	}
	byAccount := strings.HasPrefix(e.Subject, accountAPI)
	if e.Subject != "" && !byAccount {
		return StreamWrite{}, false, nil
	}
	verb, ok := answerVerbs[kind]
	if !ok {
		return StreamWrite{}, false, nil
	}
	read, err := e.readAnswer(text)
	if err != nil {
		return StreamWrite{}, false, err
	}
	write := StreamWrite{Verb: verb, Stream: read.Config.Name, ByAccount: byAccount, Refusal: read.refusal()}
	if write.Stream == "" {
		if move, ok := strings.CutPrefix(e.Subject, accountAPI+"STREAM.MOVE."); ok {
			account, stream, named := strings.Cut(move, ".")
			if named && account != "" && stream != "" && !strings.Contains(stream, ".") {
				write.Stream = stream
			}
		}
	}
	if verb == Restore {
		write.Stream = restoredStream(read.DeliverSubject)
	}
	return write, true, nil
}

func (e Event) typedAnswer() (text []byte, kind string, failure json.RawMessage, err error) {
	var quoted string
	var typed struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	err = json.Unmarshal(e.answer, &quoted)
	if err == nil {
		text = []byte(quoted)
		err = json.Unmarshal(text, &typed)
	}
	if err != nil {
		return nil, "", nil, fmt.Errorf("jsaudit: read the answer of the event %s: %w", e.ID, err)
	}
	if typed.Type == "" {
		return nil, "", nil, fmt.Errorf("jsaudit: the answer of the event %s names no type", e.ID)
	}
	return text, typed.Type, typed.Error, nil
}

func (e Event) readAnswer(text []byte) (answer, error) {
	var read answer
	if err := json.Unmarshal(text, &read); err != nil {
		return answer{}, fmt.Errorf("jsaudit: read the answer of the event %s: %w", e.ID, err)
	}
	return read, nil
}

func (a answer) refusal() *Refusal {
	if a.Error == nil {
		return nil
	}
	return &Refusal{Code: a.Error.Code, Description: a.Error.Description}
}

func restoredStream(deliverSubject string) string {
	chunks, ok := strings.CutPrefix(deliverSubject, "$JS.SNAPSHOT.RESTORE.")
	if !ok {
		return ""
	}
	stream, _, _ := strings.Cut(chunks, ".")
	return stream
}
