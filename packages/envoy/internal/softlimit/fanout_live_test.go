//go:build natslive

// The tests of fan-out's writes through the admitter, on the rig of rig_live_test.go: each write
// kind's admission class, cases 1 and 6 of the soft-limit check, and the rows of the "Ordinary
// admission" table that run through a driver of fan-out's protocol core and copy writer.

package softlimit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func init() { fanoutRows = ordinaryAdmissionFanoutRows }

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

// ordinaryAdmissionFanoutRows are the sender-notice and agent-input rows of
// TestOrdinaryAdmissionDecidesEachCase, as subtests of its t.
func ordinaryAdmissionFanoutRows(t *testing.T) {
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
// authority writer's change and pass records and the retirement request are ordinary writes,
// refused with nothing stored; each fence record is a settling write from its stream's reserve,
// stored; and a sender notice's copy, the one session copy the protocol core marks settling, is
// stored. The registration confirmation, a settling row on the reservation catch-up's admission
// of the registration made, is a row whose writer waits for the shared builders of its key; it is
// skipped naming why.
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
	const confirmationHeld = "its writer, which writes the head key again with the registration's position before the owner applies the registration, is not written yet"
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
		"retirement request": {
			class: softlimit.Ordinary,
			write: func(t *testing.T) error {
				_, err := a.RequestRetirement(testnats.Context(t), sid, ctxN(1), 1)
				return err
			},
			held: func(t *testing.T) bool {
				return len(w.messagesOn(t, bus.Stream, native.RetirePrefix+">")) > 0
			},
		},
		"registration confirmation": {class: softlimit.Settling, heldBack: confirmationHeld},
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
