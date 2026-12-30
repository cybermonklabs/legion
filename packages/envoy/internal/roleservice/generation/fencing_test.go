package generation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/rolelease"
)

func TestABehindStartReadCannotRaiseOrServe(t *testing.T) {
	r := newRig()
	r.serving(t)
	stale := r.s.Cut()
	r.s.Skip(10)
	wrapped := &laggingStampStore{store: r.s, beforeStamp: func() { r.s.Lag(stale, 1) }}
	driver := r.driver(r.o, wrapped, r.mailbox, r.notifications)
	result, err := driver.Start(context.Background())
	must(t, err)
	if result.Answer != rolelease.StartReadAgain || result.Serving() {
		t.Fatalf("a stamp read below the leader fence answered %+v", result)
	}
	if writes := r.journal.Landed(); len(writes) != 0 {
		t.Fatalf("the behind attempt wrote %+v", writes)
	}
	for _, call := range r.o.Calls() {
		if call.Replace {
			t.Fatal("a behind stamp read raised the authority")
		}
	}
}

type laggingStampStore struct {
	*store
	beforeStamp func()
}

func (s *laggingStampStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	if key == rolelease.StampKey {
		s.beforeStamp()
	}
	return s.store.Get(ctx, key)
}

func TestATokenChangeAcrossTheOrderedStartReadsWritesNothing(t *testing.T) {
	r := newRig()
	copy := r.serving(t)
	wrapped := &changedObject{object: r.o, change: func() { r.o.Rollback(copy.Body) }}
	driver := r.driver(wrapped, r.s, r.mailbox, r.notifications)
	result, err := driver.Start(context.Background())
	must(t, err)
	if result.Answer != rolelease.StartNewAttempt || result.Serving() {
		t.Fatalf("mixed authority reads served %+v", result)
	}
	if writes := r.journal.Landed(); len(writes) != 0 {
		t.Fatalf("mixed authority reads wrote %+v", writes)
	}
}

type changedObject struct {
	*object
	reads  int
	change func()
}

func (o *changedObject) Read(ctx context.Context) (rolelease.GenerationCopy, error) {
	o.reads++
	if o.reads == 2 {
		o.change()
	}
	return o.object.Read(ctx)
}

func TestTheWritesServingSnapshotCannotBeReplacedByALaterAttempt(t *testing.T) {
	r := newRig()
	r.serving(t)
	before, err := r.d.Start(context.Background())
	must(t, err)
	after, err := r.d.Start(context.Background())
	must(t, err)
	if !after.Serving() || before.Copy.Token != after.Copy.Token {
		t.Fatal("the fixture did not restart on the same serving authority")
	}
	answer, err := r.d.RightToAnswer(context.Background(), before, r.s.LastSequence())
	must(t, err)
	if answer != rolelease.AnswerEndAttempt {
		t.Fatalf("a prior attempt borrowed the current attempt's stamp: %s", answer)
	}
}

func TestEveryMoveOperationUsesTheSuppliedContext(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	ctx := context.WithValue(context.Background(), contextKey{}, "attempt")
	checked := func(got context.Context) {
		if got.Value(contextKey{}) != "attempt" {
			t.Fatal("a generation operation discarded the supplied context")
		}
	}
	o := contextObject{Object: r.o, check: checked}
	s := contextStore{Store: r.s, check: checked}
	mail := contextMailbox{Mailbox: r.mailbox, check: checked}
	notes := contextNotifications{Notifications: r.notifications, check: checked}
	driver := r.driver(o, s, mail, notes)
	result, err := driver.Start(ctx)
	must(t, err)
	if !result.Serving() {
		t.Fatalf("the context-bound move did not serve: %+v", result)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := driver.Start(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled attempt started: %v", err)
	}
}

type contextKey struct{}

type contextObject struct {
	generation.Object
	check func(context.Context)
}

func (o contextObject) Read(ctx context.Context) (rolelease.GenerationCopy, error) {
	o.check(ctx)
	return o.Object.Read(ctx)
}

func (o contextObject) Replace(ctx context.Context, read rolelease.GenerationCopy, next rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	o.check(ctx)
	return o.Object.Replace(ctx, read, next)
}

func (o contextObject) Anchor(ctx context.Context, copy rolelease.GenerationCopy) (time.Time, error) {
	o.check(ctx)
	return o.Object.Anchor(ctx, copy)
}

type contextStore struct {
	generation.Store
	check func(context.Context)
}

func (s contextStore) Leader(ctx context.Context) (rolelease.LeaderRead, error) {
	s.check(ctx)
	return s.Store.Leader(ctx)
}

func (s contextStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	s.check(ctx)
	return s.Store.Get(ctx, key)
}

func (s contextStore) Absent(ctx context.Context, key string) (bool, error) {
	s.check(ctx)
	return s.Store.Absent(ctx, key)
}

func (s contextStore) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	s.check(ctx)
	return s.Store.List(ctx, filters...)
}

func (s contextStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	s.check(ctx)
	return s.Store.Apply(ctx, batch)
}

func (s contextStore) Info(ctx context.Context) (jsstore.BucketInfo, error) {
	s.check(ctx)
	return s.Store.Info(ctx)
}

type contextMailbox struct {
	generation.Mailbox
	check func(context.Context)
}

func (m contextMailbox) RecoveryRecord(ctx context.Context) (string, error) {
	m.check(ctx)
	return m.Mailbox.RecoveryRecord(ctx)
}

func (m contextMailbox) Info(ctx context.Context) (rolelease.MailboxInfo, error) {
	m.check(ctx)
	return m.Mailbox.Info(ctx)
}

func (m contextMailbox) Get(ctx context.Context, sequence uint64) (rolelease.MailboxCopy, error) {
	m.check(ctx)
	return m.Mailbox.Get(ctx, sequence)
}

func (m contextMailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	m.check(ctx)
	return m.Mailbox.Copies(ctx, subject, after, limit)
}

func (m contextMailbox) Publish(ctx context.Context, publication rolelease.Publish) (rolelease.Published, error) {
	m.check(ctx)
	return m.Mailbox.Publish(ctx, publication)
}

type contextNotifications struct {
	generation.Notifications
	check func(context.Context)
}

func (n contextNotifications) Subjects(ctx context.Context, filter string) ([]string, error) {
	n.check(ctx)
	return n.Notifications.Subjects(ctx, filter)
}
