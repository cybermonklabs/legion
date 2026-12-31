// Package jsstore is the rolemailbox.Store on NATS JetStream. It alone of the mailbox's packages talks
// to NATS.
package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox"
)

// Store keeps the copies of one stream. It uses the requests that only the stream's leader
// answers, and never the direct get, which a server that is behind answers too. The stream must
// refuse new messages when it is full, and must end none by age. The connection needs the right
// to purge the stream. A stream can stand still for some seconds while its server deletes, so no
// call fails because one answer took longer than a second. A write is sent once and waits. A read
// is sent again after a try, since its answer may be lost.
type Store struct {
	conn   *nats.Conn
	stream string
}

// New returns the store on a stream that exists.
func New(conn *nats.Conn, stream string) *Store {
	return &Store{conn: conn, stream: stream}
}

const jsAPI = "$JS.API."

const (
	writeLimit = 5 * time.Second
	readTry    = time.Second
	readLimit  = 5 * time.Second
	listTry    = 5 * time.Second
	listLimit  = 10 * time.Second
)

const (
	codeMessageTooLarge nats.ErrorCode = 10054
	codeNotStored       nats.ErrorCode = 10077
	codeHeaderTooLarge  nats.ErrorCode = 10097
)

type answer struct {
	Error   *nats.APIError `json:"error"`
	Stream  string         `json:"stream"`
	Purged  uint64         `json:"purged"`
	Message struct {
		Subject  string    `json:"subject"`
		Sequence uint64    `json:"seq"`
		Header   []byte    `json:"hdrs"`
		Data     []byte    `json:"data"`
		Time     time.Time `json:"time"`
	} `json:"message"`
	Total   int                    `json:"total"`
	Cluster *jetstream.ClusterInfo `json:"cluster"`
	Config  struct {
		Name     string            `json:"name"`
		Copies   int               `json:"num_replicas"`
		Metadata map[string]string `json:"metadata"`
	} `json:"config"`
	State struct {
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

func (s *Store) send(ctx context.Context, msg *nats.Msg) (answer, error) {
	reply, err := s.conn.RequestMsgWithContext(ctx, msg)
	if errors.Is(err, nats.ErrMaxPayload) {
		return answer{}, fmt.Errorf("%w: %v", rolemailbox.ErrTooLarge, err)
	}
	if err != nil {
		return answer{}, fmt.Errorf("%w: %s: %w", rolemailbox.ErrTryAgain, msg.Subject, err)
	}
	var a answer
	if err := json.Unmarshal(reply.Data, &a); err != nil {
		return answer{}, fmt.Errorf("%w: the answer to %s: %v", rolemailbox.ErrTryAgain, msg.Subject, err)
	}
	if a.Error != nil {
		if api, asked := strings.CutPrefix(msg.Subject, jsAPI); asked {
			eventline.APIError("Store.send", strings.TrimSuffix(api, "."+s.stream), a.Error)
		}
		return a, fmt.Errorf("%w: %s: %w", meaning(a.Error), msg.Subject, a.Error)
	}
	return a, nil
}

func meaning(refusal *nats.APIError) error {
	switch refusal.ErrorCode {
	case codeMessageTooLarge, codeHeaderTooLarge:
		return rolemailbox.ErrTooLarge
	case codeNotStored:
		if refusal.Description == "maximum bytes exceeded" {
			return rolemailbox.ErrFull
		}
	}
	return rolemailbox.ErrTryAgain
}

func refusedWith(err error, codes ...nats.ErrorCode) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && slices.Contains(codes, refusal.ErrorCode)
}

func (s *Store) request(api string, body any) *nats.Msg {
	data, _ := json.Marshal(body)
	return &nats.Msg{Subject: jsAPI + api + "." + s.stream, Data: data}
}

func (s *Store) write(ctx context.Context, msg *nats.Msg) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, writeLimit)
	defer cancel()
	return s.send(ctx, msg)
}

func (s *Store) ask(ctx context.Context, try time.Duration, msg *nats.Msg) (answer, error) {
	for {
		trying, cancel := context.WithTimeout(ctx, try)
		a, err := s.send(trying, msg)
		silent := err != nil && trying.Err() != nil
		cancel()
		if !silent || ctx.Err() != nil {
			return a, err
		}
	}
}

const wholeStream = ">"

type infoRequest struct {
	Subjects string `json:"subjects_filter,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

func (s *Store) info(ctx context.Context, request infoRequest) (answer, error) {
	try, limit := readTry, readLimit
	if request.Subjects == wholeStream {
		try, limit = listTry, listLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return bus.AskLeader(ctx, func(ctx context.Context) (answer, error) {
		return bus.AskTwice(func() (answer, error) {
			a, err := s.ask(ctx, try, s.request("STREAM.INFO", request))
			if err != nil {
				return answer{}, err
			}
			err = bus.AnsweredByLeader(a.Cluster, a.Config.Copies)
			if err == nil {
				err = bus.RefuseCrossed(s.stream, a.Config.Name)
			}
			if err == nil {
				err = bus.RefuseCrossed(request.Subjects, slices.Collect(maps.Keys(a.State.Subjects))...)
			}
			if err != nil {
				return answer{}, fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, err)
			}
			return a, nil
		})
	})
}

// Identity implements rolemailbox.Store.
func (s *Store) Identity(ctx context.Context) (string, error) {
	a, err := s.info(ctx, infoRequest{})
	if err != nil {
		return "", err
	}
	identity := a.Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		return "", fmt.Errorf("%w: stream %s has no %s", rolemailbox.ErrTryAgain, s.stream, bus.StreamIDMetadataKey)
	}
	return identity, nil
}

// Put implements rolemailbox.Store. It lists the subject before it writes: a leader that cannot open
// the block of a stored copy takes the subject for empty, and would store a second one.
func (s *Store) Put(ctx context.Context, subject string, meta map[string]string, body []byte) error {
	listed, err := s.info(ctx, infoRequest{Subjects: subject})
	if err != nil {
		return err
	}
	if listed.Total > 0 {
		return fmt.Errorf("%w: %s", rolemailbox.ErrThere, subject)
	}
	msg := &nats.Msg{Subject: subject, Header: make(nats.Header, len(meta)+1), Data: body}
	for name, value := range meta {
		msg.Header[name] = []string{value}
	}
	msg.Header.Set(nats.ExpectedLastSubjSeqHdr, "0")
	stored, err := s.write(ctx, msg)
	if stored.Stream != s.stream && (err == nil || stored.Stream != "") {
		return fmt.Errorf("%w: %s: %w", rolemailbox.ErrTryAgain, subject, bus.RefuseCrossed(s.stream, stored.Stream))
	}
	if refusedWith(err, nats.JSErrCodeStreamWrongLastSequence, nats.JSErrCodeStreamWrongLastSequenceConstant) {
		return fmt.Errorf("%w: %s", rolemailbox.ErrThere, subject)
	}
	return err
}

// Read implements rolemailbox.Store.
func (s *Store) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	get := s.request("STREAM.MSG.GET", struct {
		Last string `json:"last_by_subj"`
	}{subject})
	for range 2 {
		a, err := bus.AskLeader(ctx, func(ctx context.Context) (answer, error) {
			return bus.AskTwice(func() (answer, error) {
				a, err := s.ask(ctx, readTry, get)
				if err != nil {
					return answer{}, err
				}
				if err := bus.RefuseCrossed(subject, a.Message.Subject); err != nil {
					return answer{}, fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, err)
				}
				return a, nil
			})
		})
		if err == nil {
			return copyOf(a)
		}
		if !refusedWith(err, nats.JSErrCodeMessageNotFound) {
			return rolemailbox.Copy{}, err
		}
		listed, err := s.info(ctx, infoRequest{Subjects: subject})
		if err != nil {
			return rolemailbox.Copy{}, err
		}
		if listed.Total == 0 {
			return rolemailbox.Copy{}, rolemailbox.ErrGone
		}
	}
	return rolemailbox.Copy{}, fmt.Errorf("%w: %s", rolemailbox.ErrUnreadable, subject)
}

func copyOf(a answer) (rolemailbox.Copy, error) {
	m := a.Message
	meta := map[string]string{}
	if bus.WrittenByClient(m.Header) {
		fields, err := nats.DecodeHeadersMsg(m.Header)
		if err != nil {
			return rolemailbox.Copy{}, fmt.Errorf("%w: the header of %s: %v", rolemailbox.ErrUnreadable, m.Subject, err)
		}
		for name := range fields {
			meta[name] = fields.Get(name)
		}
	}
	_, id, _ := rolemailbox.Parse(m.Subject)
	return rolemailbox.Copy{Ref: rolemailbox.Ref{ID: id, Sequence: m.Sequence}, First: m.Time, Meta: meta, Body: m.Data}, nil
}

// Subjects implements rolemailbox.Store. One answer holds at most 100,000 subjects. A copy that ends
// between two answers can hide another one, which the next call lists. Before the list of a whole
// stream it asks for a small answer, so that a missing leader shows within the limit of a read.
func (s *Store) Subjects(ctx context.Context, of rolemailbox.Name) ([]string, error) {
	filter := string(of) + ".*"
	if of == "" {
		if _, err := s.info(ctx, infoRequest{}); err != nil {
			return nil, err
		}
		filter = wholeStream
	}
	var subjects []string
	for {
		listed, err := s.info(ctx, infoRequest{filter, len(subjects)})
		if err != nil {
			return nil, err
		}
		subjects = slices.AppendSeq(subjects, maps.Keys(listed.State.Subjects))
		if len(listed.State.Subjects) == 0 || len(subjects) >= listed.Total {
			slices.Sort(subjects)
			return slices.Compact(subjects), nil
		}
	}
}

// End implements rolemailbox.Store. It is one purge with the copy's subject and the sequence after its
// own, which the server compares and deletes in one step. The answer names no subject, and a purge of
// 0 messages also stands for a copy whose bytes are damaged, so the subject is read again before it
// counts as gone.
func (s *Store) End(ctx context.Context, subject string, sequence uint64) error {
	if !rolemailbox.Literal(subject) || sequence == 0 {
		return fmt.Errorf("%w: a delete of %q at %d", rolemailbox.ErrInvalid, subject, sequence)
	}
	a, err := s.write(ctx, s.request("STREAM.PURGE", struct {
		Subject string `json:"filter"`
		Below   uint64 `json:"seq"`
	}{subject, sequence + 1}))
	if err != nil {
		return err
	}
	left, err := s.Read(ctx, subject)
	if err == nil && left.Sequence > sequence {
		err = rolemailbox.ErrGone
	}
	switch {
	case a.Purged > 0 && errors.Is(err, rolemailbox.ErrGone):
		return nil
	case err != nil:
		return err
	case a.Purged > 0:
		return fmt.Errorf("%w: the purge of %s: %w", rolemailbox.ErrTryAgain, subject, bus.ErrCrossed)
	}
	return fmt.Errorf("%w: the purge of %s passed over it", rolemailbox.ErrUnreadable, subject)
}
