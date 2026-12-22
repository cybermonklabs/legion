//go:build odatrace

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The project partition 0's authority writers read, and the one repository Cipher's stand-in
// answers for it, whose key's authority subject is row B9a's.
const (
	lastSeqProject   = "LSF"
	lastSeqRepoOwner = "acme"
	lastSeqRepoName  = "fault"
)

// lastSeqBearer is the account an authority writer presents to Cipher's stand-in.
type lastSeqBearer string

func (b lastSeqBearer) Read() (string, error) { return string(b), nil }

// lastSeqPrivate is Dispatch's stand-in for the authority writers' visibility reads: every project
// reads as private. Only the pass record names a visibility, and the case weighs the key's subject.
type lastSeqPrivate struct{}

func (lastSeqPrivate) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// errLastSeqValidated ends the second writer's whole pass once its validation record on the case's
// subject is stored and proved (store.AuthorityConfig.AfterValidation), where the pass stores that
// record before its first record there. A pass that proves the key first validates it with no hook
// and goes on to that record, which the first writer's copy fence refuses.
var errLastSeqValidated = errors.New("the validation record is stored, and the case ends the pass before the record after it")

// lastSeqAuthorityOwner is one owner of partition 0 in rows B9a and B9b, with its authority writer.
type lastSeqAuthorityOwner struct {
	name, holder string
	conn         *natsgo.Conn
	owner        *store.Owner
	writer       *store.AuthorityWriter
}

func newLastSeqAuthorityOwner(t *testing.T, rig *lastseqfault.Rig, n int, name, holder, cipherURL string, afterValidation func(context.Context, string, uint64) error) *lastSeqAuthorityOwner {
	t.Helper()
	conn := lastSeqConn(t, rig, n, name)
	owner := lastSeqAcquire(t, conn, 0, holder)
	writer, err := owner.AuthorityWriter(store.AuthorityConfig{
		Projects: []string{lastSeqProject}, CipherURL: cipherURL, CipherAccount: lastSeqBearer("fanout"), Visibility: lastSeqPrivate{}, PassEvery: time.Hour,
		AfterValidation: afterValidation,
	})
	if err != nil {
		t.Fatalf("%s's authority writer: %v", holder, err)
	}
	return &lastSeqAuthorityOwner{name: name, holder: holder, conn: conn, owner: owner, writer: writer}
}

// fenceHeld is the Gate: the writer's next record on the subject, which names the validation
// record as its predecessor, is conditional on the owner's copy fence, and another version there
// refuses it and stops the owner.
func (o *lastSeqAuthorityOwner) fenceHeld(ctx context.Context) (bool, string) {
	return lastSeqFenceHeld(ctx, o.conn, o.owner.CopyFence(), o.holder, o.owner.Term())
}

// lastSeqCipher is Cipher's stand-in: every project's issues resolve to the one repository.
func lastSeqCipher(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(wire.ProjectRepositoriesResponse{
			Project: r.URL.Query().Get("project"), Repositories: []string{lastSeqRepoOwner + "/" + lastSeqRepoName},
		})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// lastSeqPlantedAttempts is how often the planted writer stores its validation record, each time
// after a read of the subject's last message: store.AuthorityWriter's attempts.
const lastSeqPlantedAttempts = 5

// lastSeqPlantedValidation is the planted writer of the controls of rows B9a and B9b: a validation
// record on subject as the authority writer stored it before the guard's reader rule and the check
// of its claim, expecting the last message a LastBySubject read at the stream's leader answers
// there and 0 where it answers none, with the headers storeValidation sends and no body, stored
// again after a read that follows each wrong-last-sequence refusal, and taken as the subject's tip
// once stored.
func lastSeqPlantedValidation(ctx context.Context, conn *natsgo.Conn, subject string) error {
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	var refused error
	for range lastSeqPlantedAttempts {
		var expected uint64
		msg, err := (&bus.Client{Conn: conn}).LastBySubject(ctx, bus.Stream, subject)
		switch {
		case err == nil:
			expected = msg.Sequence
		case !errors.Is(err, bus.ErrNoMessage):
			return err
		}
		ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: natsgo.Header{
			jetstream.ExpectedStreamHeader:                {bus.Stream},
			jetstream.ExpectedLastSubjSeqHeader:           {strconv.FormatUint(expected, 10)},
			listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(expected)},
		}})
		var apiErr *jetstream.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
			refused = err
			continue
		}
		if err != nil {
			return err
		}
		if ack.Duplicate {
			return fmt.Errorf("the validation record on %s was answered as a duplicate at %d", subject, ack.Sequence)
		}
		return nil
	}
	return fmt.Errorf("the validation record on %s was refused %d times: %w", subject, lastSeqPlantedAttempts, refused)
}

// Row B9a: a validation record on a repository key's authority subject, which partition 0's
// authority writer stores before its term's first record there (store.AuthorityWriter's validate
// and storeValidation, authority.go): no body, and the expectation of the last message its tip read
// found there, Q, 0 where it found none. The tip read follows the guard's reader rule, so a subject
// the leader lists and cannot read answers unavailable with nothing written; and the record's claim
// holds only as the writer's check of it finds it (store.ValidationClaims): one that expects 0 only
// where one complete scan of the subject at the leader finds no message before it, one that expects
// a message only on a stream that denies deletes and per-message TTLs, and none that cannot be
// checked. A record whose claim fails is a race write, over which the writer stores another. The
// record carries no fence, so a deposed owner's writer, not yet told, still lands one, and that
// writer is the second: the first writer is the owner at term 2, which took partition 0 from the
// second at term 1, and whose pass stores the key's validation record, its record, the index naming
// that record and the pass record. The second's write is its validation record alone
// (store.AuthorityWriter.Validate): a pass reads ENVOY_NOTIFICATIONS' newest message and its pass
// subject before the key's subject, and the stream's one block holds them all, so a fault in place
// before the reads would end the pass before the write the case races. In the after-landing shape
// the second reads the subject once the first's pass stored it; in the before-landing shape it read
// the subject empty before the first wrote.
//
// Skipped is judged as the next term's proof of its standing decides it: the walk back from the
// subject's newest message to the key's record (store.Owner.ProvedKeyRecord). Where that walk
// reaches another record than the one the newest index names, while the stream holds that record,
// the proof takes the key's sets from it and nothing tells of the one it passed over. The planted
// controls take each validation record's claim as true, as the walk did before the check of
// claims, so a race write that expects 0 ends their walk at no record. Effects record both walks.
// A validation record has no body, and Owns reads only a body, so each one on the subject, the first
// writer's own too, counts as the second's: a validation record of the second's that is lost is not
// told.
//
// The planted change of both controls is a writer that keeps the tip read before the guard's
// reader rule and takes its record as stored with no check of its claim
// (lastSeqPlantedValidation).
func TestLastSeqFaultTheAuthorityValidationRecord(t *testing.T) {
	lastseqfault.Run(t, authorityValidationCase(t, lastseqfault.AfterLanding, false))
}

func TestLastSeqFaultTheAuthorityValidationRecordBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, authorityValidationCase(t, lastseqfault.BeforeLanding, false))
}

// Row B9a's after-landing case through the second writer's whole pass (store.AuthorityWriter.Pass),
// the path production takes to the validation record, in place of the record alone. Under a fault
// in place before its reads the pass stops at a read of ENVOY_NOTIFICATIONS before the key's
// subject, writing nothing, and Effects name that read and its subject; under the faults that land
// after its reads it reaches the write the case races, held at the seam as the record alone is.
func TestLastSeqFaultTheAuthorityValidationRecordThroughThePass(t *testing.T) {
	lastseqfault.Run(t, authorityValidationCase(t, lastseqfault.AfterLanding, true))
}

// authorityValidationCase is row B9a's case in shape, the second writer's write being its whole
// pass where throughPass is set and its validation record alone otherwise.
func authorityValidationCase(t *testing.T, shape lastseqfault.Shape, throughPass bool) lastseqfault.Case {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject(lastSeqRepoOwner, lastSeqRepoName)
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("a validation record on a repository key's authority subject (store.AuthorityWriter's validate, internal/fanout/store/authority.go), %s", shape)
	if throughPass {
		record = fmt.Sprintf("a validation record on a repository key's authority subject through the second writer's whole authority pass (store.AuthorityWriter.Pass, internal/fanout/store/authority.go), %s", shape)
	}
	var first *lastSeqAuthorityOwner
	// passEnd is where the second writer's pass ended, "" where the trial's write ran no pass.
	var passEnd string
	return lastseqfault.Case{
		Row:    "B9a",
		Writer: asks.WriterFanOut,
		Record: record,
		Owner:  "INFRA-8633",
		NamedOutcome: "a validation record over the record the newest index names, which restarts the key's chain so that a walk " +
			"taking its claim as true passes over that record with no gap told, as the inventory gives row B9",
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			cipher := lastSeqCipher(t)
			var afterValidation func(context.Context, string, uint64) error
			if throughPass {
				afterValidation = func(_ context.Context, validated string, _ uint64) error {
					if validated == subject {
						return errLastSeqValidated
					}
					return nil
				}
			}
			second := newLastSeqAuthorityOwner(t, rig, 2, lastSeqSecond, lastSeqSecondHolder, cipher, afterValidation)
			first = newLastSeqAuthorityOwner(t, rig, 1, lastSeqFirst, lastSeqFirstHolder, cipher, nil)
			passEnd = ""
			write := func(ctx context.Context) error { return second.writer.Validate(ctx, subject) }
			switch {
			case lastSeqPlanted(trial):
				write = func(ctx context.Context) error { return lastSeqPlantedValidation(ctx, second.conn, subject) }
			case throughPass:
				write = func(ctx context.Context) error {
					err := second.writer.Pass(ctx)
					if errors.Is(err, errLastSeqValidated) {
						passEnd = "the second writer's pass stored its validation record on " + subject + ", where the case ended it"
						return nil
					}
					passEnd = fmt.Sprintf("the second writer's pass ended: %v", err)
					return err
				}
			}
			return &lastseqfault.Contender{Name: first.name, Write: first.writer.Pass, Owns: lastSeqAuthorityRecordOwns, Gate: first.fenceHeld},
				&lastseqfault.Contender{Name: second.name, Write: write, Owns: func(data []byte) bool { return len(data) == 0 }, Gate: second.fenceHeld}
		},
		Skipped: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			c := lastSeqChain(ctx, first.conn, subject)
			if lastSeqPlanted(trial) {
				return c.skipped()
			}
			return c.provedSkipped(ctx, first.owner)
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			c := lastSeqChain(ctx, first.conn, subject)
			effects := append(c.effects(), c.provedEffect(ctx, first.owner))
			if passEnd != "" {
				effects = append(effects, passEnd)
			}
			return effects
		},
		Bound: "a validation record carries no fence; its writer's next record on the subject names it and is conditional on the owner's copy fence, " +
			"which another term's version refuses, stopping that owner",
	}
}

// lastSeqAuthorityRecordOwns is the first writer's Owns: a key's record naming a repository.
func lastSeqAuthorityRecordOwns(data []byte) bool {
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](data)
	return err == nil && len(record.Repositories) > 0
}

// lastSeqKeyChain is what the readers read of the key once the fault has cleared, at
// ENVOY_NOTIFICATIONS' leader: the record the newest index names for the key (indexed, 0 for none)
// and whether it reads, and the key's chain walked back from its newest message taking each
// validation record's claim as true, each link "<seq>: ...", and the record the walk stops at, 0
// for none.
type lastSeqKeyChain struct {
	key       string
	indexed   uint64
	indexRead string
	reads     string
	walk      []string
	reached   uint64
	failed    error
}

func lastSeqChain(ctx context.Context, conn *natsgo.Conn, subject string) lastSeqKeyChain {
	client := &bus.Client{Conn: conn}
	c := lastSeqKeyChain{key: subject[len(native.AuthorityRecordPrefix):]}
	index, err := client.LastBySubject(ctx, bus.Stream, native.AuthorityIndexSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		c.indexRead = "the stream holds no authority index"
	case err != nil:
		c.failed = fmt.Errorf("read the newest authority index: %w", err)
		return c
	default:
		keys, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](index.Data)
		if err != nil {
			c.failed = fmt.Errorf("the newest authority index at %d: %w", index.Sequence, err)
			return c
		}
		for _, entry := range keys.Keys {
			if entry.Key == c.key {
				c.indexed = entry.Seq
			}
		}
		c.indexRead = fmt.Sprintf("the newest authority index, at %d, names the key's record at %d", index.Sequence, c.indexed)
	}
	if c.indexed != 0 {
		record, err := client.MessageAt(ctx, bus.Stream, c.indexed)
		switch {
		case err != nil:
			c.reads = fmt.Sprintf("the record the index names, at %d, does not read: %v", c.indexed, err)
		case record.Subject != subject:
			c.reads = fmt.Sprintf("the message the index names, at %d, is on %s", c.indexed, record.Subject)
		default:
			c.reads = fmt.Sprintf("the record the index names, at %d, still reads (%d bytes)", c.indexed, len(record.Data))
		}
	}
	newest, err := client.LastBySubject(ctx, bus.Stream, subject)
	if err != nil {
		c.failed = fmt.Errorf("read %s's newest message: %w", subject, err)
		return c
	}
	for named := newest.Sequence; named != 0; {
		msg, err := client.MessageAt(ctx, bus.Stream, named)
		if err != nil {
			c.failed = fmt.Errorf("read %s's chain at %d: %w", subject, named, err)
			return c
		}
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupRepositoryAuthorityRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			c.failed = fmt.Errorf("%s's message at %d: %w", subject, msg.Sequence, err)
			return c
		}
		if !link.Validation {
			c.walk = append(c.walk, fmt.Sprintf("%d: a record naming %d", named, link.Names))
			c.reached = named
			return c
		}
		c.walk = append(c.walk, fmt.Sprintf("%d: a validation record naming %d", named, link.Names))
		named = link.Names
	}
	return c
}

// skipped reports whether the key's chain from its newest message, each validation record's claim
// taken as true, no longer reaches the record the newest index names.
func (c lastSeqKeyChain) skipped() (bool, string) {
	switch {
	case c.failed != nil:
		return false, ""
	case c.indexed != 0 && c.reached != c.indexed:
		return true, fmt.Sprintf("the newest authority index names the key's record at %d, and the key's chain walked back from its newest message, "+
			"each validation record's claim taken as true (%v), reaches %s, so the next term's proof of its standing takes the key's sets from no record there "+
			"and nothing tells of the one it passed over", c.indexed, c.walk, lastSeqReached(c.reached))
	}
	return false, ""
}

// provedSkipped reports whether the walk the next term's proof of its standing makes, through
// reader's checks of validation records (store.Owner.ProvedKeyRecord), no longer reaches the record
// the newest index names. A walk that cannot decide, a claim it cannot check among them, takes no
// set and passes over nothing.
func (c lastSeqKeyChain) provedSkipped(ctx context.Context, reader *store.Owner) (bool, string) {
	if c.failed != nil || c.indexed == 0 {
		return false, ""
	}
	reached, err := reader.ProvedKeyRecord(ctx, c.key)
	if err != nil || reached == c.indexed {
		return false, ""
	}
	return true, fmt.Sprintf("the newest authority index names the key's record at %d, and the next term's proof of its standing walks the key's chain "+
		"from its newest message to %s, so it takes the key's sets from there and nothing tells of the one it passed over", c.indexed, lastSeqReached(reached))
}

// provedEffect is what the next term's proof of its standing reaches for the key, through
// reader's checks of validation records.
func (c lastSeqKeyChain) provedEffect(ctx context.Context, reader *store.Owner) string {
	reached, err := reader.ProvedKeyRecord(ctx, c.key)
	if err != nil {
		return "the next term's proof of its standing cannot walk the key's chain: " + err.Error()
	}
	return "the next term's proof of its standing walks the key's chain from its newest message to " + lastSeqReached(reached)
}

func lastSeqReached(seq uint64) string {
	if seq == 0 {
		return "no record"
	}
	return "the record at " + strconv.FormatUint(seq, 10)
}

// effects are the index's record, whether it reads, and the key's chain from its newest message,
// each validation record's claim taken as true.
func (c lastSeqKeyChain) effects() []string {
	var lines []string
	for _, line := range []string{c.indexRead, c.reads} {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(c.walk) > 0 {
		lines = append(lines, fmt.Sprintf("the key's chain from its newest message, each validation record's claim taken as true: %v, reaching %s", c.walk, lastSeqReached(c.reached)))
	}
	if c.failed != nil {
		lines = append(lines, "the reads of the key stopped: "+c.failed.Error())
	}
	return lines
}

// Row B9b: a validation record on ENVOY_NOTIFICATIONS' pass subject, which partition 0's authority
// writer stores before its term's first pass record there (store.AuthorityWriter's validate,
// authority.go) as it does on a key's subject in row B9a: no body, and the expectation of the last
// message its tip read, by the guard's reader rule, found there, 0 where it found none. Its one
// reader is the next owner's takeover (readNotificationsLead and newestPassFrom, lead.go), which
// walks back from the subject's last message past validation records to the newest pass, through
// its replica's checks of their claims (store.ValidationClaims), and decides from that pass and
// ENVOY_CONTROL's newest copy which lead it repairs or stops at. The first writer is the owner at
// term 2, which took partition 0 from the second at term 1, and whose pass stores the subject's
// validation record, the pass's copy in ENVOY_CONTROL and the pass record; the second's write is its
// validation record on the subject alone (store.AuthorityWriter.Validate). In the after-landing
// shape the second reads the subject once the first's pass stored it; in the before-landing shape
// it read the subject empty before the first wrote, so it expects 0, and a fault that lands before
// its check lets that record over the pass.
//
// Skipped compares the takeover's reading once the fault has cleared with the same schedule with no
// fault, where the takeover finds newest the first's pass record, the one pass record any writer
// stores on the subject, and decides no lead, since ENVOY_CONTROL's newest copy is that pass's
// (store.LeadZero): a reading that finds another pass newest or decides another lead passes over
// that pass with no gap told. Envoy's trials read through the takeover's own reads
// (store.AuthorityWriter.ReadPassLead). Effects record the subject's messages and both readings.
//
// The planted change of both controls is a writer that keeps the old tip read, which takes the
// leader's "no message" as an empty subject (lastSeqPlantedValidation), and a takeover reader that
// takes a validation record naming no predecessor as the pass chain's start
// (store.AuthorityWriter.ReadPassLeadStartingAtZero). After landing, neither shows harm alone: the
// takeover's own claim check walks past the old tip read's write over the pass, and Envoy's writer,
// which reads the subject after the pass landed, stores no record naming no predecessor above it.
// Before landing, Envoy's writer stores that record itself, so the planted reader alone shows harm.
func TestLastSeqFaultThePassSubjectValidationRecord(t *testing.T) {
	lastseqfault.Run(t, passValidationCase(t, lastseqfault.AfterLanding))
}

func TestLastSeqFaultThePassSubjectValidationRecordBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, passValidationCase(t, lastseqfault.BeforeLanding))
}

// passValidationCase is row B9b's case in shape. Its readings wait for every store to settle once
// the fault has cleared (lastSeqSettled), since the takeover reads ENVOY_CONTROL too.
func passValidationCase(t *testing.T, shape lastseqfault.Shape) lastseqfault.Case {
	t.Helper()
	subject := native.AuthorityPassSubject
	var first *lastSeqAuthorityOwner
	return lastseqfault.Case{
		Row:    "B9b",
		Writer: asks.WriterFanOut,
		Record: fmt.Sprintf("a validation record on ENVOY_NOTIFICATIONS' pass subject (store.AuthorityWriter's validate, internal/fanout/store/authority.go), %s", shape),
		Owner:  "INFRA-8633",
		NamedOutcome: "a validation record naming no predecessor over the pass subject's newest pass, which restarts the pass chain so that a " +
			"takeover taking it as the chain's start finds another pass newest and decides from it, with no gap told, as the inventory gives row B9",
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			cipher := lastSeqCipher(t)
			second := newLastSeqAuthorityOwner(t, rig, 2, lastSeqSecond, lastSeqSecondHolder, cipher, nil)
			first = newLastSeqAuthorityOwner(t, rig, 1, lastSeqFirst, lastSeqFirstHolder, cipher, nil)
			write := func(ctx context.Context) error { return second.writer.Validate(ctx, subject) }
			if lastSeqPlanted(trial) {
				write = func(ctx context.Context) error { return lastSeqPlantedValidation(ctx, second.conn, subject) }
			}
			return &lastseqfault.Contender{Name: first.name, Write: first.writer.Pass, Owns: lastSeqPassRecordOwns, Gate: first.fenceHeld},
				&lastseqfault.Contender{Name: second.name, Write: write, Owns: func(data []byte) bool { return len(data) == 0 }, Gate: second.fenceHeld}
		},
		Skipped: func(ctx context.Context, t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			lastSeqSettled(t, rig)
			read := first.writer.ReadPassLead
			if lastSeqPlanted(trial) {
				read = first.writer.ReadPassLeadStartingAtZero
			}
			lead, err := read(ctx)
			return lastSeqPassMessagesOf(ctx, first.conn).skipped(lead, err)
		},
		Effects: func(ctx context.Context, t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			lastSeqSettled(t, rig)
			effects := lastSeqPassMessagesOf(ctx, first.conn).effects()
			lead, err := first.writer.ReadPassLead(ctx)
			effects = append(effects, lastSeqPassLeadText("the takeover's reads", lead, err))
			lead, err = first.writer.ReadPassLeadStartingAtZero(ctx)
			return append(effects, lastSeqPassLeadText("the planted takeover reader, which starts the chain at a validation record naming no predecessor,", lead, err))
		},
		Bound: "a validation record carries no fence; its writer's next record on the subject names it and is conditional on the owner's copy fence, " +
			"which another term's version refuses, stopping that owner",
	}
}

// lastSeqPassRecordOwns is row B9b's first writer's Owns: a pass record.
func lastSeqPassRecordOwns(data []byte) bool {
	_, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](data)
	return err == nil
}

// lastSeqPassMessages are the pass subject's messages read at ENVOY_NOTIFICATIONS' leader once the
// fault has cleared, oldest first, each "<seq>: ...", and the newest pass record among them, 0 for
// none.
type lastSeqPassMessages struct {
	lines  []string
	newest uint64
	failed error
}

func lastSeqPassMessagesOf(ctx context.Context, conn *natsgo.Conn) lastSeqPassMessages {
	client := &bus.Client{Conn: conn}
	var m lastSeqPassMessages
	for next := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, next)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return m
		case err != nil:
			m.failed = fmt.Errorf("read %s from %d: %w", native.AuthorityPassSubject, next, err)
			return m
		}
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		switch {
		case err != nil:
			m.failed = fmt.Errorf("%s's message at %d: %w", native.AuthorityPassSubject, msg.Sequence, err)
			return m
		case link.Validation:
			m.lines = append(m.lines, fmt.Sprintf("%d: a validation record naming %d", msg.Sequence, link.Names))
		default:
			m.lines = append(m.lines, fmt.Sprintf("%d: a pass record naming %d", msg.Sequence, link.Names))
			m.newest = msg.Sequence
		}
		next = msg.Sequence + 1
	}
}

// skipped reports whether lead, a takeover's reading of both pass subjects, finds another pass
// newest than the newest pass record the subject holds, or decides another lead than store.LeadZero,
// as the takeover reads the same schedule with no fault. A reading that fails decides nothing, so it
// passes over nothing.
func (m lastSeqPassMessages) skipped(lead store.PassLead, err error) (bool, string) {
	if m.failed != nil || err != nil || lead.Newest == m.newest && lead.Lead == store.LeadZero {
		return false, ""
	}
	return true, fmt.Sprintf("the pass subject holds %v; with no fault the takeover finds the pass record at %d newest and decides %s, "+
		"and this takeover reads R at %d, finds %s newest and decides %s, with no gap told", m.lines, m.newest, store.LeadZero, lead.R, lastSeqPassAt(lead.Newest), lead.Lead)
}

// effects are the pass subject's messages.
func (m lastSeqPassMessages) effects() []string {
	lines := []string{fmt.Sprintf("the pass subject holds %v, its newest pass record at %d", m.lines, m.newest)}
	if m.failed != nil {
		lines = append(lines, "the read of the pass subject stopped: "+m.failed.Error())
	}
	return lines
}

// lastSeqPassLeadText is reader's reading of both pass subjects, lead, in words.
func lastSeqPassLeadText(reader string, lead store.PassLead, err error) string {
	if err != nil {
		return reader + " cannot read the lead: " + err.Error()
	}
	return fmt.Sprintf("%s read R at %d and find %s newest, deciding %s", reader, lead.R, lastSeqPassAt(lead.Newest), lead.Lead)
}

func lastSeqPassAt(seq uint64) string {
	if seq == 0 {
		return "no pass"
	}
	return "the pass at " + strconv.FormatUint(seq, 10)
}
