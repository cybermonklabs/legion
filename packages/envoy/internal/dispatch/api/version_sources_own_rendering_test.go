package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestVersionSourceOwnRenderingCarryGroup runs the own_rendering_carry group on its own.
func TestVersionSourceOwnRenderingCarryGroup(t *testing.T) {
	t.Parallel()
	versionSourceGroupOwnRenderingCarry(t)
}

// versionSourceGroupOwnRenderingCarry is the own_rendering_carry group: an upload whose bytes are
// this build's own rendering of the room, made under the write's lock, keeps the room, writes
// exactly the version it asks for, carries a qualifying approval to it and records the room's tree
// with that rendering as the version's source, whatever the predecessor comparison of the rendering
// with its parse says. A room that names one block id on two blocks is replaced and repaired, as
// the predecessor does. Any other bytes go to the predecessor comparison, and every refusal made
// before the comparison still refuses.
func versionSourceGroupOwnRenderingCarry(t *testing.T) {
	openings := []struct {
		name   string
		blocks func() []*pmdoc.Node
	}{
		{"two empty paragraphs before After", func() []*pmdoc.Node {
			return []*pmdoc.Node{sourceParagraph(), sourceParagraph(), sourceParagraph(sourceText("After"))}
		}},
		{"a hard-break-only paragraph before After", func() []*pmdoc.Node {
			return []*pmdoc.Node{sourceParagraph(sourceHardBreak()), sourceParagraph(sourceText("After"))}
		}},
	}

	t.Run("each lossy opening's own rendering keeps the room and carries the approval", func(t *testing.T) {
		t.Parallel()
		for _, opening := range openings {
			for _, checked := range []any{nil, false, true} {
				t.Run(fmt.Sprintf("%s, checked %v", opening.name, checked), func(t *testing.T) {
					t.Parallel()
					room := approvedOwnRendering(t, sourceList(sourceItem(checked, opening.blocks()...)))
					t.Logf("this build renders the room %q, and the predecessor comparison %s it", room.rendering, predecessorComparison(room.rendering, room.rendering))
					room.requireKept(t, room.upload(t, room.rendering))
				})
			}
		}
	})

	// The next three controls hold a room whose own rendering the predecessor comparison replaces,
	// so that only the rule keeps it: two empty paragraphs before After, in a checked item.
	replacedRoom := func() *pmdoc.Node { return sourceList(sourceItem(true, openings[0].blocks()...)) }

	t.Run("a nonqualifying approval stays behind a kept upload", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "OTHER", "An approval of other text", "Before.\n")
		approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
		room := ownRenderingRoom{handler: handler, database: database, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, approved: 1}
		room.peer = writeBrowserBlocks(t, documentService, room.artifactID, replacedRoom())
		room.held = peerTree(t, room.peer)
		room.rendering = documentMarkdown(t, handler, room.artifactID)
		t.Logf("this build renders the room %q, and the predecessor comparison %s it", room.rendering, predecessorComparison(room.rendering, room.rendering))
		number := room.requireVersion(t, room.upload(t, room.rendering))
		room.requireRoomHolds(t, room.held)
		room.requireSource(t, number, room.held, room.rendering)
		requireNoCarry(t, handler, room.artifactID, 1, "stale")
	})

	t.Run("a copy one byte away from the own rendering replaces the room", func(t *testing.T) {
		t.Parallel()
		room := approvedOwnRendering(t, replacedRoom())
		copied := room.rendering + "\n"
		if comparison := predecessorComparison(room.rendering, copied); comparison != "replaces" {
			t.Fatalf("the predecessor comparison %s %q in a room rendered %q; the control needs a copy it replaces", comparison, copied, room.rendering)
		}
		room.requireReplaced(t, copied)
	})

	t.Run("the earlier own rendering after a real content edit replaces the room", func(t *testing.T) {
		t.Parallel()
		room := approvedOwnRendering(t, replacedRoom())
		room.peer.edit(t, func(tree *pmdoc.Node) error {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type == "text" && node.Text == "After" {
					node.Text = "After, edited"
				}
				return true
			})
			return nil
		})
		room.peer.barrier(t)
		if edited := documentMarkdown(t, room.handler, room.artifactID); !strings.Contains(edited, "After, edited") {
			t.Fatalf("the room renders %q after its edit, want the edit in it", edited)
		}
		room.requireReplaced(t, room.rendering)
	})

	t.Run("the own rendering of a room that names one block id on two blocks replaces and repairs the room", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "REPEAT", "A room that repeats a block id", "Before.\n")
		repeated, err := pmdoc.Parse(ciCheckBlock("c1", renderedCheck) + "\n" + ciCheckBlock("c2", renderedCheck))
		if err != nil {
			t.Fatalf("parse the browser's document: %v", err)
		}
		repeated.Children[1].Attrs.BlockID = pmdoc.Some("c1")
		room := ownRenderingRoom{handler: handler, database: database, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID}
		room.peer = writeBrowserBlocks(t, documentService, room.artifactID, repeated.Children...)
		room.rendering = documentMarkdown(t, handler, room.artifactID)
		if room.rendering != repeatedCheckID {
			t.Fatalf("this build renders the room %q, want both check blocks named c1: %q", room.rendering, repeatedCheckID)
		}
		number := room.requireVersion(t, room.upload(t, room.rendering))
		row := readVersionSourceRow(t, database, room.artifactID, number)
		if row.markdown == nil {
			t.Fatalf("version %d stores no Markdown, want the repaired text, the second block's id minted: %q", number, mintedCheckID)
		}
		if stored := *row.markdown; mintedBlockIDs.ReplaceAllString(stored, "minted") != mintedCheckID {
			t.Fatalf("version %d stores %q, want the repaired text, the second block's id minted: %q", number, stored, mintedCheckID)
		}
		target := row.decodedSource(t)
		row.requireSourceOf(t, target)
		room.peer.barrier(t)
		if live := peerTree(t, room.peer); pmdoc.RepeatsABlockID(live) || !live.EqualWithBlockIDs(target) {
			liveJSON, _ := live.JSON()
			t.Fatalf("the room holds %s after the upload, want the repaired target %s", liveJSON, row.decodedSourceJSON(t))
		}
	})

	t.Run("the own rendering of a list item holding multiline HTML is still refused", func(t *testing.T) {
		t.Parallel()
		html := &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<pre>\ncode\n</pre>")}}}
		room := approvedOwnRendering(t, sourceList(sourceItem(nil, sourceParagraph(html))))
		t.Logf("this build renders the room %q, and the predecessor comparison %s it", room.rendering, predecessorComparison(room.rendering, room.rendering))
		if _, _, err := pmdoc.ParseWritten(room.rendering, room.held); !errors.Is(err, pmdoc.ErrBlockHTML) {
			t.Fatalf("the predecessor's parse of %q refuses with %v, want block HTML refused; the control needs bytes it refuses", room.rendering, err)
		}

		// The predecessor's refusal: the status and code a new document's upload of the same
		// bytes gets, and the class the replacement itself answers a refused parse with
		// (docs.ErrInvalidMarkdown, which carries the parse's own class as text alone), with
		// nothing written and the approval where it stood.
		seeded := sessionRequest(t, room.handler, http.MethodPost, "/api/v1/issues/"+room.issueKey+"/artifacts", map[string]any{
			"actor": sessionActor(), "name": "seeded.md", "content": room.rendering,
		})
		replaced := room.upload(t, room.rendering)
		want := apicode.InvalidMarkdown
		if replaced.Code != want.V1Status() || responseCode(t, replaced) != want.V1Name() ||
			seeded.Code != replaced.Code || responseCode(t, seeded) != responseCode(t, replaced) {
			t.Fatalf("the upload of the room's own rendering answered status=%d code=%q, and a new document of it status=%d code=%q; want both %d %q",
				replaced.Code, responseCode(t, replaced), seeded.Code, responseCode(t, seeded), want.V1Status(), want.V1Name())
		}
		agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
		if _, err := replaceDocumentText(room.database, room.documents, room.artifactID, room.rendering, agent); !errors.Is(err, docs.ErrInvalidMarkdown) {
			t.Fatalf("the replacement of the room by its own rendering answered %v, want the markdown refused", err)
		}
		if latest := latestVersionOf(t, room.database, room.artifactID); latest != room.approved {
			t.Fatalf("the refused upload left version %d latest, want %d", latest, room.approved)
		}
		room.requireRoomHolds(t, room.held)
		if read := readApproval(t, room.handler, room.artifactID); read.Approval == nil || read.Approval.State != "approved" ||
			read.Approval.Version == nil || *read.Approval.Version != room.approved || read.Approval.LatestVersion != room.approved {
			t.Fatalf("approval after the refused upload = %s, want approved at version %d, still the latest", describeApproval(read), room.approved)
		}
	})
}

// ownRenderingRoom is a document whose room a browser peer wrote, read as this build renders it.
// approved is the version of the approval the document stands at, 0 for none.
type ownRenderingRoom struct {
	handler              http.Handler
	database             *store.Store
	documents            *docs.Service
	issueKey, artifactID string
	peer                 *syncedPeer
	held                 *pmdoc.Node
	rendering            string
	approved             int
}

// approvedOwnRendering is an issue's spec whose room a browser peer wrote blocks into, with a
// qualifying approval anchor established at this build: a version this build wrote of the room,
// storing exactly its rendering of it, approved as the document's latest, with no edit since.
func approvedOwnRendering(t *testing.T, blocks ...*pmdoc.Node) ownRenderingRoom {
	t.Helper()
	documentService, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "OWN", "The own rendering", "Before.\n")
	room := ownRenderingRoom{handler: handler, database: database, documents: documentService, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID}
	room.peer = writeBrowserBlocks(t, documentService, room.artifactID, blocks...)
	room.held = peerTree(t, room.peer)
	named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+room.artifactID+"/versions", map[string]string{"summary": "The room as written"}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name a version of the room: status=%d body=%s", named.Code, named.Body.String())
	}
	room.approved = decodeBody[model.Version](t, named).Number
	room.rendering = documentMarkdown(t, handler, room.artifactID)
	if stored := readVersionSourceRow(t, database, room.artifactID, room.approved).markdown; stored == nil || *stored != room.rendering {
		t.Fatalf("version %d stores %v, want the room's rendering %q", room.approved, stored, room.rendering)
	}
	approveVersion(t, handler, room.artifactID, "alice", room.approved)
	return room
}

// predecessorComparison is what the predecessor's comparison makes of an upload of content into a
// room this build renders as rendering: whether the rendering of content's parse is the room's.
func predecessorComparison(rendering, content string) string {
	stored, err := docs.ReplacementRendering(content)
	switch {
	case err != nil:
		return "refuses"
	case stored == rendering:
		return "keeps"
	default:
		return "replaces"
	}
}

// upload uploads content as the spec's next version, as an agent does.
func (room ownRenderingRoom) upload(t *testing.T, content string) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, room.handler, http.MethodPost, "/api/v1/issues/"+room.issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec.md", "content": content, "precondition": uploadBase(t, room.handler, room.artifactID),
	})
}

// requireVersion requires uploaded to have written one version, the next, and nothing after it,
// and answers its number.
func (room ownRenderingRoom) requireVersion(t *testing.T, uploaded *httptest.ResponseRecorder) int {
	t.Helper()
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	number := decodeBody[uploadedArtifact](t, uploaded).Version.Number
	before := room.approved
	if before == 0 {
		before = 1
	}
	if latest := latestVersionOf(t, room.database, room.artifactID); number != latest || number != before+1 {
		t.Fatalf("the upload wrote version %d and left version %d latest, want exactly version %d written", number, latest, before+1)
	}
	return number
}

// requireRoomHolds requires the room, as a browser peer reads it once it holds everything the room
// sent, to hold want.
func (room ownRenderingRoom) requireRoomHolds(t *testing.T, want *pmdoc.Node) {
	t.Helper()
	room.peer.barrier(t)
	requireSameTree(t, "the room after the upload", peerTree(t, room.peer), want)
}

// requireSource requires version number to store markdown, and its source row, read by SQL, to be
// the written source of tree with that Markdown.
func (room ownRenderingRoom) requireSource(t *testing.T, number int, tree *pmdoc.Node, markdown string) {
	t.Helper()
	row := readVersionSourceRow(t, room.database, room.artifactID, number)
	if row.markdown == nil || *row.markdown != markdown {
		t.Fatalf("version %d stores %v, want %q", number, row.markdown, markdown)
	}
	row.requireSourceOf(t, tree)
}

// requireKept requires uploaded to have kept the room's tree, written exactly the next version
// storing the room's rendering, with the room's tree and that rendering as its source, and carried
// the approval to it.
func (room ownRenderingRoom) requireKept(t *testing.T, uploaded *httptest.ResponseRecorder) {
	t.Helper()
	number := room.requireVersion(t, uploaded)
	room.requireRoomHolds(t, room.held)
	room.requireSource(t, number, room.held, room.rendering)
	requireReviewCarriedWith(t, room.handler, room.artifactID, number, room.approved, restoreSentence(room.approved), nil)
}

// requireReplaced uploads content and requires it to have replaced the room: it writes the next
// version, whose source is the upload's accepted target, and the room, read just before the
// upload, now holds that target in place of what it held then.
func (room ownRenderingRoom) requireReplaced(t *testing.T, content string) {
	t.Helper()
	room.peer.barrier(t)
	before := peerTree(t, room.peer)
	number := room.requireVersion(t, room.upload(t, content))
	row := readVersionSourceRow(t, room.database, room.artifactID, number)
	target := row.decodedSource(t)
	row.requireSourceOf(t, target)
	room.peer.barrier(t)
	live := peerTree(t, room.peer)
	if !live.EqualWithBlockIDs(target) || live.Equal(before) {
		liveJSON, _ := live.JSON()
		beforeJSON, _ := before.JSON()
		t.Fatalf("the room holds %s after the upload, want the upload's target %s in place of %s", liveJSON, row.decodedSourceJSON(t), beforeJSON)
	}
}
