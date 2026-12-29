package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASocketFindsPrivacyPreparationWithoutItsNoticeWithinTenSeconds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: fake, privacyAnswer: answer,
		liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	seedExec(t, database, "remove the later migration's preparation notice", `
		drop trigger if exists project_privacy_preparations_access_changed on project_privacy_preparations
	`)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		answer.Run(ctx, database)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the privacy check to stop", stopped)
	})
	due := fake.Now().Add(privacyanswer.RefreshEvery)
	fake.AwaitArmedAt(t, "the process's privacy check", due)
	epoch := rig.served.socketAccess.Epoch()
	seedExec(t, database, "prepare VAULT without a notice", `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('VAULT', 1, 'preparing', 'alice', now())
	`)
	if epochEnded(epoch) || !answer.HeldOpen() {
		t.Fatal("the preparation announced itself before the independent check")
	}
	began := fake.Now()
	fake.Set(due)
	testwait.Receive(t, "the independent check to retire the socket's access", epoch)
	if answer.HeldOpen() || fake.Now().Sub(began) > 10*time.Second {
		t.Fatalf("preparation found after %s with held-open answer=%t", fake.Now().Sub(began), answer.HeldOpen())
	}
}
