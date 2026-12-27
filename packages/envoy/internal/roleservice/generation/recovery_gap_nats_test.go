//go:build unix

package generation_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type recoveryGapNATS struct {
	ctx     context.Context
	url     string
	js      jetstream.JetStream
	object  *object
	bucket  *jsstore.Bucket
	mail    *jsstore.Mailbox
	notes   *jsstore.Mailbox
	stream  jetstream.Stream
	sources generation.Sources
	driver  *generation.Driver
}

func newRecoveryGapNATS(t *testing.T, descriptor bool) *recoveryGapNATS {
	t.Helper()
	fixture, _ := gapRig(t, descriptor)
	return newRecoveryNATS(t, fixture)
}

func newRecoveryNATS(t *testing.T, fixture *rig) *recoveryGapNATS {
	t.Helper()
	ctx := testnats.Context(t)
	url := testnats.URL(t)
	conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	must(t, err)
	for bucket, identity := range map[string]string{
		rolelease.LeaseBucket: streams.Lease, rolelease.SuccessionBucket: "5cc55cc55cc55cc55cc55cc55cc55cc5", bus.RoleClaimBucket: "c1a1c1a1c1a1c1a1c1a1c1a1c1a1c1a1",
	} {
		_, err = js.CreateStream(ctx, jetstream.StreamConfig{
			Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{bus.StreamIDMetadataKey: identity},
		})
		must(t, err)
	}
	_, err = js.Publish(ctx, "$KV."+bus.RoleClaimBucket+".OTHER.worker", []byte(`{"holder_session_id":"ses_other","claimed_at":1}`))
	must(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"},
		Storage: jetstream.MemoryStorage, AllowMsgTTL: true, Duplicates: rolelease.CopyWindow,
		Metadata: map[string]string{bus.StreamIDMetadataKey: streams.Mailbox},
	})
	must(t, err)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: []string{native.RoleDeadLetterPrefix + ">", bus.KeptTopicPrefix + ">"}, Storage: jetstream.MemoryStorage,
		Metadata: map[string]string{bus.StreamIDMetadataKey: streamID},
	})
	must(t, err)
	bucket, err := jsstore.NewBucket(ctx, conn, rolelease.LeaseBucket)
	must(t, err)
	listing, err := fixture.s.List(ctx)
	must(t, err)
	ops := make([]rolelease.KeyOp, 0, len(listing.Entries))
	for _, entry := range listing.Entries {
		ops = append(ops, rolelease.PutOp(entry.Key, entry.Value))
	}
	if len(ops) > 0 {
		_, err = bucket.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, ops...))
		must(t, err)
	}
	succession, err := jsstore.NewBucket(ctx, conn, rolelease.SuccessionBucket)
	must(t, err)
	claims, err := jsstore.NewBucket(ctx, conn, bus.RoleClaimBucket)
	must(t, err)
	mail, err := jsstore.NewMailbox(ctx, conn, native.MailboxStream)
	must(t, err)
	notes, err := jsstore.NewMailbox(ctx, conn, bus.Stream)
	must(t, err)
	r := &recoveryGapNATS{
		ctx: ctx, url: url, js: js, object: fixture.o, bucket: bucket, mail: mail, notes: notes, stream: stream, sources: sourcesOf(succession, claims),
	}
	r.driver = r.driverOn(bucket, mail, notes)
	return r
}

func (r *recoveryGapNATS) driverOn(bucket generation.Store, mail generation.Mailbox, notes generation.Notifications) *generation.Driver {
	return generation.New(r.object, bucket, mail, notes, r.sources, fixedClock{})
}

func (r *recoveryGapNATS) seed(t *testing.T, subject, id string) uint64 {
	t.Helper()
	copies, err := r.mail.Copies(r.ctx, subject, 0, 16)
	must(t, err)
	var predecessor uint64
	if len(copies) != 0 {
		predecessor = copies[len(copies)-1].Sequence
	}
	p := rolelease.NewPublish(rolelease.WriteLossMarker, subject, id, native.Headers{
		{Name: native.HeaderNatsMsgID, Value: id},
		{Name: native.HeaderMarker, Value: native.MarkerGap},
		{Name: native.HeaderGapKind, Value: native.GapKindLost},
		{Name: native.HeaderMailboxStreamID, Value: streamID},
		{Name: native.HeaderNatsTTL, Value: native.RoleCopyTTL},
	}, []byte(`{"nonce":"0123456789abcdef0123456789abcdef"}`))
	p, err = rolelease.BindRoleGapPredecessor(p, predecessor)
	must(t, err)
	ack, err := r.mail.Publish(r.ctx, p)
	must(t, err)
	if ack.Duplicate {
		t.Fatalf("the independent seed was a duplicate: %+v", ack)
	}
	return ack.Sequence
}

func (r *recoveryGapNATS) copy(t *testing.T, sequence uint64) rolelease.MailboxCopy {
	t.Helper()
	copy, err := r.mail.Get(r.ctx, sequence)
	must(t, err)
	raw, err := r.stream.GetMsg(r.ctx, sequence)
	must(t, err)
	if copy.Sequence != sequence || copy.StreamID != streamID || copy.Subject != raw.Subject || copy.MsgID != raw.Header.Get(native.HeaderNatsMsgID) ||
		!copy.StoredAt.Equal(raw.Time) || !slices.Equal(copy.Body, raw.Data) || !reflect.DeepEqual(copy.Headers.Map(), map[string][]string(raw.Header)) {
		t.Fatalf("the adapter did not return the actual server-stored marker: %+v / %+v", copy, raw)
	}
	return copy
}

func (r *recoveryGapNATS) notReady(t *testing.T, driver *generation.Driver, result generation.Result) {
	t.Helper()
	if result.Serving() {
		t.Fatalf("unverified real-store recovery served: %+v", result)
	}
	key, err := rolelease.CompleteKey(5)
	must(t, err)
	if _, err := r.bucket.Get(r.ctx, key); !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatalf("unverified real-store recovery completed: %v", err)
	}
	if _, ready := driver.State(); ready {
		t.Fatal("unverified real-store recovery published readiness")
	}
}

func (r *recoveryGapNATS) tail(t *testing.T, want uint64) {
	t.Helper()
	info, err := r.mail.Info(r.ctx)
	must(t, err)
	if info.LastSequence != want {
		t.Fatalf("the mailbox tail is %d, want %d with no extra marker", info.LastSequence, want)
	}
}

func TestRecoveryGapNATSBindsTheTargetSubjectsLeaderPredecessor(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r := newRecoveryGapNATS(t, descriptor)
			if target := r.seed(t, gapSubject(t), "target-seed"); target != 1 {
				t.Fatalf("the target seed is at %d, want 1", target)
			}
			if other := r.seed(t, native.RoleMailboxPrefix+"OTHER.worker", "other-seed"); other != 2 {
				t.Fatalf("the other subject seed is at %d, want 2", other)
			}
			result, err := r.driver.Start(r.ctx)
			must(t, err)
			if !result.Serving() {
				t.Fatalf("real-store recovery did not serve: %+v", result)
			}
			r.tail(t, 3)
			assertGapFrame(t, r.copy(t, 3), 1)
		})
	}
}

func TestRecoveryGapNATSBindsZeroForAFreshEmptyMailbox(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r := newRecoveryGapNATS(t, descriptor)
			result, err := r.driver.Start(r.ctx)
			must(t, err)
			if !result.Serving() {
				t.Fatalf("empty real-store recovery did not serve: %+v", result)
			}
			r.tail(t, 1)
			assertGapFrame(t, r.copy(t, 1), 0)
		})
	}
}

func TestRecoveryGapNATSRereadsAfterASameSubjectConditionConflict(t *testing.T) {
	r := newRecoveryGapNATS(t, true)
	r.seed(t, gapSubject(t), "target-seed")
	r.seed(t, native.RoleMailboxPrefix+"OTHER.worker", "other-seed")
	mailbox := &gapMailbox{Mailbox: r.mail}
	var attempts []rolelease.Publish
	conflicts := 0
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		attempts = append(attempts, p)
		if len(attempts) == 1 {
			r.seed(t, p.Subject, "racing-target-write")
		}
		ack, err := r.mail.Publish(ctx, p)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			conflicts++
			r.tail(t, 3)
		}
		return ack, err
	}
	r.driver = r.driverOn(r.bucket, mailbox, r.notes)
	result, err := r.driver.Start(r.ctx)
	must(t, err)
	if !result.Serving() || len(attempts) != 2 || conflicts != 1 {
		t.Fatalf("real conditional storage did not force one recovery retry: %+v, attempts %d, conflicts %d", result, len(attempts), conflicts)
	}
	if attempts[0].ExpectLastSubjectSequence == nil || *attempts[0].ExpectLastSubjectSequence != 1 || attempts[1].ExpectLastSubjectSequence == nil || *attempts[1].ExpectLastSubjectSequence != 3 ||
		attempts[0].MsgID != attempts[1].MsgID || !slices.Equal(attempts[0].Body, attempts[1].Body) {
		t.Fatalf("real-store recovery retry changed identity or failed to rebind: %+v", attempts)
	}
	r.tail(t, 4)
	assertGapFrame(t, r.copy(t, 4), 3)
}

func TestRecoveryGapNATSRecoversAStoredMarkerWhoseReplyWasLost(t *testing.T) {
	for _, descriptor := range []bool{true, false} {
		t.Run(map[bool]string{true: "descriptor", false: "scalar"}[descriptor], func(t *testing.T) {
			r := newRecoveryGapNATS(t, descriptor)
			r.seed(t, gapSubject(t), "target-seed")
			r.seed(t, native.RoleMailboxPrefix+"OTHER.worker", "other-seed")
			hold := testnats.StartReplyHold(t, r.url)
			conn := testnats.Connect(t, hold.URL(), nats.ReconnectBufSize(-1))
			t.Cleanup(conn.Close)
			bucket, err := jsstore.NewBucket(r.ctx, conn, rolelease.LeaseBucket)
			must(t, err)
			mail, err := jsstore.NewMailbox(r.ctx, conn, native.MailboxStream)
			must(t, err)
			notes, err := jsstore.NewMailbox(r.ctx, conn, bus.Stream)
			must(t, err)
			driver := r.driverOn(bucket, mail, notes)
			held := hold.Hold(gapSubject(t))
			type answer struct {
				result generation.Result
				err    error
			}
			answered := make(chan answer, 1)
			go func() {
				result, err := driver.Start(r.ctx)
				answered <- answer{result: result, err: err}
			}()
			select {
			case <-held.Withheld():
			case got := <-answered:
				t.Fatalf("recovery answered before the real marker acknowledgement was withheld: %+v, %v", got.result, got.err)
			case <-r.ctx.Done():
				t.Fatal(r.ctx.Err())
			}
			original := r.copy(t, 3)
			assertGapFrame(t, original, 1)
			r.notReady(t, driver, generation.Result{})
			hold.Cut()
			got := testwait.Receive(t, "the recovery whose stored marker acknowledgement was lost", answered)
			if !errors.Is(got.err, rolelease.ErrAnswerLost) {
				t.Fatalf("the real lost marker acknowledgement answered %+v, %v", got.result, got.err)
			}
			r.notReady(t, driver, got.result)
			r.seed(t, gapSubject(t), "after-lost-marker-reply")
			fresh := testnats.Connect(t, r.url, nats.ReconnectBufSize(-1))
			t.Cleanup(fresh.Close)
			bucket, err = jsstore.NewBucket(r.ctx, fresh, rolelease.LeaseBucket)
			must(t, err)
			mail, err = jsstore.NewMailbox(r.ctx, fresh, native.MailboxStream)
			must(t, err)
			notes, err = jsstore.NewMailbox(r.ctx, fresh, bus.Stream)
			must(t, err)
			driver = r.driverOn(bucket, mail, notes)
			result, err := driver.Start(r.ctx)
			must(t, err)
			if !result.Serving() || !reflect.DeepEqual(original, r.copy(t, 3)) {
				t.Fatalf("fresh real-store attempt changed or failed to reuse its stored marker: %+v", result)
			}
			r.tail(t, 4)
			if descriptor {
				lease, err := rolelease.ReadRoleRecord(r.ctx, bucket, 5, role)
				must(t, err)
				if retention := lease.Authority().Projects[project].Retention; retention == nil || retention.Through != 3 {
					t.Fatalf("restart rebased to the later tail rather than the actual marker: %+v", retention)
				}
			}
		})
	}
}

func TestRecoveryGapNATSVerifiesARealDuplicateWithItsPersistedScalarNonce(t *testing.T) {
	r := newRecoveryGapNATS(t, false)
	r.seed(t, gapSubject(t), "target-seed")
	r.seed(t, native.RoleMailboxPrefix+"OTHER.worker", "other-seed")
	mailbox := &gapMailbox{Mailbox: r.mail}
	var original rolelease.MailboxCopy
	var duplicate rolelease.Published
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		stored := p
		stored.Body = []byte(`{"nonce":"abcdef0123456789abcdef0123456789"}`)
		if slices.Equal(stored.Body, p.Body) {
			stored.Body = []byte(`{"nonce":"0123456789abcdef0123456789abcdef"}`)
		}
		ack, err := r.mail.Publish(ctx, stored)
		must(t, err)
		original = r.copy(t, ack.Sequence)
		predecessor := r.seed(t, p.Subject, "after-original-marker")
		rebound, err := rolelease.BindRoleGapPredecessor(p, predecessor)
		must(t, err)
		duplicate, err = r.mail.Publish(ctx, rebound)
		return duplicate, err
	}
	r.driver = r.driverOn(r.bucket, mailbox, r.notes)
	result, err := r.driver.Start(r.ctx)
	must(t, err)
	if !result.Serving() || !duplicate.Duplicate || duplicate.Sequence != 3 || duplicate.Sequence != original.Sequence || !reflect.DeepEqual(original, r.copy(t, 3)) {
		t.Fatalf("recovery did not preserve the real duplicate marker: %+v, ack %+v, stored %+v", result, duplicate, original)
	}
	r.tail(t, 4)
	assertGapFrame(t, original, 1)
}

func TestRecoveryGapNATSRejectsARealDuplicateFromAnotherSubject(t *testing.T) {
	r := newRecoveryGapNATS(t, false)
	r.seed(t, gapSubject(t), "target-seed")
	other := native.RoleMailboxPrefix + "OTHER.worker"
	r.seed(t, other, "other-seed")
	mailbox := &gapMailbox{Mailbox: r.mail}
	var duplicate rolelease.Published
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		wrong := p
		wrong.Subject = other
		wrong, err := rolelease.BindRoleGapPredecessor(wrong, 2)
		must(t, err)
		_, err = r.mail.Publish(ctx, wrong)
		must(t, err)
		duplicate, err = r.mail.Publish(ctx, p)
		return duplicate, err
	}
	r.driver = r.driverOn(r.bucket, mailbox, r.notes)
	result, err := r.driver.Start(r.ctx)
	if !errors.Is(err, rolelease.ErrRecoveryRefused) || !duplicate.Duplicate || duplicate.Sequence != 3 {
		t.Fatalf("the actual wrong-subject duplicate was not refused: %+v, ack %+v, err %v", result, duplicate, err)
	}
	r.notReady(t, r.driver, result)
	r.tail(t, 3)
}

func TestRecoveryNATSKeepsTheDecisionThatStoredEvidenceNames(t *testing.T) {
	send := storedSend(t, "gap-lost", gapOldStream, 99)
	subject, err := bus.KeptSessionSubject(project, session)
	must(t, err)
	for want, evidence := range map[rolelease.NoticeReason]rolelease.Publish{
		rolelease.NoticeExpired: senderNotice(t, send, subject, sessionLetter(t, send, "expired")),
		rolelease.NoticeRefused: refusalLetter(t, send, rolelease.RefusalFacts{Reason: "not_mine", Holder: "ses_01holder", Pair: rolelease.Pair{Generation: 4, Count: 9}}),
	} {
		t.Run(string(want), func(t *testing.T) {
			r := newRecoveryGapNATS(t, false)
			_, err := r.notes.Publish(r.ctx, evidence)
			must(t, err)
			result, err := r.driver.Start(r.ctx)
			must(t, err)
			key := admissionKey(t, 5, rolelease.SendKeyHash(*send.Caller, send.PublicationID))
			entry, err := r.bucket.Get(r.ctx, key)
			must(t, err)
			record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
			must(t, err)
			if decision := record.Send.Decision; !result.Serving() || decision == nil || decision.Reason != want {
				t.Fatalf("the real-store recovery decided %+v, want the stored evidence's %s", decision, want)
			}
		})
	}
}
