//go:build testhooks

package rest_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func turnRebuild(artifactID, name string) turnRequest {
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/rebuild", body: map[string]any{}}
}

// If this test fails because it is brittle, delete it.
func TestAnUploadThatWaitedFindsItsDocumentByTheNameItHasThen(t *testing.T) {
	t.Parallel()
	const name = "Field notes"
	for _, test := range []struct {
		name   string
		token  bool
		answer int
		named  []string
	}{
		{"it makes a second document where it names no token", false, http.StatusCreated, []string{name, "Kept notes"}},
		{"it is refused where it names the token of the renamed one", true, http.StatusConflict, []string{"Kept notes"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			document := testserver.CreateProjectDocument(t, process.handler, "TEST", name, "alpha\n").ID
			request := turnUpload("/api/v1/projects/TEST", name, "beta\n")
			if test.token {
				request.body.(map[string]any)["precondition"] = apitest.UploadBase(t, process.handler, document)
			}
			rename := process.sendHeld(t, turnRename(document, "Kept notes"))
			upload := process.send(t, request)
			if place := process.awaitPlaces(t, "the upload to answer or to wait", upload); place.InMemory != 1 {
				t.Errorf("behind the rename of its document the upload is not in memory: %s", place)
			}
			rename.holds.release()
			requireTurnsSucceed(t, rename)
			testwait.Receive(t, "the upload to answer after the rename", upload.done)
			if upload.response.Code != test.answer {
				t.Errorf("the upload answered %s, want %d", upload.answer(), test.answer)
			}
			if code := apitest.RefusalCode(upload.response.Body.Bytes()); test.token && code != "PRECONDITION_FAILED" {
				t.Errorf("the upload was refused with %q, want PRECONDITION_FAILED", code)
			}
			var named []string
			if err := process.seen.Pool.QueryRow(testwait.Context(t), `select array_agg(name order by name) from artifacts where name in ($1, 'Kept notes')`,
				name).Scan(&named); err != nil || !slices.Equal(named, test.named) {
				t.Errorf("the documents are %q, %v: want %q", named, err, test.named)
			}
			if text := testserver.DocumentMarkdown(t, process.handler, document); text != "alpha\n" {
				t.Errorf("the renamed document holds %q, want what it held", text)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARebuildThatWaitedJudgesTheDocumentItFindsThen(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (process *turnProcess, busy model.Issue, document string) {
		process = newTurnProcessOf(t, storetest.Open(t), "turn-one", turnPoolSize, testserver.TestServerOptions{Rooms: roombus.None()})
		turnProject(t, process.handler, "TEST")
		busy = turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
		return process, busy, turnIssueDocument(t, process.handler, busy.Key, "broken.md", "beta\n")
	}
	t.Run("another rebuild repaired it", func(t *testing.T) {
		t.Parallel()
		process, busy, document := open(t)
		breakTurnDocument(t, process.seen, document)
		holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
		rebuilds := process.sendAll(t, []turnRequest{turnRebuild(document, "one rebuild"), turnRebuild(document, "the other rebuild")})
		if places := process.awaitPlaces(t, "both rebuilds to answer or to wait", rebuilds...); places.InMemory != 2 {
			t.Errorf("behind a writer of their issue the rebuilds are not both in memory: %s", places)
		}
		holder.holds.release()
		requireTurnsSucceed(t, holder)
		var answers []string
		for _, rebuild := range rebuilds {
			testwait.Receive(t, rebuild.name+" to answer", rebuild.done)
			answers = append(answers, strings.TrimSpace(http.StatusText(rebuild.response.Code)+" "+apitest.RefusalCode(rebuild.response.Body.Bytes())))
		}
		slices.Sort(answers)
		if want := []string{"Conflict DOCUMENT_LOADS", "OK"}; !slices.Equal(answers, want) {
			t.Errorf("the rebuilds answered %q, want %q", answers, want)
		}
	})
	t.Run("a removal took it", func(t *testing.T) {
		t.Parallel()
		process, busy, _ := open(t)
		document := apitest.EmptyDocument(t, process.handler, busy.Key, "Draft notes").ID
		holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
		removal := process.send(t, turnRequest{name: "the removal", method: http.MethodDelete, target: "/api/v1/artifacts/" + document})
		if place := process.awaitPlaces(t, "the removal to answer or to wait", removal); place.InMemory != 1 {
			t.Errorf("behind a writer of its issue the removal is not in memory: %s", place)
		}
		rebuild := process.send(t, turnRebuild(document, "the rebuild"))
		if places := process.awaitPlaces(t, "the rebuild to answer or to wait", removal, rebuild); places.InMemory != 2 {
			t.Errorf("behind the removal the rebuild is not in memory: %s", places)
		}
		holder.holds.release()
		requireTurnsSucceed(t, holder, removal)
		testwait.Receive(t, "the rebuild to answer", rebuild.done)
		if code := apitest.RefusalCode(rebuild.response.Body.Bytes()); rebuild.response.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
			t.Errorf("the rebuild of a removed document answered %s, want 404 ARTIFACT_NOT_FOUND", rebuild.answer())
		}
	})
	t.Run("its editor left", func(t *testing.T) {
		t.Parallel()
		process, busy, document := open(t)
		process.connectEditor(t, document).CloseAndWait(t)
		breakTurnDocument(t, process.seen, document)
		holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
		rebuild := process.send(t, turnRebuild(document, "the rebuild"))
		if place := process.awaitPlaces(t, "the rebuild to answer or to wait", rebuild); place.InMemory != 1 {
			t.Errorf("behind a writer of its issue the rebuild is not in memory: %s", place)
		}
		if err := process.documents.Evict(testwait.Context(t), document); err != nil {
			t.Fatalf("close the room that the editor left: %v", err)
		}
		holder.holds.release()
		requireTurnsSucceed(t, holder, rebuild)
	})
}
