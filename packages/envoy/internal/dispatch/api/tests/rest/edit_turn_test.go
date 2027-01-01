//go:build testhooks

package rest_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEditOfABusyIssueCountsFromItsArrivalWhetherItsDocumentIsOpenOrNot(t *testing.T) {
	t.Parallel()
	for _, document := range []struct {
		name string
		open bool
	}{{"open", true}, {"closed", false}} {
		t.Run(document.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			limits := process.store.Pool.TurnLimits()
			limits.Requests = 2
			process.store.Pool.SetTurnLimitsForTest(limits)
			turnProject(t, process.handler, "TEST")
			busy := turnIssue(t, process.handler, "TEST", "Busy", turnParagraphs(3))
			id := busy.PrimaryArtifactID
			if document.open {
				process.connectEditor(t, id)
			} else if err := process.documents.Evict(testwait.Context(t), id); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := process.documents.ArmLiveWritePause(id, docs.PauseBeforeLock); err != nil {
				t.Fatalf("arm the pause of an edit's load: %v", err)
			}
			release := func() (bool, error) { return process.documents.ReleaseLiveWritePause(id, docs.PauseBeforeLock) }
			testcleanup.Add(t, func() { _, _ = release() })
			holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
			var waiting []*turnCall
			for index := range limits.Requests {
				waiting = append(waiting, process.send(t, turnEdit(id, turnParagraph(index))))
				if places := process.awaitPlaces(t, "the edit to wait somewhere", waiting...); places.InMemory != index+1 {
					t.Errorf("behind a writer of their issue, of %d edits %s; want all in memory", index+1, places)
				}
				testwait.Eventually(t, "the edit to count among those that wait", func() bool {
					return process.store.Pool.WritersInMemoryForTest() == index+1
				})
			}
			refused := process.send(t, turnEdit(id, turnParagraph(2)))
			testwait.Receive(t, "the edit past the limit to be refused", refused.done)
			process.requireToldToTryAgain(t, refused, "issue "+busy.Key)
			if loaded, err := release(); err != nil || loaded {
				t.Errorf("an edit came to its load while another write had its issue: %v, %v", loaded, err)
			}
			holder.holds.release()
			requireTurnsSucceed(t, append(waiting, holder)...)
			text := testserver.DocumentMarkdown(t, process.handler, id)
			for index := range 3 {
				if stored := strings.Count(text, turnParagraph(index)+", edited"); stored != 1 && index < 2 || stored != 0 && index == 2 {
					t.Errorf("the edit of %s is stored %d times: %q", turnParagraph(index), stored, text)
				}
			}
			requireTurnsSucceed(t, process.send(t, refused.turnRequest))
		})
	}
}

func TestACommentIsStoredWhileAnEditOfItsIssueLoadsAndAnotherWaits(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Edited", turnParagraphs(2))
	id := issue.PrimaryArtifactID
	if err := process.documents.Evict(testwait.Context(t), id); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if err := process.documents.ArmLiveWritePause(id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("arm the pause of the first edit's load: %v", err)
	}
	release := func() (bool, error) { return process.documents.ReleaseLiveWritePause(id, docs.PauseBeforeLock) }
	testcleanup.Add(t, func() { _, _ = release() })
	first := process.send(t, turnEdit(id, turnParagraph(0)))
	if err := process.documents.AwaitLiveWriteParked(testwait.Context(t), id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("the first edit never came to load its document: %v", err)
	}
	second := process.send(t, turnEdit(id, turnParagraph(1)))
	if place := process.awaitPlaces(t, "the second edit to answer or to wait", second); place.InMemory != 1 {
		t.Errorf("while the first edit loads, the second is not in memory: %s", place)
	}
	process.requireAnswered(t, process.send(t, turnComment(issue.Key, "the comment")), "while one edit loads and another waits for it")
	if _, err := release(); err != nil {
		t.Fatalf("let the first edit's load end: %v", err)
	}
	requireTurnsSucceed(t, first, second)
	text := testserver.DocumentMarkdown(t, process.handler, id)
	for index := range 2 {
		if !strings.Contains(text, turnParagraph(index)+", edited") {
			t.Errorf("the edit of %s is not stored: %q", turnParagraph(index), text)
		}
	}
}
