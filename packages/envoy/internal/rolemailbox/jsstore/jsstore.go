// Package jsstore is the rolemailbox.Store on NATS JetStream. It alone of the mailbox's packages talks
// to NATS.
package jsstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Store keeps each copy in the stream of its role (topology.RoleMailStreamOf), on a subject that also has
// the number of that stream. Nobody outside sees the number. It uses the requests that only a stream's
// leader answers, and never the direct get, which a server that is behind answers too. The connection needs
// the right to purge the streams. A stream can stand still for some seconds while its server deletes, so no
// call fails because one answer took longer than a second. A write is sent once and waits. A read is sent
// again after a try, since its answer may be lost.
type Store struct {
	streams [topology.RoleMailStreams]stream
}

type stream struct {
	conn   *nats.Conn
	number topology.RoleMailStream
	name   string
	prefix string
}

// New returns the store on the streams of role mail, which it does not make.
func New(conn *nats.Conn) *Store {
	s := &Store{}
	for n := range topology.RoleMailStreams {
		s.streams[n] = stream{conn, n, n.Name(), n.Prefix()}
	}
	return s
}

// Check asks each stream whether it can hold role mail. It is an error if one is missing or would lose a
// copy, if one has no identity or says that it is another one or one of another number of streams, if an
// answer belongs to another request (bus.ErrOtherAnswer), or if none of them answers. A stream without a leader is
// no error: its roles have to wait, and the others do not. What it says is judged with each later answer.
func (s *Store) Check(ctx context.Context) error {
	var wrong, silent [topology.RoleMailStreams]error
	var asks sync.WaitGroup
	for n := range s.streams {
		asks.Go(func() {
			_, err := s.streams[n].info(ctx, infoRequest{})
			if errors.Is(err, ErrUnfit) || errors.Is(err, bus.ErrOtherAnswer) || refusedWith(err, nats.JSErrCodeStreamNotFound) {
				wrong[n] = err
				return
			}
			silent[n] = err
		})
	}
	asks.Wait()
	if err := errors.Join(wrong[:]...); err != nil {
		return err
	}
	if slices.Contains(silent[:], nil) {
		return nil
	}
	return errors.Join(silent[:]...)
}

func (s *Store) holds(of rolemailbox.Name) (*stream, string, error) {
	mailbox, ofRole := strings.CutPrefix(string(of), native.RoleMailboxPrefix)
	project, role, whole := strings.Cut(mailbox, ".")
	if !ofRole || !whole {
		return nil, "", fmt.Errorf("%w: %q is the mailbox of no role", rolemailbox.ErrInvalid, of)
	}
	at := &s.streams[topology.RoleMailStreamOf(project, role)]
	return at, at.prefix + mailbox, nil
}

func (s *Store) place(subject string) (*stream, string, error) {
	of, id, ok := rolemailbox.Parse(subject)
	if !ok {
		return nil, "", fmt.Errorf("%w: %q is not the subject of one copy", rolemailbox.ErrInvalid, subject)
	}
	at, mailbox, err := s.holds(of)
	return at, mailbox + "." + string(id), err
}

// Identity implements rolemailbox.Store.
func (s *Store) Identity(ctx context.Context, of rolemailbox.Name) (string, error) {
	at, _, err := s.holds(of)
	if err != nil {
		return "", err
	}
	a, err := at.info(ctx, infoRequest{})
	if err != nil {
		return "", err
	}
	return a.Config.Metadata[bus.StreamIDMetadataKey], nil
}

// Cutoff implements rolemailbox.Store.
func (s *Store) Cutoff(ctx context.Context, of rolemailbox.Name, group contracts.CutoffGroup) (rolemailbox.Cutoff, error) {
	at, _, err := s.holds(of)
	if err != nil {
		return rolemailbox.Cutoff{}, err
	}
	last, err := at.read(ctx, at.cutoffs(group))
	if errors.Is(err, rolemailbox.ErrGone) {
		return rolemailbox.Cutoff{Group: group}, nil
	}
	if err != nil {
		return rolemailbox.Cutoff{}, err
	}
	cutoff := rolemailbox.Cutoff{Group: group, Sequence: last.Sequence}
	if _, conditioned := last.Meta[nats.ExpectedLastSubjSeqHdr]; conditioned {
		cutoff.Number = contracts.ReadCutoff(last.Body).Number
	}
	return cutoff, nil
}

// Put implements rolemailbox.Store. It lists the subject before it writes: a leader that cannot open the block
// of a stored copy takes the subject for empty, and would store a second one. It holds the copy to CopyBytes, so that the
// length of a cutoff's sequence never decides whether a message is too large.
//
// The stream takes one message for each subject (discard_new_per_subject), so the one condition that a message can carry
// is free for the cutoff. The server lets one write at a time rest on a cutoff and refuses each other one at once, so Put
// writes again until its turn comes.
func (s *Store) Put(ctx context.Context, subject string, meta map[string]string, body []byte, read rolemailbox.Cutoff) error {
	at, placed, err := s.place(subject)
	if err != nil {
		return err
	}
	if size := int64(CopyBytes(meta, body)); size > at.conn.MaxPayload() {
		return fmt.Errorf("%w: %s can take %d bytes", rolemailbox.ErrTooLarge, subject, size)
	}
	return at.put(ctx, placed, meta, body, read)
}

// Read implements rolemailbox.Store.
func (s *Store) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	at, placed, err := s.place(subject)
	if err != nil {
		return rolemailbox.Copy{}, err
	}
	return at.read(ctx, placed)
}

// Subjects implements rolemailbox.Store.
func (s *Store) Subjects(ctx context.Context, of rolemailbox.Name) ([]string, error) {
	at, mailbox, err := s.holds(of)
	if err != nil {
		return nil, err
	}
	copies, _, err := at.subjects(ctx, mailbox+".*")
	return copies, err
}

// Parts implements rolemailbox.Store. It asks each stream for a small answer first, again each second, since the
// list itself has one try, which a missing leader would use up. One answer of a list holds at most 100,000
// subjects: a copy that ends between two answers can hide another one, which the next call lists.
func (s *Store) Parts(ctx context.Context) []rolemailbox.Part {
	parts := make([]rolemailbox.Part, len(s.streams))
	var group sync.WaitGroup
	for n := range s.streams {
		group.Go(func() { parts[n].Subjects, parts[n].Strays, parts[n].Err = s.streams[n].all(ctx) })
	}
	group.Wait()
	return parts
}

// End implements rolemailbox.Store. It is one purge with the copy's subject and the sequence after its own,
// which the server compares and deletes in one step. The answer names no subject, and a purge of 0 messages also
// stands for a copy whose bytes are damaged, so the subject is read again before it counts as gone.
func (s *Store) End(ctx context.Context, subject string, sequence uint64) error {
	at, placed, err := s.place(subject)
	if err != nil {
		return err
	}
	if sequence == 0 {
		return fmt.Errorf("%w: a delete of %q at 0", rolemailbox.ErrInvalid, subject)
	}
	return at.end(ctx, placed, sequence)
}

// EndStray implements rolemailbox.Store.
func (s *Store) EndStray(ctx context.Context, part int, subject string, keep func(c rolemailbox.Copy) bool) error {
	if !rolemailbox.Literal(subject) {
		return fmt.Errorf("%w: a delete of %q", rolemailbox.ErrInvalid, subject)
	}
	at := &s.streams[part]
	c, err := at.read(ctx, subject)
	if err != nil {
		return err
	}
	if keep(c) {
		return fmt.Errorf("%w: %s", rolemailbox.ErrUnreadable, subject)
	}
	return at.end(ctx, subject, c.Sequence)
}

const jsAPI = "$JS.API."

const (
	writeLimit = 5 * time.Second
	readTry    = time.Second
	readLimit  = 5 * time.Second
)

const (
	codeMessageTooLarge nats.ErrorCode = 10054
	codeNotStored       nats.ErrorCode = 10077
	codeHeaderTooLarge  nats.ErrorCode = 10097
)

type answer struct {
	Error   *nats.APIError `json:"error"`
	Stream  string         `json:"stream"`
	Stored  uint64         `json:"seq"`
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
	Config  config                 `json:"config"`
	State   struct {
		Subjects map[string]uint64 `json:"subjects"`
		Held     uint64            `json:"num_subjects"`
	} `json:"state"`
}

type config struct {
	Name                 string                       `json:"name"`
	Copies               int                          `json:"num_replicas"`
	Subjects             []string                     `json:"subjects"`
	Metadata             map[string]string            `json:"metadata"`
	MaxAge               time.Duration                `json:"max_age"`
	Discard              string                       `json:"discard"`
	MaxMsgsPerSubject    int64                        `json:"max_msgs_per_subject"`
	DiscardNewPerSubject bool                         `json:"discard_new_per_subject"`
	AllowRollup          bool                         `json:"allow_rollup_hdrs"`
	DenyPurge            bool                         `json:"deny_purge"`
	Retention            string                       `json:"retention"`
	AllowMsgTTL          bool                         `json:"allow_msg_ttl"`
	SubjectTransform     *nats.SubjectTransformConfig `json:"subject_transform"`
}

// ErrUnfit says that a stream would lose role mail, or is not the one of its name.
var ErrUnfit = errors.New("the stream cannot hold role mail")

func (s *stream) judge(c config) error {
	for key, want := range s.number.Metadata() {
		if got := c.Metadata[key]; got != want {
			return fmt.Errorf("%w: %s has the %s %q, want %q", ErrUnfit, s.name, key, got, want)
		}
	}
	switch {
	case !slices.Equal(c.Subjects, []string{s.prefix + wholeStream}):
		return fmt.Errorf("%w: %s takes %q, not %s%s", ErrUnfit, s.name, c.Subjects, s.prefix, wholeStream)
	case c.MaxAge != 0:
		return fmt.Errorf("%w: %s drops an unread message after %s", ErrUnfit, s.name, c.MaxAge)
	case c.Discard != "new":
		return fmt.Errorf("%w: %s drops an unread message to make room", ErrUnfit, s.name)
	case c.MaxMsgsPerSubject != 1:
		return fmt.Errorf("%w: %s keeps %d messages of a subject, not 1 (max_msgs_per_subject)", ErrUnfit, s.name, c.MaxMsgsPerSubject)
	case !c.DiscardNewPerSubject:
		return fmt.Errorf("%w: %s drops an unread message for a newer one on its subject (discard_new_per_subject)", ErrUnfit, s.name)
	case c.AllowRollup:
		return fmt.Errorf("%w: %s lets a message roll up unread ones (allow_rollup_hdrs)", ErrUnfit, s.name)
	case c.DenyPurge:
		return fmt.Errorf("%w: %s lets no message end (deny_purge)", ErrUnfit, s.name)
	case c.Retention != "limits":
		return fmt.Errorf("%w: %s keeps a message only while a consumer waits for it (retention %s)", ErrUnfit, s.name, c.Retention)
	case c.AllowMsgTTL:
		return fmt.Errorf("%w: %s lets an unread message end by itself (allow_msg_ttl)", ErrUnfit, s.name)
	case c.SubjectTransform != nil:
		return fmt.Errorf("%w: %s stores a message on another subject than its own (subject_transform)", ErrUnfit, s.name)
	case c.Metadata[bus.StreamIDMetadataKey] == "":
		return fmt.Errorf("%w: %s has no %s", ErrUnfit, s.name, bus.StreamIDMetadataKey)
	}
	return nil
}

func (s *stream) send(ctx context.Context, msg *nats.Msg) (answer, error) {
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
			eventline.APIError("stream.send", strings.TrimSuffix(api, "."+s.name), a.Error)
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
		switch refusal.Description {
		case "maximum bytes exceeded":
			return rolemailbox.ErrFull
		case "maximum messages per subject exceeded":
			return rolemailbox.ErrThere
		}
	case nats.JSErrCodeStreamWrongLastSequence, nats.JSErrCodeStreamWrongLastSequenceConstant:
		return rolemailbox.ErrCutOff
	}
	return rolemailbox.ErrTryAgain
}

func refusedWith(err error, codes ...nats.ErrorCode) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && slices.Contains(codes, refusal.ErrorCode)
}

func (s *stream) request(api string, body any) *nats.Msg {
	data, _ := json.Marshal(body)
	return &nats.Msg{Subject: jsAPI + api + "." + s.name, Data: data}
}

func (s *stream) write(ctx context.Context, msg *nats.Msg) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, writeLimit)
	defer cancel()
	return s.send(ctx, msg)
}

func (s *stream) ask(ctx context.Context, try time.Duration, msg *nats.Msg) (answer, error) {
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

func (s *stream) askLeader(ctx context.Context, ask func(ctx context.Context) (answer, error)) (answer, error) {
	a, err := bus.AskLeader(ctx, func(ctx context.Context) (answer, error) {
		return bus.AskTwice(func() (answer, error) { return ask(ctx) })
	})
	if ctx.Err() != nil && err != nil && !errors.Is(err, rolemailbox.ErrTryAgain) {
		err = fmt.Errorf("%w: ask the leader of %s: %w", rolemailbox.ErrTryAgain, s.name, err)
	}
	return a, err
}

const wholeStream = ">"

type infoRequest struct {
	Subjects string `json:"subjects_filter,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

func (s *stream) info(ctx context.Context, request infoRequest) (answer, error) {
	try := readTry
	if request.Subjects == wholeStream {
		try = readLimit
	}
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	return s.askLeader(ctx, func(ctx context.Context) (answer, error) {
		a, err := s.ask(ctx, try, s.request("STREAM.INFO", request))
		if err != nil {
			return answer{}, err
		}
		err = cmp.Or(bus.RefuseOtherStream(s.name, a.Config.Name), bus.AnsweredByLeader(a.Cluster, a.Config.Copies))
		if err == nil {
			err = bus.RefuseCrossed(request.Subjects, slices.Collect(maps.Keys(a.State.Subjects))...)
		}
		if err == nil && request.Subjects == wholeStream {
			err = bus.RefusePartOf(uint64(a.Total), a.State.Held)
		}
		if err == nil {
			err = s.judge(a.Config)
		}
		if err != nil {
			return answer{}, fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, err)
		}
		return a, nil
	})
}

func (s *stream) copyMessage(subject string, meta map[string]string, body []byte, read rolemailbox.Cutoff) *nats.Msg {
	msg := &nats.Msg{Subject: subject, Header: make(nats.Header, len(meta)+2), Data: body}
	for name, value := range meta {
		msg.Header[name] = []string{value}
	}
	msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(read.Sequence, 10))
	msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, s.cutoffs(read.Group))
	return msg
}

func (s *stream) cutoffs(group contracts.CutoffGroup) string {
	return contracts.RoleMailboxCutoffFilter(uint64(s.number), group, uint64(s.number))
}

// CopyBytes is the most that a copy takes of the server's limit for one message when Put stores it: its text and its
// headers, with the longest condition.
func CopyBytes(meta map[string]string, body []byte) int {
	longest := rolemailbox.Cutoff{Group: contracts.CutoffSmall, Sequence: math.MaxUint64}
	return (&stream{}).copyMessage("", meta, body, longest).Size()
}

const (
	shortestPause = time.Millisecond
	longestPause  = 5 * time.Millisecond
)

func (s *stream) writeCopy(ctx context.Context, msg *nats.Msg) (answer, error) {
	for {
		stored, err := s.write(ctx, msg)
		if !refusedWith(err, nats.JSErrCodeStreamWrongLastSequenceConstant) {
			return stored, err
		}
		select {
		case <-time.After(shortestPause + rand.N(longestPause-shortestPause)):
		case <-ctx.Done():
			return stored, err
		}
	}
}

func (s *stream) put(ctx context.Context, subject string, meta map[string]string, body []byte, read rolemailbox.Cutoff) error {
	listed, err := s.info(ctx, infoRequest{Subjects: subject})
	if err == nil && listed.Total == 0 {
		listed, err = s.info(ctx, infoRequest{Subjects: subject})
	}
	if err != nil {
		return err
	}
	if listed.Total > 0 {
		return fmt.Errorf("%w: %s", rolemailbox.ErrThere, subject)
	}
	if read.Sequence != math.MaxUint64 {
		go func() {
			ctx, end := context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
			defer end()
			_, _ = s.writeCopy(ctx, s.copyMessage(subject, meta, body, read))
		}()
		return nil
	}
	stored, err := s.writeCopy(ctx, s.copyMessage(subject, meta, body, read))
	var crossed error
	switch {
	case err == nil:
		crossed = bus.RefuseCrossedAck(&jetstream.PubAck{Stream: stored.Stream, Sequence: stored.Stored}, s.name, read.Sequence)
	case stored.Stream != "":
		crossed = bus.RefuseCrossed(s.name, stored.Stream)
	}
	if crossed != nil {
		return fmt.Errorf("%w: %s: %w", rolemailbox.ErrTryAgain, subject, crossed)
	}
	return err
}

func (s *stream) read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	get := s.request("STREAM.MSG.GET", struct {
		Last string `json:"last_by_subj"`
	}{subject})
	for range 2 {
		a, err := s.askLeader(ctx, func(ctx context.Context) (answer, error) {
			a, err := s.ask(ctx, readTry, get)
			if err != nil {
				return answer{}, err
			}
			if err := bus.RefuseOutside(subject, a.Message.Subject); err != nil {
				return answer{}, fmt.Errorf("%w: %w", rolemailbox.ErrTryAgain, err)
			}
			return a, nil
		})
		if err == nil {
			return copyOf(a)
		}
		if !bus.LeaderReturnedNoMessage(err) {
			return rolemailbox.Copy{}, err
		}
		failed := bus.LeaderFailedToRead(err)
		listed, err := s.info(ctx, infoRequest{Subjects: subject})
		if err == nil && listed.Total == 0 && failed {
			listed, err = s.info(ctx, infoRequest{Subjects: subject})
		}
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
	id := m.Subject[strings.LastIndexByte(m.Subject, '.')+1:]
	return rolemailbox.Copy{Ref: rolemailbox.Ref{ID: rolemailbox.ID(id), Sequence: m.Sequence}, First: firstOf(m.Time, meta), Meta: meta, Body: m.Data}, nil
}

func firstOf(stored time.Time, meta map[string]string) time.Time {
	if kept, err := strconv.ParseInt(meta[bus.KeptSinceHeader], 10, 64); err == nil && kept > 0 && time.UnixMilli(kept).Before(stored) {
		return time.UnixMilli(kept)
	}
	return stored
}

func (s *stream) all(ctx context.Context) (copies, strays []string, err error) {
	if _, err := s.info(ctx, infoRequest{}); err != nil {
		return nil, nil, err
	}
	return s.subjects(ctx, wholeStream)
}

func (s *stream) subjects(ctx context.Context, filter string) (copies, strays []string, err error) {
	for read := 0; ; {
		listed, err := s.info(ctx, infoRequest{filter, read})
		if err != nil {
			return nil, nil, err
		}
		for placed := range listed.State.Subjects {
			if subject, ok := s.copyAt(placed); ok {
				copies = append(copies, subject)
			} else if placed != s.number.HoldBarrier() && !contracts.IsRoleMailboxCutoff(placed) {
				strays = append(strays, placed)
			}
		}
		read += len(listed.State.Subjects)
		if len(listed.State.Subjects) == 0 || read >= listed.Total {
			slices.Sort(copies)
			slices.Sort(strays)
			return slices.Compact(copies), slices.Compact(strays), nil
		}
	}
}

func (s *stream) copyAt(placed string) (subject string, ok bool) {
	mailbox, ours := strings.CutPrefix(placed, s.prefix)
	subject = native.RoleMailboxPrefix + mailbox
	if _, _, whole := rolemailbox.Parse(subject); !ours || !whole {
		return "", false
	}
	words := strings.Split(mailbox, ".")
	return subject, topology.RoleMailStreamOf(words[0], words[1]) == s.number
}

func (s *stream) end(ctx context.Context, subject string, sequence uint64) error {
	a, err := s.write(ctx, s.request("STREAM.PURGE", struct {
		Subject string `json:"filter"`
		Below   uint64 `json:"seq"`
	}{subject, sequence + 1}))
	if err != nil {
		return err
	}
	left, err := s.read(ctx, subject)
	if err == nil && left.Sequence > sequence {
		err = rolemailbox.ErrGone
	}
	switch {
	case a.Purged > 0 && errors.Is(err, rolemailbox.ErrGone):
		return nil
	case err != nil:
		return err
	case a.Purged > 0:
		return fmt.Errorf("%w: the purge of %s: %w", rolemailbox.ErrTryAgain, subject, bus.ErrOtherAnswer)
	}
	return fmt.Errorf("%w: the purge of %s passed over it", rolemailbox.ErrUnreadable, subject)
}
