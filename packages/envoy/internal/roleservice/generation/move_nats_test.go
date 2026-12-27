//go:build unix

package generation_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/importscan"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
	"github.com/sjawhar/envoy/topology"
)

const (
	laterStream = "facadefacadefacadefacadefacade00"
	otherRole   = "CORE.planner"
)

var errStopped = errors.New("the test stopped the attempt")

type hookedStore struct {
	generation.Store
	before func(rolelease.Batch) error
	listed func(filters []string)
}

func (s *hookedStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if s.before != nil {
		if err := s.before(batch); err != nil {
			return rolelease.Applied{}, err
		}
	}
	return s.Store.Apply(ctx, batch)
}

func (s *hookedStore) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	listing, err := s.Store.List(ctx, filters...)
	if s.listed != nil {
		s.listed(filters)
	}
	return listing, err
}

type unreadRecord struct{ generation.Mailbox }

func (unreadRecord) RecoveryRecord(context.Context) (string, error) {
	return "", errors.New("the mailbox stream's configuration gave no answer")
}

func (r *recoveryGapNATS) stores(t *testing.T) (*jsstore.Bucket, *jsstore.Mailbox, *jsstore.Mailbox) {
	t.Helper()
	conn := testnats.Connect(t, r.url, nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	bucket, err := jsstore.NewBucket(r.ctx, conn, rolelease.LeaseBucket)
	must(t, err)
	mail, err := jsstore.NewMailbox(r.ctx, conn, native.MailboxStream)
	must(t, err)
	notes, err := jsstore.NewMailbox(r.ctx, conn, bus.Stream)
	must(t, err)
	return bucket, mail, notes
}

func (r *recoveryGapNATS) identifyMailbox(t *testing.T, identity string, recovered bool) {
	t.Helper()
	info, err := r.stream.Info(r.ctx)
	must(t, err)
	cfg := info.Config
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	if recovered {
		cfg.Metadata[topology.RecoveryMetadataPrefix+identity] = `{"restored_through":0}`
	}
	_, err = r.js.UpdateStream(r.ctx, cfg)
	must(t, err)
}

func (r *recoveryGapNATS) serve(t *testing.T) generation.Result {
	t.Helper()
	bucket, mail, notes := r.stores(t)
	driver := r.driverOn(bucket, mail, notes)
	for range 5 {
		result, err := driver.Start(r.ctx)
		must(t, err)
		if result.Serving() {
			return result
		}
	}
	t.Fatal("five starts did not serve")
	return generation.Result{}
}

func (r *recoveryGapNATS) completeOf(t *testing.T, generation uint64) *rolelease.Complete {
	t.Helper()
	key, err := rolelease.CompleteKey(generation)
	must(t, err)
	entry, err := r.bucket.Get(r.ctx, key)
	if errors.Is(err, rolelease.ErrNotFound) {
		return nil
	}
	must(t, err)
	complete, err := rolelease.DecodeComplete(key, entry.Value)
	must(t, err)
	return &complete
}

func (r *recoveryGapNATS) note(t *testing.T, publish rolelease.Publish) uint64 {
	t.Helper()
	ack, err := r.notes.Publish(r.ctx, publish)
	must(t, err)
	return ack.Sequence
}

func (r *recoveryGapNATS) turn(t *testing.T, role string, turn rolelease.RoleTurn, after uint64) uint64 {
	t.Helper()
	publish, err := rolelease.RoleTurnWrite(roleturn.FenceSubject(role), turn, after)
	must(t, err)
	return r.note(t, publish)
}

func (r *recoveryGapNATS) leaseOf(t *testing.T, generation uint64, role string) rolelease.RoleRecord {
	t.Helper()
	record, err := rolelease.ReadRoleRecord(r.ctx, r.bucket, generation, role)
	must(t, err)
	return record
}

func (r *recoveryGapNATS) putLeaseOf(t *testing.T, lease rolelease.Lease) {
	t.Helper()
	key, err := lease.Key()
	must(t, err)
	value, err := rolelease.EncodeLease(lease)
	must(t, err)
	_, err = r.bucket.Apply(r.ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp(key, value)))
	must(t, err)
}

func (r *recoveryGapNATS) publishStored(t *testing.T, fixture *rig) rolelease.Published {
	t.Helper()
	copy := fixture.mail.Stored()[0]
	ack, err := r.mail.Publish(r.ctx, rolelease.Publish{
		Subject: copy.Subject, MsgID: copy.MsgID, PublicationID: copy.PublicationID, Headers: copy.Headers, Body: copy.Body,
	})
	must(t, err)
	return ack
}

func guardOf(t *testing.T, batch rolelease.Batch) *rolelease.Activating {
	t.Helper()
	if !slices.Contains(batch.Kinds, rolelease.WriteRecoveryGuard) {
		return nil
	}
	for _, op := range batch.Ops {
		if info, err := rolelease.ParseKey(op.Key); err != nil || info.Kind != rolelease.KindLease || op.Value == nil {
			continue
		}
		lease, err := rolelease.DecodeLease(op.Key, op.Value)
		must(t, err)
		if guard := lease.Activating; guard != nil && guard.Phase == rolelease.PhaseGuard {
			return guard
		}
	}
	return nil
}

func TestAMailboxReplacedDuringAMoveMakesTheNextStartMoveAgain(t *testing.T) {
	for at, kind := range map[string]rolelease.WriteKind{
		"after the start's reads": rolelease.WriteGenerationStamp, "before the complete write": rolelease.WriteGenerationComplete,
	} {
		t.Run(at, func(t *testing.T) {
			fixture := newRig()
			fixture.moving(t, 5)
			r := newRecoveryNATS(t, fixture)
			replaced := false
			store := &hookedStore{Store: r.bucket, before: func(batch rolelease.Batch) error {
				if !replaced && slices.Contains(batch.Kinds, kind) {
					replaced = true
					r.identifyMailbox(t, laterStream, false)
				}
				return nil
			}}
			first, err := r.driverOn(store, r.mail, r.notes).Start(r.ctx)
			if !replaced || err != nil && !errors.Is(err, rolelease.ErrStreamReplaced) {
				t.Fatalf("the first move answered %+v, %v with the mailbox replaced %t", first, err, replaced)
			}
			if complete := r.completeOf(t, 5); complete != nil && complete.MailboxStreamID != streams.Mailbox {
				t.Fatalf("generation 5 is complete over the mailbox %s, and its move began on %s", complete.MailboxStreamID, streams.Mailbox)
			}
			next := r.serve(t)
			if complete := r.completeOf(t, 6); next.Copy.Body.Generation != 6 || complete == nil || complete.MailboxStreamID != laterStream {
				t.Fatalf("the next start serves generation %d complete as %+v, want a move into 6 over the mailbox %s", next.Copy.Body.Generation, complete, laterStream)
			}
		})
	}
}

func TestOnlyARestoreSinceTheLastCompleteProvesThatTheLeasesWereKept(t *testing.T) {
	for name, row := range map[string]struct {
		before string
		unread bool
		kept   bool
	}{
		"the mailbox was restored":                                {before: gapOldStream, kept: true},
		"the mailbox was restored and its record gives no answer": {before: gapOldStream, unread: true},
		"nothing changed since an earlier restore":                {before: streams.Mailbox},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newRig()
			fixture.moving(t, 5)
			fixture.completeOver(t, 4, 0, rolelease.StreamIdentities{Lease: streams.Lease, Mailbox: row.before})
			r := newRecoveryNATS(t, fixture)
			r.identifyMailbox(t, streams.Mailbox, true)
			r.turn(t, role, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 5 * time.Second}, 0)
			var guard *rolelease.Activating
			store := &hookedStore{Store: r.bucket, before: func(batch rolelease.Batch) error {
				if guard = guardOf(t, batch); guard != nil {
					return errStopped
				}
				return nil
			}}
			var mail generation.Mailbox = r.mail
			if row.unread {
				mail = unreadRecord{r.mail}
			}
			result, err := r.driverOn(store, mail, r.notes).Start(r.ctx)
			if row.kept {
				must(t, err)
				if guard != nil || !result.Serving() {
					t.Fatalf("a recovery that a restore explains guards the role by %+v and answers %+v", guard, result)
				}
				return
			}
			if guard == nil || guard.Recovery == nil || guard.Recovery.Kept || !errors.Is(err, errStopped) {
				t.Fatalf("the recovery answers %+v, %v with the guard %+v, want one that counts as possible loss", result, err, guard)
			}
		})
	}
}

func TestACrashBeforeTheRolesAreReconstructedLeavesTheMoveIncomplete(t *testing.T) {
	fixture := newRig()
	fixture.moving(t, 8)
	fixture.publishSend(t, "orphan-publication", now)
	r := newRecoveryNATS(t, fixture)
	r.publishStored(t, fixture)
	for attempt := range 2 {
		var guard *rolelease.Activating
		bucket, mail, notes := r.stores(t)
		store := &hookedStore{Store: bucket, before: func(batch rolelease.Batch) error {
			if guard = guardOf(t, batch); guard != nil {
				return errStopped
			}
			return nil
		}}
		result, err := r.driverOn(store, mail, notes).Start(r.ctx)
		if guard == nil || !errors.Is(err, errStopped) {
			t.Fatalf("attempt %d answers %+v, %v and leaves the retained copy of %s with no lease", attempt+1, result, err, role)
		}
	}
	if complete := r.completeOf(t, 8); complete != nil {
		t.Fatalf("the move is complete as %+v before its role is reconstructed", complete)
	}
}

type lockstep struct {
	mu      sync.Mutex
	changed *sync.Cond
	waiting [2]bool
	done    [2]bool
	first   int
	order   []int
	writes  int
	lost    [2]int
}

func newLockstep() *lockstep {
	l := &lockstep{}
	l.changed = sync.NewCond(&l.mu)
	return l
}

func (l *lockstep) finish(replica int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done[replica] = true
	l.changed.Broadcast()
}

type lockstepStore struct {
	generation.Store
	steps   *lockstep
	replica int
}

func (s *lockstepStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	l, other := s.steps, 1-s.replica
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting[s.replica] = true
	for {
		if len(l.order) == 0 && l.waiting[s.replica] && (l.waiting[other] || l.done[other]) {
			l.order = []int{s.replica}
			if l.waiting[other] {
				l.order = []int{l.first, 1 - l.first}
				l.first = 1 - l.first
			}
			l.changed.Broadcast()
		}
		if len(l.order) > 0 && l.order[0] == s.replica {
			break
		}
		l.changed.Wait()
	}
	defer l.changed.Broadcast()
	l.waiting[s.replica], l.order = false, l.order[1:]
	if l.writes++; l.writes > 300 {
		return rolelease.Applied{}, errStopped
	}
	applied, err := s.Store.Apply(ctx, batch)
	if errors.Is(err, rolelease.ErrConditionFailed) {
		l.lost[s.replica]++
	}
	return applied, err
}

func TestTwoReplicasThatEachLoseAConditionBothEndTheMove(t *testing.T) {
	fixture := newRig()
	fixture.moving(t, 5)
	fixture.completeOver(t, 4, 0, rolelease.StreamIdentities{Lease: streams.Lease, Mailbox: gapOldStream})
	fixture.putLease(t, 4, rolelease.ProjectState{StreamID: gapOldStream, Handled: 88, Floor: 80, ExposedThrough: 88})
	var hashes []string
	for i := range uint64(4) {
		lost := storedSend(t, fmt.Sprintf("lost-%d", i), gapOldStream, 96+i)
		hashes = append(hashes, fixture.putRecord(t, 4, rolelease.AdmissionRecord{Send: &lost}))
	}
	r := newRecoveryNATS(t, fixture)
	r.identifyMailbox(t, streams.Mailbox, true)
	steps := newLockstep()
	type answer struct {
		result generation.Result
		err    error
	}
	answers := make(chan answer, 2)
	for replica := range 2 {
		bucket, mail, notes := r.stores(t)
		driver := r.driverOn(&lockstepStore{Store: bucket, steps: steps, replica: replica}, mail, notes)
		go func() {
			defer steps.finish(replica)
			for {
				result, err := driver.Start(r.ctx)
				if result.Serving() || result.Answer != rolelease.StartNewAttempt {
					answers <- answer{result, err}
					return
				}
			}
		}()
	}
	for range 2 {
		got := testwait.Receive(t, "a replica's end of the move", answers)
		if got.err != nil || !got.result.Serving() || got.result.Copy.Body.Generation != 5 {
			t.Fatalf("a replica ends with %+v, %v after %d writes of both", got.result, got.err, steps.writes)
		}
	}
	if steps.lost[0] == 0 || steps.lost[1] == 0 {
		t.Fatalf("the replicas lost %v conditions, want each to lose one", steps.lost)
	}
	for _, hash := range hashes {
		key := admissionKey(t, 5, hash)
		entry, err := r.bucket.Get(r.ctx, key)
		must(t, err)
		record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
		must(t, err)
		if decision := record.Send.Decision; decision == nil || decision.Reason != rolelease.NoticeLost {
			t.Fatalf("the lost send %s is decided as %+v", record.Send.PublicationID, decision)
		}
	}
}

func TestARecoveryWalksEachRoleThatOnlyOneSourceNames(t *testing.T) {
	for source, name := range map[string]func(t *testing.T, r *recoveryGapNATS){
		"a lease": func(t *testing.T, r *recoveryGapNATS) {
			r.putLeaseOf(t, rolelease.Lease{Generation: 3, Role: otherRole, Active: &rolelease.Active{
				Pair: rolelease.Pair{Generation: 3, Count: 2}, Side: rolelease.SideRoleService, Projects: map[string]rolelease.ProjectState{"CORE": {StreamID: gapOldStream}},
			}})
		},
		"an admission record": func(t *testing.T, r *recoveryGapNATS) {
			send := storedSend(t, "of-another-role", gapOldStream, 7)
			send.Role, send.Project = otherRole, "CORE"
			key := admissionKey(t, 3, rolelease.SendKeyHash(*send.Caller, send.PublicationID))
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &send})
			must(t, err)
			_, err = r.bucket.Apply(r.ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp(key, value)))
			must(t, err)
		},
		"a message on its mailbox": func(t *testing.T, r *recoveryGapNATS) {
			r.seed(t, native.RoleMailboxPrefix+otherRole, "a-marker")
		},
		"a message on its fence subject": func(t *testing.T, r *recoveryGapNATS) {
			r.turn(t, otherRole, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 5 * time.Second}, 0)
		},
	} {
		t.Run(source, func(t *testing.T) {
			fixture := newRig()
			fixture.restoredMailbox(t, 5)
			r := newRecoveryNATS(t, fixture)
			r.identifyMailbox(t, streams.Mailbox, true)
			name(t, r)
			key, err := rolelease.LeaseKey(5, otherRole)
			must(t, err)
			walked := false
			store := &hookedStore{Store: r.bucket, listed: func(filters []string) { walked = walked || slices.Equal(filters, []string{key}) }}
			result, err := r.driverOn(store, r.mail, r.notes).Start(r.ctx)
			must(t, err)
			if !result.Serving() || !walked {
				t.Fatalf("the recovery answers %+v and walked %s: %t", result, otherRole, walked)
			}
		})
	}
}

func TestARecoveryEndsWhereASourceOfRolesCannotBeRead(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, r *recoveryGapNATS){
		"a suspend record that no codec reads": func(t *testing.T, r *recoveryGapNATS) {
			_, err := r.js.Publish(r.ctx, "$KV."+rolelease.SuccessionBucket+".suspended."+session, []byte(`{}`))
			must(t, err)
		},
		"a succession bucket that gives no answer": func(t *testing.T, r *recoveryGapNATS) {
			must(t, r.js.DeleteStream(r.ctx, "KV_"+rolelease.SuccessionBucket))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newRig()
			fixture.restoredMailbox(t, 5)
			r := newRecoveryNATS(t, fixture)
			r.identifyMailbox(t, streams.Mailbox, true)
			spoil(t, r)
			result, err := r.driver.Start(r.ctx)
			if err == nil {
				t.Fatalf("the recovery went on with a shorter list of roles: %+v", result)
			}
			r.notReady(t, r.driver, result)
		})
	}
}

func TestTwoRolesOfOneNameEachRecoverTheirOwnMail(t *testing.T) {
	fixture := newRig()
	fixture.restoredMailbox(t, 5)
	fixture.putLease(t, 4, rolelease.ProjectState{StreamID: gapOldStream})
	fixture.publishSend(t, "for-infra", now)
	r := newRecoveryNATS(t, fixture)
	r.identifyMailbox(t, streams.Mailbox, true)
	r.publishStored(t, fixture)
	const twin = "CORE.reviewer"
	r.putLeaseOf(t, rolelease.Lease{Generation: 4, Role: twin, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 4, Count: 2}, Side: rolelease.SideRoleService, Projects: map[string]rolelease.ProjectState{"CORE": {StreamID: gapOldStream}},
	}})
	result, err := r.driver.Start(r.ctx)
	must(t, err)
	if !result.Serving() {
		t.Fatalf("the recovery of two roles of one name answers %+v", result)
	}
	for of, project := range map[string]string{role: "INFRA", twin: "CORE"} {
		if projects := r.leaseOf(t, 5, of).Authority().Projects; len(projects) != 1 || projects[project].StreamID != streams.Mailbox {
			t.Fatalf("%s recovered with the projects %+v, want its own %s", of, projects, project)
		}
	}
}

type hookedNotes struct {
	generation.Notifications
	read    func()
	publish func()
}

func (n *hookedNotes) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	copies, err := n.Notifications.Copies(ctx, subject, after, limit)
	if n.read != nil && len(copies) == 0 {
		n.read()
	}
	return copies, err
}

func (n *hookedNotes) Publish(ctx context.Context, publish rolelease.Publish) (rolelease.Published, error) {
	if n.publish != nil {
		n.publish()
	}
	return n.Notifications.Publish(ctx, publish)
}

func TestAHeldFenceNamesNoActivationThatEnded(t *testing.T) {
	const early, late = "ea41ea41ea41ea41ea41ea41ea41ea41", "1a7e1a7e1a7e1a7e1a7e1a7e1a7e1a7e"
	for _, held := range []string{"", "between its reads", "before its publish"} {
		t.Run("held "+held, func(t *testing.T) {
			r := newRecoveryNATS(t, newRig())
			activate := func(activation string) {
				r.putLeaseOf(t, rolelease.Lease{Generation: 5, Role: role, Activating: &rolelease.Activating{
					ActivationID: activation, Deadline: rolelease.RecordTime(now.Add(30 * time.Second)), Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
				}})
			}
			activate(early)
			before := r.turn(t, role, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 5 * time.Second}, 0)
			var once sync.Once
			overtake := func() {
				once.Do(func() {
					activate(late)
					r.turn(t, role, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: late}, before)
				})
			}
			notes, store := &hookedNotes{Notifications: r.notes}, &hookedStore{Store: r.bucket}
			switch held {
			case "between its reads":
				notes.read = overtake
				store.listed = func([]string) { overtake() }
			case "before its publish":
				notes.publish = overtake
			}
			log, err := generation.StoreFence(r.ctx, notes, store, 5, role, early, rolelease.FenceMove)
			stored, readErr := r.notes.Copies(r.ctx, roleturn.FenceSubject(role), 0, 16)
			must(t, readErr)
			last, readErr := rolelease.DecodeRoleTurn(stored[len(stored)-1].Body)
			must(t, readErr)
			if held == "" {
				must(t, err)
				if last.ActivationID != early || len(stored) != 2 || !log.Read || log.Last().Sequence != stored[1].Sequence {
					t.Fatalf("the fence of a standing activation is not the last message: %+v, read back as %+v", last, log)
				}
				again, err := generation.StoreFence(r.ctx, notes, store, 5, role, early, rolelease.FenceMove)
				must(t, err)
				if again.Last().Sequence != log.Last().Sequence {
					t.Fatalf("a fence that stands was stored again at %d", again.Last().Sequence)
				}
				return
			}
			if !errors.Is(err, rolelease.ErrActivationMismatch) || last.ActivationID != late {
				t.Fatalf("the held fence answers %v, and the last message names activation %q, want the later %s", err, last.ActivationID, late)
			}
		})
	}
}

func (r *recoveryGapNATS) fenced(t *testing.T, kept bool) string {
	t.Helper()
	const activation = "9a4d9a4d9a4d9a4d9a4d9a4d9a4d9a4d"
	r.putLeaseOf(t, rolelease.Lease{Generation: 8, Role: role, Activating: &rolelease.Activating{
		ActivationID: activation, Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(now),
		Recovery: &rolelease.RecoveryRef{Generation: 8, RecoveryID: "restore", Kept: kept},
	}})
	r.turn(t, role, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: activation}, 0)
	return activation
}

func TestAFencedRoleThatNothingProvesEndsWithNoLease(t *testing.T) {
	fixture := newRig()
	fixture.moving(t, 8)
	r := newRecoveryNATS(t, fixture)
	r.fenced(t, false)
	var phases []rolelease.ActivationPhase
	store := &hookedStore{Store: r.bucket, before: func(batch rolelease.Batch) error {
		for _, op := range batch.Ops {
			if strings.HasPrefix(op.Key, "lease.8.") && op.Value != nil {
				lease, err := rolelease.DecodeLease(op.Key, op.Value)
				must(t, err)
				phases = append(phases, lease.Activating.Phase)
			}
		}
		return nil
	}}
	result, err := r.driverOn(store, r.mail, r.notes).Start(r.ctx)
	must(t, err)
	if record := r.leaseOf(t, 8, role); !result.Serving() || !slices.Equal(phases, []rolelease.ActivationPhase{rolelease.PhaseUnleased}) || record.State != rolelease.RecordAbsent {
		t.Fatalf("the recovery answers %+v, wrote the phases %q and leaves the lease %s", result, phases, record.State)
	}
}

func TestAFencedRoleThatItsCopyProvesGetsItsLeaseMarkedAndCompleted(t *testing.T) {
	fixture := newRig()
	fixture.moving(t, 8)
	hash, _ := fixture.publishSend(t, "orphan-publication", now)
	r := newRecoveryNATS(t, fixture)
	stored := r.publishStored(t, fixture)
	activation := r.fenced(t, false)
	coverageKey := "kcov.8." + role
	coverage, err := rolelease.EncodeImportCoverage(coverageKey, rolelease.ImportCoverage{StreamID: streamID, First: 1, Upper: 1, StagedBy: activation})
	must(t, err)
	_, err = r.bucket.Apply(r.ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp(coverageKey, coverage)))
	must(t, err)
	marked := false
	store := &hookedStore{Store: r.bucket, before: func(batch rolelease.Batch) error {
		for _, op := range batch.Ops {
			if op.Key != "lease.8."+role || op.Value == nil {
				continue
			}
			lease, err := rolelease.DecodeLease(op.Key, op.Value)
			must(t, err)
			if lease.Active == nil || lease.Active.PendingImport != nil {
				continue
			}
			turns, err := r.notes.Copies(r.ctx, roleturn.FenceSubject(role), 0, 16)
			must(t, err)
			last, err := rolelease.DecodeRoleTurn(turns[len(turns)-1].Body)
			must(t, err)
			marked = marked || last.Kind == rolelease.TurnCommit && last.ActivationID == activation
			if !marked {
				return fmt.Errorf("the import is completed before its commit mark: %+v", last)
			}
		}
		return nil
	}}
	result, err := r.driverOn(store, r.mail, r.notes).Start(r.ctx)
	must(t, err)
	record := r.leaseOf(t, 8, role)
	if !result.Serving() || !marked || record.State != rolelease.RecordActive || record.Authority().PendingImport != nil {
		t.Fatalf("the recovery answers %+v with the commit marked %t and the lease %+v", result, marked, record)
	}
	key := admissionKey(t, 8, hash)
	entry, err := r.bucket.Get(r.ctx, key)
	must(t, err)
	rebuilt, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	must(t, err)
	if rebuilt.Send.Copy == nil || rebuilt.Send.Copy.Sequence != stored.Sequence {
		t.Fatalf("the proved role's copy at %d is rebuilt as %+v", stored.Sequence, rebuilt.Send)
	}
}

func TestACommittedImportIsMarkedThenRetiresItsOriginalThenEnds(t *testing.T) {
	fixture := newRig()
	fixture.moving(t, 8)
	r := newRecoveryNATS(t, fixture)
	subject := bus.KeptRoleSubject(role)
	sequence := r.note(t, rolelease.Publish{Subject: subject, MsgID: "dk-1:" + subject, Body: []byte(envelope)})
	original, err := r.notes.Get(r.ctx, sequence)
	must(t, err)
	action := rolelease.SendRecord{
		State: rolelease.SendStored, PublicationID: "pub-action", OriginSubject: "envoy.roles.v1.send.listener.listener-1",
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteListener, Caller: sendCaller(), Role: role, Project: project,
		Path: rolelease.PathAction, CreatedAt: now.Add(-3 * time.Hour), AnsweredAt: now.Add(-2 * time.Hour), Source: noticeSource(t),
		Copy:   &rolelease.StoredCopy{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt},
		Action: &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: subject, Envelope: envelope, MessageID: original.MsgID, Mode: rolelease.ModeOrdinary},
	}
	actionKey := admissionKey(t, 8, rolelease.SendKeyHash(*action.Caller, action.PublicationID))
	value, err := rolelease.EncodeAdmissionRecord(actionKey, rolelease.AdmissionRecord{Send: &action})
	must(t, err)
	_, err = r.bucket.Apply(r.ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp(actionKey, value)))
	must(t, err)
	activation := r.fenced(t, false)

	boundary := rolelease.StreamPosition{StreamID: streamID, Sequence: sequence + 1}
	census, err := importscan.Collect(r.ctx, r.notes, role, boundary)
	must(t, err)
	candidates, err := importscan.Assemble(r.ctx, r.notes, role, census, func(context.Context, string, uint64) {})
	must(t, err)
	listing, err := r.bucket.List(r.ctx)
	must(t, err)
	guard := r.leaseOf(t, 8, role)
	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 8, ActivationID: activation, Lease: guard, Candidates: candidates, Records: listing})
	must(t, err)
	if len(plans) != 1 {
		t.Fatalf("the kept original is planned as %+v", plans)
	}
	publish, err := plans[0].Copy(streams.Mailbox)
	must(t, err)
	ack, err := r.mail.Publish(r.ctx, publish)
	must(t, err)
	target := rolelease.StoredCopy{StreamID: ack.StreamID, Sequence: ack.Sequence, StoredAt: ack.StoredAt}
	decision, err := rolelease.DecideImport(8, plans[0].Candidate.Evidence, target)
	must(t, err)
	send := plans[0].Candidate.Send
	send.PublicationID = plans[0].PublicationID
	imported, err := decision.ImportedRecord(send)
	must(t, err)
	copies, err := r.mail.Copies(r.ctx, gapSubject(t), 0, 16)
	must(t, err)
	stage, err := decision.Batch(rolelease.ImportBatchInput{
		Lease: guard, ActivationID: activation, Key: admissionKey(t, 8, rolelease.ImportedKeyHash(imported.PublicationID)), Record: imported,
		Reads: rolelease.ImportStageRead{Read: true, Listing: listing, Mailbox: rolelease.StreamPosition{StreamID: ack.StreamID, Sequence: ack.Sequence}, Copies: copies},
	})
	must(t, err)
	_, err = r.bucket.Apply(r.ctx, stage)
	must(t, err)
	r.putLeaseOf(t, rolelease.Lease{Generation: 8, Role: role, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 8}, Side: rolelease.SideListener, LegacyConservative: true,
		Projects: map[string]rolelease.ProjectState{project: {StreamID: streams.Mailbox}},
		PendingImport: &rolelease.ImportDescriptor{
			ActivationID: activation, Boundary: boundary, LegacyBase: rolelease.LegacyBase{Revision: 1, Absent: true}, ScanID: storedNonce,
			Recovery: &rolelease.RecoveryRef{Generation: 8, RecoveryID: "restore"},
		},
	}})

	var order []string
	store := &hookedStore{Store: r.bucket, before: func(batch rolelease.Batch) error {
		turns, err := r.notes.Copies(r.ctx, roleturn.FenceSubject(role), 0, 16)
		must(t, err)
		last, err := rolelease.DecodeRoleTurn(turns[len(turns)-1].Body)
		must(t, err)
		if last.Kind == rolelease.TurnCommit && last.ActivationID == activation && !slices.Contains(order, "mark") {
			order = append(order, "mark")
		}
		for _, op := range batch.Ops {
			switch op.Key {
			case actionKey:
				record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
				must(t, err)
				if record.Send.Retired != nil {
					order = append(order, "retire")
				}
			case "lease.8." + role:
				lease, err := rolelease.DecodeLease(op.Key, op.Value)
				must(t, err)
				if lease.Active.PendingImport == nil && !slices.Contains(order, "end") {
					order = append(order, "end")
				}
			}
		}
		return nil
	}}
	result, err := r.driverOn(store, r.mail, r.notes).Start(r.ctx)
	must(t, err)
	if !result.Serving() || !slices.Equal(order, []string{"mark", "retire", "end"}) {
		t.Fatalf("the committed import ends as %+v in the order %q", result, order)
	}
	entry, err := r.bucket.Get(r.ctx, actionKey)
	must(t, err)
	record, err := rolelease.DecodeAdmissionRecord(actionKey, entry.Value)
	must(t, err)
	if retired := record.Send.Retired; retired == nil || retired.Sequence != target.Sequence || retired.StreamID != target.StreamID {
		t.Fatalf("the original's record is retired to %+v, want the imported copy at %d", retired, target.Sequence)
	}
}
