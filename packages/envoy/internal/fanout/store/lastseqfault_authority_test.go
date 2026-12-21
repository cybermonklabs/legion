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
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The project partition 0's authority writers read, and the one repository Cipher's stand-in
// answers for it, whose key's authority subject is row C5's.
const (
	lastSeqProject   = "LSF"
	lastSeqRepoOwner = "acme"
	lastSeqRepoName  = "fault"
)

// lastSeqBearer is the account an authority writer presents to Cipher's stand-in.
type lastSeqBearer string

func (b lastSeqBearer) Read() (string, error) { return string(b), nil }

// errLastSeqValidated ends the second writer's pass once its validation record on the case's
// subject is stored (store.AuthorityConfig.AfterValidation): the write the case races is that
// record, and the pass's next record there is the step the Gate weighs.
var errLastSeqValidated = errors.New("the validation record is stored, and the case ends the pass before the record after it")

// lastSeqAuthorityOwner is one owner of partition 0 in row C5, with its authority writer.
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
		Projects: []string{lastSeqProject}, CipherURL: cipherURL, CipherAccount: lastSeqBearer("fanout"), PassEvery: time.Hour,
		AfterValidation: afterValidation,
	})
	if err != nil {
		t.Fatalf("%s's authority writer: %v", holder, err)
	}
	return &lastSeqAuthorityOwner{name: name, holder: holder, conn: conn, owner: owner, writer: writer}
}

// fenceHeld is the Gate: the writer's next record on the subject, which names the validation
// record as its predecessor (writeChained), is conditional on the owner's copy fence, and another
// version there refuses it and stops the owner (fencedControl).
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

// lastSeqPlantedValidation is the planted change of both controls: a validation record on subject
// as validate stored it before the guard's reader rule, expecting the last message a
// LastBySubject read at the stream's leader answers there and 0 where it answers none, with the
// headers storeValidation sends and no body.
func lastSeqPlantedValidation(ctx context.Context, conn *natsgo.Conn, subject string) error {
	var expected uint64
	msg, err := (&bus.Client{Conn: conn}).LastBySubject(ctx, bus.Stream, subject)
	switch {
	case err == nil:
		expected = msg.Sequence
	case !errors.Is(err, bus.ErrNoMessage):
		return err
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: natsgo.Header{
		jetstream.ExpectedStreamHeader:                {bus.Stream},
		jetstream.ExpectedLastSubjSeqHeader:           {strconv.FormatUint(expected, 10)},
		listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(expected)},
	}})
	if err != nil {
		return err
	}
	if ack.Duplicate {
		return fmt.Errorf("the validation record on %s was answered as a duplicate at %d", subject, ack.Sequence)
	}
	return nil
}

// Row C5: a validation record on a repository key's authority subject, which partition 0's
// authority writer stores before its term's first record there (store.AuthorityWriter's validate,
// authority.go): no body, and the expectation of the last message its tip read found there, 0
// where it found none. The tip read follows the guard's reader rule (readLast), so a subject the
// leader lists and cannot read answers unavailable with nothing written. The record carries no
// fence, so a deposed owner's writer, not yet told, still lands one, and that writer is the second:
// the first writer is the owner at term 2, which took partition 0 from the second at term 1, and
// whose pass stores the key's validation record, its record, the index naming that record and the
// pass record. In the race the second's pass read the subject empty before the first wrote. Under
// a lasting fault in place before the second's reads, the schedule in which the earlier record is
// already unreadable, its tip read meets the fault.
//
// Skipped is judged as the next term's proof of its standing decides it (AuthorityWriter.prove):
// validate reads the subject's newest message as its tip, and keyBack walks the key's chain back
// from it to its record, a validation record naming the message it proved last. Where that walk
// reaches no record, while the newest index names the key's record, the proof takes no set for
// the key and nothing tells of the record it passed over. Effects record whether that record, at
// the sequence the index names, still reads. A validation record has no body, and Owns reads only
// a body, so each one on the subject, the first writer's own too, counts as the second's: a
// validation record of the second's that is lost is not told.
//
// The planted change of both controls is a writer that keeps the tip read before the guard's
// reader rule (lastSeqPlantedValidation).
func TestForcedOrderTheAuthorityValidationRecordUnderTheLastSeqFault(t *testing.T) {
	subject, err := native.RepositoryAuthoritySubject(lastSeqRepoOwner, lastSeqRepoName)
	if err != nil {
		t.Fatal(err)
	}
	var first *lastSeqAuthorityOwner
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "C5",
		Record:    "a validation record on a repository key's authority subject (store.AuthorityWriter's validate, internal/fanout/store/authority.go)",
		Owner:     "INFRA-8633",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   subject,
		Provision: provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			cipher := lastSeqCipher(t)
			second := newLastSeqAuthorityOwner(t, rig, 2, lastSeqSecond, lastSeqSecondHolder, cipher, func(_ context.Context, validated string, _ uint64) error {
				if validated == subject {
					return errLastSeqValidated
				}
				return nil
			})
			first = newLastSeqAuthorityOwner(t, rig, 1, lastSeqFirst, lastSeqFirstHolder, cipher, nil)
			write := func(ctx context.Context) error {
				err := second.writer.Pass(ctx)
				if errors.Is(err, errLastSeqValidated) {
					return nil
				}
				if err == nil {
					return fmt.Errorf("the pass stored no validation record on %s", subject)
				}
				return err
			}
			if trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate {
				write = func(ctx context.Context) error { return lastSeqPlantedValidation(ctx, second.conn, subject) }
			}
			return &lastseqfault.Contender{Name: first.name, Write: first.writer.Pass, Owns: lastSeqAuthorityRecordOwns, Gate: first.fenceHeld},
				&lastseqfault.Contender{Name: second.name, Write: write, Owns: func(data []byte) bool { return len(data) == 0 }, Gate: second.fenceHeld}
		},
		Skipped: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return lastSeqChain(ctx, first.conn, subject).skipped()
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqChain(ctx, first.conn, subject).effects()
		},
		Bound: "a validation record carries no fence; its writer's next record on the subject names it and is conditional on the owner's copy fence, " +
			"which another term's version refuses, stopping that owner (fencedControl)",
	})
}

// lastSeqAuthorityRecordOwns is the first writer's Owns: a key's record naming a repository.
func lastSeqAuthorityRecordOwns(data []byte) bool {
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](data)
	return err == nil && len(record.Repositories) > 0
}

// lastSeqKeyChain is what the readers read of the key once the fault has cleared, at
// ENVOY_NOTIFICATIONS' leader: the record the newest index names for the key (indexed, 0 for none)
// and whether it reads, and the key's chain walked back from its newest message as the next term's
// proof walks it (keyBack, chain.go), each link "<seq>: ...", and the record the walk stops at, 0
// for none.
type lastSeqKeyChain struct {
	indexed   uint64
	indexRead string
	reads     string
	walk      []string
	reached   uint64
	failed    error
}

func lastSeqChain(ctx context.Context, conn *natsgo.Conn, subject string) lastSeqKeyChain {
	client := &bus.Client{Conn: conn}
	key := subject[len(native.AuthorityRecordPrefix):]
	var c lastSeqKeyChain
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
			if entry.Key == key {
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

// skipped reports whether the key's chain from its newest message no longer reaches the record the
// newest index names.
func (c lastSeqKeyChain) skipped() (bool, string) {
	switch {
	case c.failed != nil:
		return false, ""
	case c.indexed != 0 && c.reached != c.indexed:
		return true, fmt.Sprintf("the newest authority index names the key's record at %d, and the key's chain walked back from its newest message (%v) reaches %s, "+
			"so the next term's proof of its standing takes the key's sets from no record there and nothing tells of the one it passed over",
			c.indexed, c.walk, lastSeqReached(c.reached))
	}
	return false, ""
}

func lastSeqReached(seq uint64) string {
	if seq == 0 {
		return "no record"
	}
	return "the record at " + strconv.FormatUint(seq, 10)
}

// effects are the index's record, whether it reads, and the key's chain from its newest message.
func (c lastSeqKeyChain) effects() []string {
	var lines []string
	for _, line := range []string{c.indexRead, c.reads} {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(c.walk) > 0 {
		lines = append(lines, fmt.Sprintf("the key's chain from its newest message: %v, reaching %s", c.walk, lastSeqReached(c.reached)))
	}
	if c.failed != nil {
		lines = append(lines, "the reads of the key stopped: "+c.failed.Error())
	}
	return lines
}
