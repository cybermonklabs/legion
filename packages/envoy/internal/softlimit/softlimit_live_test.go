//go:build natslive

package softlimit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// tableSettings are the bounds of the "Ordinary admission" table: S 1,000,000 B, τ 2 s and B_w
// 64 KiB.
var tableSettings = softlimit.Settings{SoftLimit: 1_000_000, ReadingAge: 2 * time.Second, WriterBytes: 64 << 10}

// leader is a stream's leader as a logic row's writer reads it, in the row's synctest bubble: each
// read answers the bytes the row set, delay after its request was sent.
type leader struct {
	mu    sync.Mutex
	bytes uint64
	delay time.Duration
}

func (l *leader) set(bytes uint64, delay time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bytes, l.delay = bytes, delay
}

func (l *leader) read(context.Context) (uint64, error) {
	l.mu.Lock()
	bytes, delay := l.bytes, l.delay
	l.mu.Unlock()
	time.Sleep(delay)
	return bytes, nil
}

// read has w read its stream's bytes, which must succeed.
func read(t *testing.T, w *softlimit.Writer) {
	t.Helper()
	if err := w.Read(t.Context()); err != nil {
		t.Fatalf("read: %v", err)
	}
}

// admit has w admit an ordinary write of size under id, which it must admit.
func admit(t *testing.T, w *softlimit.Writer, id string, size uint64) *softlimit.Write {
	t.Helper()
	write, err := w.Admit(softlimit.Ordinary, id, size)
	if err != nil {
		t.Fatalf("admit the write %q of %d bytes: %v", id, size, err)
	}
	return write
}

// refuse has w admit an ordinary write of size under id, which it must refuse for cause, and
// returns the refusal.
func refuse(t *testing.T, w *softlimit.Writer, id string, size uint64, cause error) *softlimit.Refusal {
	t.Helper()
	write, err := w.Admit(softlimit.Ordinary, id, size)
	var refusal *softlimit.Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, softlimit.ErrRefused) || !errors.Is(err, cause) {
		t.Fatalf("the write %q of %d bytes: %+v, %v; want it refused: %v", id, size, write, err, cause)
	}
	return refusal
}

// requireUnreflected fails the test unless w's unreflected bytes are want.
func requireUnreflected(t *testing.T, w *softlimit.Writer, what string, want uint64) {
	t.Helper()
	if got := w.Unreflected(); got != want {
		t.Fatalf("%s: %d bytes are unreflected, want %d", what, got, want)
	}
}

// overheadWrite is a message whose data is 1,000 bytes and whose stored size, NATS's stored-byte
// overhead and its header included, is 2,000.
func overheadWrite(t *testing.T) (string, natsgo.Header, []byte) {
	t.Helper()
	subject, key := mailboxOf(t, "ses_overhead", ctxN(1)), "Envoy-Pad"
	data := make([]byte, 1000)
	// The record's 34 bytes beside its subject, header and data; the header's NATS/1.0, CRLF and
	// closing CRLF; the pad's key, colon, space and CRLF.
	pad := 2000 - 34 - len(subject) - len("NATS/1.0\r\n\r\n") - len(key) - len(": \r\n") - len(data)
	header := natsgo.Header{key: {strings.Repeat("p", pad)}}
	if got := softlimit.StoredSize(subject, header, data); got != 2000 {
		t.Fatalf("the write's stored size is %d, want 2,000", got)
	}
	return subject, header, data
}

// noticeRow is one partition of the sender-notice rows: its owner and driver, a session a with two
// contexts whose sender notices the row stores, a session b with one, and the sources the row
// stored, which the row after capacity returns reads.
type noticeRow struct {
	o    *owner
	d    *driver
	a, b string
	// registered is the partition's last registration, the last source settled before the row's
	// own; earlier and notice are the row's waiting source and its notice, nil where it has none.
	registered      uint64
	earlier, notice *owed
}

// Every row of the "Ordinary admission" table. The rows of the writer's own rule run in a synctest
// bubble against a stand-in leader whose answers the row sets: a reading's age runs on the
// bubble's monotonic clock from the instant its request was sent. The sender-notice and
// agent-input rows run on a three-server cluster with ENVOY_MAILBOXES past every partition owner's
// soft limit, each row in a partition of its own, through a driver of the protocol core and the
// copy writer that keeps a refused source unsettled; the last row takes the filler away, so
// capacity returns for every row's waiting source.
func TestOrdinaryAdmissionDecidesEachCase(t *testing.T) {
	logic := func(name string, row func(t *testing.T, l *leader, w *softlimit.Writer)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &leader{}
				w, err := softlimit.New(native.MailboxStream, tableSettings, l.read)
				if err != nil {
					t.Fatalf("softlimit.New: %v", err)
				}
				row(t, l, w)
			})
		})
	}

	logic("no reading yet: a write of 1 KiB is refused", func(t *testing.T, _ *leader, w *softlimit.Writer) {
		refuse(t, w, "write", 1<<10, softlimit.ErrNoReading)
	})

	logic("900,000 B sent 1.5 s ago: a write of 1 KiB is admitted", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(1500 * time.Millisecond)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent 2.1 s ago: a write of 1 KiB is refused, older than τ measured from the send", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 1500*time.Millisecond)
		read(t, w)
		// The answer came 1.5 s after the send: 0.6 s after it, the reading is 2.1 s old.
		time.Sleep(600 * time.Millisecond)
		if r := refuse(t, w, "write", 1<<10, softlimit.ErrStaleReading); r.Age < 2100*time.Millisecond {
			t.Fatalf("the refusal weighs a reading %s old, want its age from the send, at least 2.1 s", r.Age)
		}
	})

	logic("900,000 B sent 1.99 s ago by the monotonic clock: a write of 1 KiB is admitted", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(1990 * time.Millisecond)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent exactly τ ago: a write of 1 KiB is admitted, the reading still valid", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(tableSettings.ReadingAge)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent just past τ ago: a write of 1 KiB is refused, older than τ", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(tableSettings.ReadingAge + time.Nanosecond)
		if r := refuse(t, w, "write", 1<<10, softlimit.ErrStaleReading); r.Age != tableSettings.ReadingAge+time.Nanosecond {
			t.Fatalf("the refusal weighs a reading %s old, want %s", r.Age, tableSettings.ReadingAge+time.Nanosecond)
		}
	})

	logic("990,000 B with 9,000 B unreflected: a write of 2,000 B with overhead is refused, over S", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		admit(t, w, "earlier", 9_000)
		l.set(990_000, 0)
		read(t, w)
		subject, header, data := overheadWrite(t)
		r := refuse(t, w, "write", softlimit.StoredSize(subject, header, data), softlimit.ErrSoftLimit)
		if r.Reading != 990_000 || r.Unreflected != 9_000 || r.Size != 2_000 {
			t.Fatalf("the refusal weighs a reading of %d, %d unreflected and a write of %d, want 990,000, 9,000 and 2,000", r.Reading, r.Unreflected, r.Size)
		}
		// The write's data alone fits: its overhead is what carries it past S.
		admit(t, w, "data alone", uint64(len(data)))
	})

	logic("950,000 B with 64 KiB unreflected: a write of 1 KiB is refused, B_w reached", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		admit(t, w, "earlier", 64<<10)
		l.set(950_000, 0)
		read(t, w)
		refuse(t, w, "write", 1<<10, softlimit.ErrWriterBytes)
	})

	logic("a reading that started before a write's acknowledgement: the write is still unreflected", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		write := admit(t, w, "write", 1<<10)
		l.set(900_000+1<<10, time.Second)
		done := make(chan error, 1)
		go func() { done <- w.Read(t.Context()) }()
		time.Sleep(500 * time.Millisecond)
		write.Stored()
		if err := <-done; err != nil {
			t.Fatalf("read: %v", err)
		}
		requireUnreflected(t, w, "after a reading sent half a second before the write's acknowledgement", 1<<10)
	})

	logic("a reading that started after a write's acknowledgement: the write is no longer unreflected", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		write := admit(t, w, "write", 1<<10)
		write.Stored()
		time.Sleep(time.Millisecond)
		l.set(900_000+1<<10, 0)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the write's acknowledgement", 0)
	})

	logic("an uncertain publication: counted until a retry or a verified duplicate answer", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		uncertain := admit(t, w, "uncertain", 1<<10)
		for range 2 {
			time.Sleep(time.Second)
			read(t, w)
		}
		requireUnreflected(t, w, "after readings sent after a publication that had no answer", 1<<10)
		retry := admit(t, w, "uncertain", 1<<10)
		requireUnreflected(t, w, "once its retry is admitted under the same id", 1<<10)
		retry.Stored()
		uncertain.Stored()
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the retry's acknowledgement", 0)

		verified := admit(t, w, "verified", 1<<10)
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after a second publication that had no answer", 1<<10)
		// A read-back finds the message, as a duplicate answer verified as the write's own does.
		verified.Stored()
		requireUnreflected(t, w, "at the verified answer", 1<<10)
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the verified answer", 0)
	})

	w := startWorld(t)
	const partitions = 4
	rows := make([]*noticeRow, partitions)
	for p := range uint32(partitions) {
		r := w.replica(t, int(p%3), adapterSettings)
		row := &noticeRow{
			o: r.acquire(t, p, fmt.Sprintf("replica-%d", p)),
			a: sessionIn(t, fmt.Sprintf("ses_a%d", p), p, partitions),
			b: sessionIn(t, fmt.Sprintf("ses_b%d", p), p, partitions),
		}
		// Partition 3's row copies the agent-input family, whose cut lies below every source.
		var cut *protocol.Position
		if p == 3 {
			cut = &protocol.Position{StreamID: w.notifications}
		}
		row.d = w.newDriver(t, row.o, partitions, protocol.State{}, cut)
		for _, c := range []struct{ sid, ctx string }{{row.a, ctxN(1)}, {row.a, ctxN(2)}, {row.b, ctxN(1)}} {
			registration := row.d.take(t, w.registration(t, c.sid, c.ctx))
			if !registration.settled() {
				t.Fatalf("the registration of %s/%s below the soft limit is not stored: %v", c.sid, c.ctx, registration.refusal)
			}
			row.registered = registration.src.Seq
		}
		rows[p] = row
	}
	w.fill(t, native.MailboxStream, 96<<10)
	for _, row := range rows {
		awaitAlert(t, row.o.mailboxes)
	}
	requireCopiesOfA := func(t *testing.T, row *noticeRow, what string, want ...uint64) {
		t.Helper()
		for _, ctx := range []string{ctxN(1), ctxN(2)} {
			w.requireCopies(t, what, row.a, ctx, want...)
		}
	}
	requireCheckpoint := func(t *testing.T, row *noticeRow, what string, want uint64) {
		t.Helper()
		if got := w.checkpoint(t, row.o.partition); got != want {
			t.Fatalf("%s: partition %d's checkpoint is at %d, want %d", what, row.o.partition, got, want)
		}
	}
	requireWaiting := func(t *testing.T, o *owed, what string) {
		t.Helper()
		if len(o.writes) == 0 || slices.Contains(o.done, true) || !errors.Is(o.refusal, softlimit.ErrSoftLimit) {
			t.Fatalf("%s at %d owes %d writes, stored %v, refused with %v; want each unstored, refused at the soft limit", what, o.src.Seq, len(o.writes), o.done, o.refusal)
		}
		for _, write := range o.writes {
			if write.Settling {
				t.Fatalf("%s's copy into %s is a settling write", what, write.Mailbox)
			}
		}
	}

	t.Run("over S: a sender notice's copy with no earlier unsettled source of the partition holding a copy for its session is stored up to the hard limit", func(t *testing.T) {
		row := rows[0]
		row.notice = row.d.take(t, w.notice(t, row.a))
		if !row.notice.settled() || len(row.notice.writes) != 2 {
			t.Fatalf("the notice owes %d copies, stored %v, refused with %v; want one in each of its session's two contexts, both stored", len(row.notice.writes), row.notice.done, row.notice.refusal)
		}
		requireCopiesOfA(t, row, "the notice past the soft limit", row.notice.src.Seq)
		if bytes := w.streamBytes(t, native.MailboxStream); bytes <= softLimit || bytes > hardLimit {
			t.Fatalf("ENVOY_MAILBOXES holds %d bytes with the notice's copies, want them past the soft limit %d and within the hard limit %d", bytes, softLimit, hardLimit)
		}
		requireCheckpoint(t, row, "with the notice stored", row.notice.src.Seq)
	})

	t.Run("over S: a sender notice's copy behind an earlier unsettled source with a copy for that session waits, its charge held", func(t *testing.T) {
		row := rows[1]
		row.earlier = row.d.take(t, w.directMail(t, row.a, 200))
		requireWaiting(t, row.earlier, "the earlier direct mail of the notice's session")
		row.notice = row.d.take(t, w.notice(t, row.a))
		if len(row.notice.writes) != 2 || slices.Contains(row.notice.done, true) {
			t.Fatalf("the notice owes %d copies, stored %v; want two, none stored behind its session's waiting source", len(row.notice.writes), row.notice.done)
		}
		requireCopiesOfA(t, row, "the notice behind its session's waiting source")
		requireCheckpoint(t, row, "with the notice waiting, its charge held", row.registered)
	})

	t.Run("over S: a sender notice's copy behind an earlier unsettled source of another session only is stored from the reserve, and the saved checkpoint stays at the last source before the first unsettled one", func(t *testing.T) {
		row := rows[2]
		row.earlier = row.d.take(t, w.directMail(t, row.b, 200))
		requireWaiting(t, row.earlier, "the earlier direct mail of another session")
		row.notice = row.d.take(t, w.notice(t, row.a))
		if !row.notice.settled() || len(row.notice.writes) != 2 {
			t.Fatalf("the notice owes %d copies, stored %v, refused with %v; want one in each of its session's two contexts, both stored", len(row.notice.writes), row.notice.done, row.notice.refusal)
		}
		requireCopiesOfA(t, row, "the notice past another session's waiting source", row.notice.src.Seq)
		w.requireCopies(t, "the other session's waiting source", row.b, ctxN(1))
		requireCheckpoint(t, row, "with the notice stored past the waiting source", row.registered)
	})

	t.Run("over S: an agent-input copy waits unsettled and uses no reserve", func(t *testing.T) {
		row := rows[3]
		subject, err := native.AgentInputSubject(strings.ToLower(project), row.a, native.AgentInputInstruction)
		if err != nil {
			t.Fatalf("native.AgentInputSubject: %v", err)
		}
		row.earlier = row.d.take(t, w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: body(200)}))
		requireWaiting(t, row.earlier, "the agent input")
		requireCopiesOfA(t, row, "the waiting agent input")
		requireCheckpoint(t, row, "with the agent input waiting", row.registered)
	})

	t.Run("over S, then capacity returns: the earlier source of another session that the notice passed has its copies stored, and only then does the checkpoint pass it and the notice", func(t *testing.T) {
		w.purgeFiller(t, native.MailboxStream)
		for _, row := range rows {
			awaitRoom(t, row.o.mailboxes)
			row.d.drain(t)
			if len(row.d.queue) != 0 {
				t.Fatalf("partition %d holds %d sources unsettled once capacity returned: the first refused with %v", row.o.partition, len(row.d.queue), row.d.queue[0].refusal)
			}
		}

		passed := rows[2]
		w.requireCopies(t, "the source the notice passed, once capacity returned", passed.b, ctxN(1), passed.earlier.src.Seq)
		requireCheckpoint(t, passed, "with the passed source stored", passed.notice.src.Seq)
		// An owner that resumes after the saved checkpoint stores the notice's copies again, and
		// finds them by their copy ids.
		for i, write := range passed.notice.writes {
			seq, err := passed.o.cw.Store(testnats.Context(t), write, passed.notice.src)
			if err != nil || seq != passed.notice.seqs[i] {
				t.Fatalf("the notice's copy into %s stored again: %d, %v; want the one at %d", write.Mailbox, seq, err, passed.notice.seqs[i])
			}
		}
		requireCopiesOfA(t, passed, "the notice stored again", passed.notice.src.Seq)

		// Every other waiting source stores too, in source order: nothing is dropped.
		behind := rows[1]
		requireCopiesOfA(t, behind, "the notice behind its session's own source, once capacity returned", behind.earlier.src.Seq, behind.notice.src.Seq)
		requireCheckpoint(t, behind, "with both stored", behind.notice.src.Seq)
		input := rows[3]
		requireCopiesOfA(t, input, "the agent input, once capacity returned", input.earlier.src.Seq)
		requireCheckpoint(t, input, "with the agent input stored", input.earlier.src.Seq)
	})
}

// classRow is one write kind's admission class, and how the test makes one write of the kind
// through the code that writes it and reads whether the stream holds it.
type classRow struct {
	class softlimit.Class
	write func(t *testing.T) error
	held  func(t *testing.T) bool
	// heldBack says why no code writes the kind, where the plan holds its writer.
	heldBack string
}

// cipherAnswers stands in for Cipher's GET /v1/project-repositories, answering each project's
// repositories in Cipher's own declaration of the body (wire.ProjectRepositoriesResponse).
func cipherAnswers(t *testing.T, answers map[string][]string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		project := r.URL.Query().Get("project")
		repositories := answers[project]
		if repositories == nil {
			repositories = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: project, Repositories: repositories})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// bearer is fan-out's account as the stand-in of Cipher takes it: any token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// Every kind of write fan-out makes, in its closed list (fanouttest.WriteKinds), has an admission
// class, and a write of each kind, made through the code that writes it with both streams past the
// owner's soft limits, is admitted as that class says: a session copy, each marker kind and the
// authority writer's change and pass records are ordinary writes, refused with nothing stored;
// each fence record is a settling write from its stream's reserve, stored; and a sender notice's
// copy, the one session copy the protocol core marks settling, is stored. The context rewrite and
// the owner retirement are ordinary rows whose writers are held; each is skipped naming why.
func TestEveryFanoutWriteKindIsAdmittedAsItsClassSays(t *testing.T) {
	w := startWorld(t)
	const p = 0
	r := w.replica(t, 0, adapterSettings)
	a := r.acquire(t, p, "replica-a")
	sid := "ses_kinds"
	mailbox := mailboxOf(t, sid, ctxN(1))
	src := w.directMail(t, sid, 200)
	w.fill(t, native.MailboxStream, 96<<10)
	w.fill(t, bus.Stream, 96<<10)
	awaitAlert(t, r.mailboxes)
	awaitAlert(t, r.notifications)

	copyOf := func(src protocol.Source, sid string, settling bool) protocol.Write {
		return protocol.Write{
			Kind: protocol.WriteCopy, Session: sid, Context: ctxN(1), Mailbox: mailboxOf(t, sid, ctxN(1)),
			Source: src.Position(), OriginSubject: src.Subject, OriginProject: project,
			SessionContexts: []string{ctxN(1)}, Settling: settling,
		}
	}
	inMailbox := func(mailbox string) func(t *testing.T) bool {
		return func(t *testing.T) bool { return len(w.messagesOn(t, native.MailboxStream, mailbox)) > 0 }
	}
	marker := func(m store.Marker) classRow {
		m.Mailbox = mailbox
		return classRow{
			class: softlimit.Ordinary,
			write: func(t *testing.T) error {
				_, err := a.cw.StoreMarker(testnats.Context(t), m)
				return err
			},
			held: inMailbox(mailbox),
		}
	}
	fence := func(stream, subject string, of func() store.Fence) classRow {
		var before uint64
		return classRow{
			class: softlimit.Settling,
			write: func(t *testing.T) error {
				before = of().Seq
				return a.RefreshFences(testnats.Context(t))
			},
			held: func(t *testing.T) bool {
				seqs, _ := w.fenceVersions(t, stream, subject)
				return len(seqs) == 1 && seqs[0] == of().Seq && seqs[0] > before
			},
		}
	}
	cipherURL := cipherAnswers(t, map[string][]string{"P01": {"acme/kinds"}})
	// authority is a pass of partition 0's authority writer of project, which reads the stand-in
	// of Cipher, refused, and whether an authority record of any kind is stored.
	authority := func(project string) classRow {
		return classRow{
			class: softlimit.Ordinary,
			write: func(t *testing.T) error {
				writer, err := a.AuthorityWriter(store.AuthorityConfig{Projects: []string{project}, CipherURL: cipherURL, CipherAccount: bearer("fanout")})
				if err != nil {
					t.Fatalf("partition 0's authority writer: %v", err)
				}
				return writer.Pass(testnats.Context(t))
			},
			held: func(t *testing.T) bool {
				return len(w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>")) > 0
			},
		}
	}
	const contextHeld = "the context record's redesign replaces the 24-hour context rewrite, so no code writes it"
	const retirementHeld = "only the protocol core's decision that a retirement is owed is built: no retirement record is written until the context record's redesign"
	rows := map[string]classRow{
		"session copy": {
			class: softlimit.Ordinary,
			write: func(t *testing.T) error {
				_, err := a.cw.Store(testnats.Context(t), copyOf(src, sid, false), src)
				return err
			},
			held: inMailbox(mailbox),
		},
		"registration marker":        marker(store.Marker{Kind: native.MarkerRegistration, Registration: src.Position()}),
		"rebuild_complete marker":    marker(store.Marker{Kind: native.MarkerRebuildComplete, RecoveryID: "recovery-1"}),
		"retention marker":           marker(store.Marker{Kind: native.GapKindRetention, Gap: protocol.Position{StreamID: w.notifications, Seq: 1}}),
		"stream_replaced marker":     marker(store.Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: w.mailboxes, Seq: 1}}),
		"repository_withheld marker": marker(store.Marker{Kind: native.GapKindRepositoryWithheld, Gap: src.Position()}),
		"copy-fence record":          fence(bus.Stream, native.CopyFenceSubject(p), a.CopyFence),
		"mailbox-fence record":       fence(native.MailboxStream, native.MailboxFenceSubject(p), a.MailboxFence),
		// P01's answer owes a change record, which comes first; P02's owes none, so its pass
		// stores its pass record alone.
		"authority change": authority("P01"),
		"pass record":      authority("P02"),
		"context rewrite":  {class: softlimit.Ordinary, heldBack: contextHeld},
		"owner retirement": {class: softlimit.Ordinary, heldBack: retirementHeld},
	}

	for _, kind := range fanouttest.WriteKinds() {
		t.Run(kind, func(t *testing.T) {
			row, ok := rows[kind]
			if !ok || row.class == "" {
				t.Fatalf("the write kind %q has no admission class", kind)
			}
			if row.heldBack != "" {
				t.Skipf("the kind %q, of class %s, is held: %s", kind, row.class, row.heldBack)
			}
			err := row.write(t)
			switch row.class {
			case softlimit.Ordinary:
				if !errors.Is(err, softlimit.ErrRefused) || !errors.Is(err, softlimit.ErrSoftLimit) {
					t.Fatalf("the %s past the soft limit: %v; want it refused at the soft limit, an ordinary write", kind, err)
				}
				if row.held(t) {
					t.Fatalf("the %s is stored past the soft limit", kind)
				}
			case softlimit.Settling:
				if err != nil {
					t.Fatalf("the %s past the soft limit: %v; want it stored from the reserve, a settling write", kind, err)
				}
				if !row.held(t) {
					t.Fatalf("the %s is not stored from the reserve", kind)
				}
			default:
				t.Fatalf("the write kind %q has the admission class %q", kind, row.class)
			}
		})
	}

	t.Run("a sender notice's session copy", func(t *testing.T) {
		const notified = "ses_kinds_notified"
		notice := w.notice(t, notified)
		if _, err := a.cw.Store(testnats.Context(t), copyOf(notice, notified, true), notice); err != nil {
			t.Fatalf("the sender notice's copy past the soft limit: %v; want it stored from the reserve, a settling write", err)
		}
		w.requireCopies(t, "the sender notice's copy past the soft limit", notified, ctxN(1), notice.Seq)
	})
}

// Case 1 of the soft-limit check, on a partition owner and a driver of its arm: ENVOY_MAILBOXES
// fills to the owner's soft limit with filler and fan-out's copies of a steady load of direct
// mail. Past the soft limit fan-out stores no copy or marker: the first refused source and every
// one after it stay unsettled under their copy ids, the checkpoint stays at the last source whose
// copy is stored, and a marker is refused too. The role-service stand-in's expiry and lost markers
// store within the reserve, and the owner's reading reaches the alert. The owner's mailbox-fence
// replacement stores from the reserve. Once capacity returns, every waiting copy stores once, in
// source order, and the checkpoint passes each source only after its copy.
func TestPastTheMailboxSoftLimitFanoutStoresNoCopyMarkerOrFence(t *testing.T) {
	w := startWorld(t)
	const p, partitions = 0, 1
	r := w.replica(t, 0, adapterSettings)
	o := r.acquire(t, p, "replica-a")
	d := w.newDriver(t, o, partitions, protocol.State{}, nil)
	sid, ctx := "ses_load", ctxN(1)
	mailbox := mailboxOf(t, sid, ctx)
	if registration := d.take(t, w.registration(t, sid, ctx)); !registration.settled() {
		t.Fatalf("the registration below the soft limit is not stored: %v", registration.refusal)
	}
	w.fill(t, native.MailboxStream, 48<<10)
	awaitReading(t, r.mailboxes, w.streamBytes(t, native.MailboxStream))

	sources := make([]protocol.Source, 16)
	var all []uint64
	for i := range sources {
		sources[i] = w.directMail(t, sid, 1000)
		all = append(all, sources[i].Seq)
	}
	for _, src := range sources {
		d.take(t, src)
	}
	if len(d.queue) == 0 {
		// Every source settled: each copy must be in the mailbox, which then holds them past S.
		w.requireCopies(t, "with every source settled", sid, ctx, all...)
		t.Fatalf("every copy of the %d sources was stored, past the soft limit", len(sources))
	}
	first := d.queue[0]
	k := slices.IndexFunc(sources, func(src protocol.Source) bool { return src.Seq == first.src.Seq })
	if k <= 0 || !errors.Is(first.refusal, softlimit.ErrSoftLimit) {
		t.Fatalf("the first unsettled source is the %d-th, refused with %v; want one after some copies stored, refused at the soft limit", k, first.refusal)
	}
	stored := all[:k]
	w.requireCopies(t, "at the soft limit", sid, ctx, stored...)
	if got := w.checkpoint(t, p); got != sources[k-1].Seq {
		t.Fatalf("at the soft limit the checkpoint is at %d, want the last source whose copy is stored, %d", got, sources[k-1].Seq)
	}

	roleMailbox, err := native.RoleMailboxSubject(project, "implementer")
	if err != nil {
		t.Fatalf("the role mailbox subject: %v", err)
	}
	for _, kind := range []string{"expiry", "lost"} {
		ack, err := w.role.Publish(testnats.Context(t), roleMailbox, body(2<<10))
		if err != nil || ack.Stream != native.MailboxStream {
			t.Fatalf("the stand-in's %s marker past the soft limit: %+v, %v; want it stored within the reserve", kind, ack, err)
		}
	}
	awaitAlert(t, r.mailboxes)

	held := len(w.messagesOn(t, native.MailboxStream, mailbox))
	if _, err := o.cw.Store(testnats.Context(t), first.writes[0], first.src); !errors.Is(err, softlimit.ErrRefused) {
		t.Fatalf("the waiting copy stored again past the soft limit: %v, want it refused", err)
	}
	marker := store.Marker{Kind: native.GapKindRepositoryWithheld, Mailbox: mailbox, Gap: first.src.Position()}
	if _, err := o.cw.StoreMarker(testnats.Context(t), marker); !errors.Is(err, softlimit.ErrRefused) {
		t.Fatalf("a marker past the soft limit: %v, want it refused", err)
	}
	if got := len(w.messagesOn(t, native.MailboxStream, mailbox)); got != held {
		t.Fatalf("the mailbox holds %d messages after the refused copy and marker, want the %d it held", got, held)
	}

	before := o.MailboxFence().Seq
	if err := o.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("the mailbox-fence replacement past the soft limit: %v; want it stored from the reserve", err)
	}
	if seqs, _ := w.fenceVersions(t, native.MailboxStream, native.MailboxFenceSubject(p)); len(seqs) != 1 || seqs[0] != o.MailboxFence().Seq || seqs[0] <= before {
		t.Fatalf("the mailbox fence holds versions at %v, want the replacement alone at the owner's %d, above %d", seqs, o.MailboxFence().Seq, before)
	}
	if got := w.checkpoint(t, p); got != sources[k-1].Seq {
		t.Fatalf("after the refusals and the fence replacement the checkpoint is at %d, want %d", got, sources[k-1].Seq)
	}

	w.purgeFiller(t, native.MailboxStream)
	awaitRoom(t, r.mailboxes)
	d.drain(t)
	if len(d.queue) != 0 {
		t.Fatalf("%d sources stay unsettled once capacity returned: the first refused with %v", len(d.queue), d.queue[0].refusal)
	}
	w.requireCopies(t, "once capacity returned", sid, ctx, all...)
	if got := w.checkpoint(t, p); got != sources[len(sources)-1].Seq {
		t.Fatalf("once capacity returned the checkpoint is at %d, want the last source, %d", got, sources[len(sources)-1].Seq)
	}
}

// Case 6 of the soft-limit check: with both streams past their soft limits, the owner of a
// partition stops right after its refresh stores a new version of its copy fence, before it
// deletes the one it replaced. A contender on another replica installs both fences from the
// reserves, the copy fence's two leftover versions deleted, and holds the partition within 15
// seconds of the stop, native delivery's takeover bound. It then stores a sender notice's settling
// copy in both of its session's contexts while the partition's ordinary copy waits unsettled, and
// that copy stores once capacity returns.
func TestATakeoverAtBothSoftLimitsInstallsBothFencesWithinFifteenSeconds(t *testing.T) {
	w := startWorld(t)
	const p, partitions = 0, 1
	ra := w.replica(t, 0, adapterSettings)
	a := ra.acquire(t, p, "replica-a")
	ad := w.newDriver(t, a, partitions, protocol.State{}, nil)
	sender, other := "ses_sender", "ses_other"
	for _, c := range []struct{ sid, ctx string }{{sender, ctxN(1)}, {sender, ctxN(2)}, {other, ctxN(1)}} {
		if registration := ad.take(t, w.registration(t, c.sid, c.ctx)); !registration.settled() {
			t.Fatalf("the registration of %s/%s below the soft limit is not stored: %v", c.sid, c.ctx, registration.refusal)
		}
	}
	installed, _ := w.fenceVersions(t, bus.Stream, native.CopyFenceSubject(p))
	if len(installed) != 1 {
		t.Fatalf("the copy fence holds versions at %v, want A's one", installed)
	}
	w.fill(t, bus.Stream, 96<<10)
	w.fill(t, native.MailboxStream, 96<<10)
	rb := w.replica(t, 1, adapterSettings)
	for _, writer := range []*softlimit.Writer{ra.mailboxes, ra.notifications, rb.mailboxes, rb.notifications} {
		awaitAlert(t, writer)
	}

	held := ra.proxy.Withhold("$JS.API.STREAM.MSG.DELETE."+bus.Stream, fmt.Sprintf(`{"seq":%d,`, installed[0]))
	refreshed := make(chan error, 1)
	go func() { refreshed <- a.RefreshFences(testnats.Context(t)) }()
	testwait.Until(t, "A's delete of the copy-fence version its refresh replaced, or the refresh's end", func() (int, bool) {
		select {
		case <-held.Held():
			return 0, true
		default:
		}
		return len(refreshed), len(refreshed) > 0
	})
	select {
	case <-held.Held():
	default:
		t.Fatalf("A's refresh past the soft limits ended before it stored its new copy-fence version: %v", <-refreshed)
	}
	if seqs, _ := w.fenceVersions(t, bus.Stream, native.CopyFenceSubject(p)); len(seqs) != 2 {
		t.Fatalf("A's stopped refresh left copy-fence versions at %v, want its first and its new one", seqs)
	}
	stopped := time.Now()
	ra.proxy.Cut()
	if err := testwait.Receive(t, "A's stopped refresh to end", refreshed); err == nil {
		t.Fatal("A's refresh completed with its connection cut")
	}

	b := rb.acquire(t, p, "replica-b")
	if took := time.Since(stopped); took > 15*time.Second {
		t.Fatalf("B held the partition %s after A stopped, past the 15-second takeover bound", took)
	}
	for _, fence := range []struct {
		stream, subject string
		of              func() store.Fence
	}{
		{bus.Stream, native.CopyFenceSubject(p), b.CopyFence},
		{native.MailboxStream, native.MailboxFenceSubject(p), b.MailboxFence},
	} {
		seqs, terms := w.fenceVersions(t, fence.stream, fence.subject)
		if len(seqs) != 1 || seqs[0] != fence.of().Seq || !slices.Equal(terms, []uint64{2}) {
			t.Fatalf("%s holds versions at %v of terms %v, want B's alone at %d, of term 2", fence.subject, seqs, terms, fence.of().Seq)
		}
	}

	bd := w.newDriver(t, b, partitions, ad.core.State(), nil)
	notice := bd.take(t, w.notice(t, sender))
	if !notice.settled() || len(notice.writes) != 2 {
		t.Fatalf("B's notice owes %d copies, stored %v, refused with %v; want one in each of its session's two contexts, both stored", len(notice.writes), notice.done, notice.refusal)
	}
	for _, ctx := range []string{ctxN(1), ctxN(2)} {
		w.requireCopies(t, "B's notice past the soft limit", sender, ctx, notice.src.Seq)
	}
	waiting := bd.take(t, w.directMail(t, other, 200))
	if waiting.settled() || !errors.Is(waiting.refusal, softlimit.ErrSoftLimit) {
		t.Fatalf("B's ordinary copy past the soft limit: stored %v, refused with %v; want it waiting, refused at the soft limit", waiting.done, waiting.refusal)
	}
	w.requireCopies(t, "B's waiting copy", other, ctxN(1))
	if got := w.checkpoint(t, p); got != notice.src.Seq {
		t.Fatalf("with B's ordinary copy waiting the checkpoint is at %d, want the notice's source, %d", got, notice.src.Seq)
	}

	w.purgeFiller(t, native.MailboxStream)
	w.purgeFiller(t, bus.Stream)
	awaitRoom(t, rb.mailboxes)
	bd.drain(t)
	w.requireCopies(t, "B's ordinary copy once capacity returned", other, ctxN(1), waiting.src.Seq)
	if got := w.checkpoint(t, p); got != waiting.src.Seq {
		t.Fatalf("once capacity returned the checkpoint is at %d, want %d", got, waiting.src.Seq)
	}
}

// A write is admitted by the bytes the stream stores for it: for a message with no header, one
// with a header of several values, and one of ENVOY_NOTIFICATIONS, StoredSize is the rise of the
// stream's stored bytes that its store makes, as the stream's leader answers them.
func TestAWriteIsAdmittedByTheBytesTheStreamStoresForIt(t *testing.T) {
	w := startWorld(t)
	for _, c := range []struct {
		name, stream, subject string
		header                natsgo.Header
		data                  []byte
	}{
		{"a message with no header", native.MailboxStream, mailboxOf(t, "ses_size", ctxN(1)), nil, body(1000)},
		{"a message with a header of several values", native.MailboxStream, mailboxOf(t, "ses_size", ctxN(2)),
			natsgo.Header{"Envoy-Test": {"a"}, native.HeaderNatsTTL: {native.FanoutCopyTTL}, "Envoy-Two": {"x", "yy"}}, body(300)},
		{"a message of ENVOY_NOTIFICATIONS", bus.Stream, contracts.AgentSubject(project, "ses_size"), natsgo.Header{"Envoy-Test": {"b"}}, body(10)},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := w.streamBytes(t, c.stream)
			ack, err := w.writer.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: c.subject, Header: c.header, Data: c.data})
			if err != nil || ack.Stream != c.stream || ack.Duplicate {
				t.Fatalf("store the message: %+v, %v; want it stored in %s", ack, err, c.stream)
			}
			if rise, want := w.streamBytes(t, c.stream)-before, softlimit.StoredSize(c.subject, c.header, c.data); rise != want {
				t.Fatalf("the store raised %s's bytes by %d, want StoredSize's %d", c.stream, rise, want)
			}
		})
	}
}
