//go:build testhooks

package docs

import (
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALateWriteOfAFormerExcerptHolderLeavesItsSuccessorsRetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		readable bool
	}{
		{"the deferral of a document it could not read", false},
		{"the clear of a document it recorded", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			documents := owedDocuments(t, database, 2)
			shared, last := documents[0], documents[1]
			failed := time.Now().Add(-time.Hour)
			if err := refs.DeferExcerptsAt(ctx, database.Pool, shared, 1, time.Minute, time.Hour, &failed); err != nil {
				t.Fatalf("defer the document at version 1: %v", err)
			}

			stalled, release := make(chan struct{}), make(chan struct{})
			stall := sync.OnceFunc(func() {
				close(stalled)
				<-release
			})
			releaseFormer := sync.OnceFunc(func() { close(release) })
			commits := storetest.NewCommitBetweenReads("commit")
			process := storetest.TracedStore(t, database, commits)
			var reads VersionedStore
			if !row.readable {
				reads = stallingReads{newUnreadableDocumentStore(process, shared), stall}
			}
			former := newExcerptService(t, process, reads)
			former.afterExcerptLock = func(artifactID string) {
				if artifactID == shared {
					commits.Arm(stall)
				}
			}
			formerWaits := observeExcerptLoop(t, former)
			testcleanup.Add(t, releaseFormer)
			testwait.Receive(t, "the former holder to stall before its write", stalled)
			if recorded := !isOwed(t, database, shared); recorded != row.readable {
				t.Fatalf("the former holder stalled with the document recorded %t, want %t: this test proves nothing of its write", recorded, row.readable)
			}

			dutytest.LoseLease(t, database.Pool, ReferenceExcerptLease)
			newer := nextVersionRow(t, database, shared, "# Document\n\nSee dispatch://CORE-1 again.\n")
			if _, err := database.Pool.Exec(ctx, `update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`, shared); err != nil {
				t.Fatalf("owe the mention of version %d: %v", newer, err)
			}
			deferred, resume := make(chan struct{}), make(chan struct{})
			holdSuccessor := sync.OnceFunc(func() {
				close(deferred)
				<-resume
			})
			resumeSuccessor := sync.OnceFunc(func() { close(resume) })
			successor := newExcerptService(t, database, newUnreadableDocumentStore(database, shared))
			successor.afterExcerptRead = func(artifactID string) {
				if artifactID == last {
					holdSuccessor()
				}
			}
			successorWaits := observeExcerptLoop(t, successor)
			testcleanup.Add(t, resumeSuccessor)
			testwait.Receive(t, "the successor to defer the document and read the one after it", deferred)
			if version, attempts := backoffAttempts(t, database, shared); version != newer || attempts != 1 {
				t.Fatalf("the successor's backoff = version %d, %d attempts; want version %d, 1 attempt", version, attempts, newer)
			}
			due := backoffRetryAt(t, database, shared)

			releaseFormer()
			if report := testwait.Receive(t, "the former holder's pass to end", formerWaits); !report.armed {
				t.Error("the former holder's loop holds no timer after the pass that lost its lease, want its next try for the lease")
			}
			resumeSuccessor()
			if report := testwait.Receive(t, "the successor's pass to end", successorWaits); !report.armed || !report.at.Equal(due) {
				t.Errorf("after the former holder's late write the successor's loop reports %+v, want a timer at %v", report, due)
			}
			if version, attempts := backoffAttempts(t, database, shared); version != newer || attempts != 1 {
				t.Errorf("after the former holder's late write the backoff = version %d, %d attempts; want the successor's version %d, 1 attempt", version, attempts, newer)
			}
		})
	}
}
