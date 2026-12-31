package docs

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAPageThatHoldsAStateGetsWhatItMissedInOneFrame(t *testing.T) {
	t.Parallel()
	for name, opened := range map[string]string{
		"a document of one paragraph": "Opened before the break.\n",
		"a blank document":            "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, opened)
			server := newTestServer(t, service)
			page := connectWriter(t, server.URL, artifactID, "alice")
			held := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(held, crdt.EncodeStateAsUpdateV1(page.Doc, nil), nil); err != nil {
				t.Fatalf("copy what the page holds: %v", err)
			}
			page.Close()

			agent := model.Actor{Kind: "session", ID: "the-agent"}
			for _, round := range []string{"first", "second"} {
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: nestedBlocks(round, 400)}}, agent, nil); err != nil {
					t.Fatalf("the agent's edit during the %s break: %v", round, err)
				}

				connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
				if err != nil {
					t.Fatalf("open the page's socket after the %s break: response=%v err=%v", round, response, err)
				}
				testcleanup.Add(t, func() { _ = connection.Close() })
				readToPong(t, connection, artifactID)
				writeHocuspocusFrame(t, connection, artifactID, hocuspocusSync, ygsync.EncodeSyncStep1(held))
				answer := answerFrames(t, readToPong(t, connection, artifactID))

				if len(answer) != 1 || answer[0].sync != ygsync.MsgSyncStep2 {
					t.Fatalf("the answer after the %s break is %d sync messages, want one SyncStep2, as the notes on the ygo pin in go.mod say", round, len(answer))
				}
				if answer[0].bytes <= stateFrameBytes {
					t.Fatalf("the answer after the %s break is %d bytes, want more than the %d of a first join's frame: a shorter one shows nothing", round, answer[0].bytes, stateFrameBytes)
				}
				if _, err := ygsync.ApplySyncMessage(held, answer[0].message, nil); err != nil {
					t.Fatalf("apply the answer after the %s break: %v", round, err)
				}
				room := service.srv.GetDoc(artifactID)
				if got, want := held.StateVector(), room.StateVector(); !maps.Equal(got, want) {
					t.Errorf("the page holds %v after the %s break, want the room's %v", got, round, want)
				}
				if got, want := renderedBy(t, held), renderedBy(t, room); got != want {
					t.Errorf("the page's document renders %d bytes after the %s break, want the room's %d", len(got), round, len(want))
				}
				_ = connection.Close()
			}
		})
	}
}

func nestedBlocks(name string, items int) string {
	var markdown strings.Builder
	for item := range items {
		fmt.Fprintf(&markdown, "- item %d\n", item)
	}
	markdown.WriteString("\n| a | b |\n| - | - |\n")
	for row := range items / 4 {
		fmt.Fprintf(&markdown, "| c%d | d%d |\n", row, row)
	}
	for block := range items / 8 {
		fmt.Fprintf(&markdown, "\n> Said %[2]d.\n\n:::callout{#%[1]s-note-%[2]d}\nMind %[2]d.\n:::\n\n"+
			":::ask{#%[1]s-ask-%[2]d urgency=\"low\" multiple=\"false\"}\nQuestion %[2]d?\n\n- Yes: do it\n- No: wait\n:::\n", name, block)
	}
	return markdown.String()
}
