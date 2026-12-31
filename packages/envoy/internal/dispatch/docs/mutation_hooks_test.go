//go:build testhooks

package docs

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestNamedVersionCreditsNoAuthorOfAnEditMadeAfterItsForkRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	edited := false
	service.afterCaptureFork = func(room string) {
		if room == artifactID && !edited {
			edited = true
			editAsPeer(t, service, artifactID, replaceRun("First.", "First, bob."))
		}
	}
	named, err := service.NamedVersion(joined, artifactID, "checkpoint", agent)
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if !edited {
		t.Fatal("the named version never brought its fork up to date")
	}
	if !reflect.DeepEqual(named.Version.Authors, []model.Actor{agent}) {
		t.Fatalf("named version authors = %#v, want the agent alone: bob's edit is not in it", named.Version.Authors)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}

	service.afterCaptureFork = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, bob.\n\nSecond, agent.\n")
	latest := latestVersionNumber(t, service, artifactID)
	if latest != named.Version.Number+1 {
		t.Fatalf("latest version = %d, want %d, the one holding bob's edit", latest, named.Version.Number+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{bob}) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", latest, authors)
	}
}

func TestSnapshotCreditsAnEditMadeBetweenItsCreditBoundAndReadOnce(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	var release func()
	service.afterCaptureAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	snapshot, err := service.SnapshotVersion(joined, artifactID, alice)
	if err != nil {
		t.Fatalf("snapshot document: %v", err)
	}
	if !snapshot.Wrote || release == nil {
		t.Fatalf("snapshot = %#v, release=%t, want a version and the bound-to-read window", snapshot, release != nil)
	}
	if !reflect.DeepEqual(snapshot.Version.Authors, []model.Actor{alice, bob}) {
		t.Fatalf("snapshot authors = %#v, want alice and bob: the snapshot stored Bob's edit with his credit", snapshot.Version.Authors)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", snapshot.Version.Number, notice.lastEditor, named)
	}

	service.afterCaptureAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != snapshot.Version.Number {
		t.Fatalf("latest version = %d, want %d, which already holds Bob's edit", latest, snapshot.Version.Number)
	}
	const both = "First, alice.\n\nSecond, bob.\n"
	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{carol}) {
		t.Fatalf("version %d authors = %#v, want Carol alone: the snapshot listed Bob", latestVersionNumber(t, service, artifactID), authors)
	}
}
