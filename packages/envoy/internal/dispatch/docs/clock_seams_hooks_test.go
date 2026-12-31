//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheSettleTimerFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	started := make(chan struct{}, 1)
	service.beforeSettleStart = func(room string) {
		if room != artifactID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	requireDueAt(t, fake, "the room's settlement after the write", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the room's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the room's settlement to start once the fake reached its timer", started)
}

func TestACreatedDocumentsSettlementFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')
	`); err != nil {
		t.Fatalf("create the test project: %v", err)
	}
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	project := "DOC"
	var created model.Artifact
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		created, _, err = CreateDocument(ctx, service, NewArtifact{
			Project: &project, RefPrefix: project, Slug: "asking-md", Name: "asking-md.md",
			CreatedBy: model.Actor{Kind: "user", ID: "alice"},
		}, "# Asks\n\n:::ask{#ship urgency=\"med\"}\nShip it?\n:::\n")
		return err
	}); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	if owed, err := settlementPending(context.Background(), database.Pool, created.ID); err != nil || !owed {
		t.Fatalf("the create of the document holding an ask block left a pending-settlement row = %t, %v: this test is for one that owes a settlement", owed, err)
	}
	started := make(chan struct{}, 1)
	service.beforeSettleStart = func(room string) {
		if room != created.ID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	service.ScheduleSettlement(created.ID)
	requireDueAt(t, fake, "the created document's settlement", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the created document's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the created document's settlement to start once the fake reached its timer", started)
}
