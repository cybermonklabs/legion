// Historical keyword and meaning paths share the same mutations here so reading present fields
// cannot hide behind different fixtures.
package api

import (
	"cmp"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Text and edit time need independent flags: a same-text edit changes a date filter without
// changing whether a retained meaning arm may use the old window.
type cutItem struct {
	name, kind, id, word string
	issue, document      string
	kept, since          bool
	edited               *time.Time

	onDocument, renamed            bool
	deleted, sameText, changedText bool
}

// stored is the kind the item's windows and keyword versions are stored under: a message is the
// comment with its id, so its blocks and versions are that comment's.
func (item cutItem) stored() string {
	if item.kind == "message" {
		return "comment"
	}
	return item.kind
}

// windowKind is the kind of embeddings the item's windows are (searchMeaningArmKinds).
func (item cutItem) windowKind() string {
	return searchMeaningArmKinds[item.stored()]
}

// owner is the owner key of the item's windows: an issue's key, a document's id, and a post's
// `<kind>/<id>` (refs.ItemKind.WindowOwnerKey).
func (item cutItem) owner() string {
	if item.kind == "issue" || item.kind == "document" {
		return item.id
	}
	return refs.ItemKind(item.stored()).WindowOwnerKey(item.id)
}

// Both paths need the same mutations: document/comment keyword hits retain historical names and
// text after renames and versions, while retained meaning hits must reject changed text without
// confusing a same-text edit's new timestamp with a new body. Each message is a moved post,
// written as the base writes one (baseIssueMessage), which the moved posts' arm finds by meaning
// at the cut as the comment with its id (searchAsOfMovedCommentArm); a comment this build wrote is
// found by its words alone at the cut.
func TestASearchAtACutReadsEachItemAsItStoodThen(t *testing.T) {
	t.Parallel()
	const project, title = "ASPT", "Chart the reef passages"
	w := newSearchAtCutWorld(t, project, title, "The chart's notes.")
	other := asOfIssue(t, w.handler, map[string]any{"project": project, "title": "Sound the outer bar", "spec": "The sounding notes."})
	restated := asOfIssue(t, w.handler, map[string]any{"project": project, "title": "Buoy the narrow channel", "spec": "The buoyage notes."})
	titles := map[string]string{w.issue: title, other.Key: other.Title, restated.Key: restated.Title}
	text := func(word string) string { return "The " + word + " is charted on the reef." }
	question := func(word string) string { return "Do we chart the " + word + "?" }
	names := map[string]string{}
	document := func(owner, name, word string) string {
		made := asOfUpload(t, w.handler, owner, name, "# Notes\n\n"+text(word)+"\n")
		names[made.ID] = made.Name
		return made.ID
	}
	items := []*cutItem{
		{name: "the issue retitled after the cut", kind: "issue", id: w.issue, word: "passages"},
		{name: "the issue that does not change", kind: "issue", id: other.Key, word: "outer", kept: true},
		{name: "the issue whose status changed after the cut", kind: "issue", id: restated.Key, word: "narrow", kept: true},
		{name: "the document that does not change", kind: "document", word: "soundingline", kept: true},
		{name: "the document renamed after the cut", kind: "document", word: "pilotline", kept: true, renamed: true},
		{name: "the document versioned after the cut", kind: "document", word: "tideline", kept: true},
		{name: "the document of the issue retitled after the cut", kind: "document", word: "beaconline", issue: w.issue, kept: true},
		{name: "the comment that does not change", kind: "comment", word: "lagoonward", kept: true},
		{name: "the comment edited before the cut", kind: "comment", word: "atollside", kept: true, since: true},
		{name: "the comment edited after the cut", kind: "comment", word: "breakerline", kept: true, changedText: true},
		{name: "the comment deleted after the cut", kind: "comment", word: "coralhead", deleted: true},
		{name: "the comment resolved after the cut", kind: "comment", word: "driftwood", kept: true},
		{name: "the comment edited after the cut to the same text", kind: "comment", word: "eddyline", kept: true, sameText: true},
		{name: "the comment on the issue that does not change", kind: "comment", word: "foreshore", issue: other.Key, kept: true},
		{name: "the document's comment that does not change", kind: "comment", word: "fathomline", kept: true, onDocument: true},
		{name: "the document's comment resolved after the cut", kind: "comment", word: "gullyside", kept: true, onDocument: true},
		{name: "the message that does not change", kind: "message", word: "harbourmouth", kept: true},
		{name: "the message edited before the cut", kind: "message", word: "inletward", kept: true, since: true},
		{name: "the message edited after the cut", kind: "message", word: "jettyside", changedText: true},
		{name: "the message deleted after the cut", kind: "message", word: "kelpbed", deleted: true},
		{name: "the message edited after the cut to the same text", kind: "message", word: "leewardly", kept: true, sameText: true},
		{name: "the message on the issue that does not change", kind: "message", word: "headland", issue: other.Key, kept: true},
		{name: "the ask that does not change", kind: "ask", word: "moorings", kept: true},
		{name: "the ask edited before the cut", kind: "ask", word: "narrowsway", kept: true, since: true},
		{name: "the ask edited after the cut", kind: "ask", word: "outcropping", changedText: true},
		{name: "the ask answered after the cut", kind: "ask", word: "passageway", changedText: true},
		{name: "the ask resolved after the cut", kind: "ask", word: "quayside", kept: true},
		{name: "the ask edited after the cut to the same wording", kind: "ask", word: "reefward", kept: true, sameText: true},
		{name: "the ask on the issue that does not change", kind: "ask", word: "shoalwater", issue: other.Key, kept: true},
	}
	named := map[string]*cutItem{}
	var handbook string
	for _, item := range items {
		named[item.name] = item
		if item.kind != "issue" && item.kind != "document" && item.issue == "" && !item.onDocument {
			item.issue = w.issue
		}
		if item.kind == "issue" {
			item.issue = item.id
		}
		switch {
		case item.kind == "issue":
		case item.kind == "document":
			owner := "/api/v1/projects/" + project
			if item.issue != "" {
				owner = "/api/v1/issues/" + item.issue
			}
			item.id = document(owner, item.word+".md", item.word)
			if item.renamed {
				handbook = item.id
			}
		case item.kind == "ask":
			item.id = createSearchAsk(t, w.handler, item.issue, question(item.word), "Yes", "No")
		case item.kind == "message":
			item.id = baseIssueMessage(t, w.database, item.issue, "alice", text(item.word))
		case item.onDocument:
			item.document = handbook
			item.id = decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+handbook+"/comments",
				map[string]any{"body": text(item.word)}, "alice")).ID
		default:
			item.id = decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+item.issue+"/comments",
				map[string]any{"body": text(item.word)}, "alice")).ID
		}
	}
	// embed maps every window each item holds to a vector of its own, above searchMeaningFloor, and
	// embeds them. The documents' windows are written by the block-index tick (windowOwedOwners).
	embed := func() {
		w.settle(t)
		windowOwedOwners(t, w.served.deps)
		for index, item := range items {
			embedWindowsAs(t, w.database, w.embedder, item.windowKind(), item.owner(), angledVector(0.9-0.01*float64(index), index+2))
		}
		processAllPending(t, w.database, w.embedder)
	}
	embed()
	for _, item := range items {
		if item.kind == "message" {
			requireMovedPostCopied(t, w.database, item.id)
		}
	}
	since := databaseCut(t, w.database)
	awaitDatabasePast(t, w.database, since.Time())

	// The edits between updated_since and the cut, each of a word of its own, and the windows of
	// their new text, embedded before the cut as the text it had then.
	for _, name := range []string{"the comment edited before the cut", "the message edited before the cut", "the ask edited before the cut"} {
		item := named[name]
		item.word += "cove"
		switch item.kind {
		case "comment":
			w.edit(t, "/api/v1/comments/"+item.id, text(item.word))
		case "message":
			w.edit(t, "/api/v1/messages/"+item.id, text(item.word))
		case "ask":
			asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+item.id, map[string]any{"question": question(item.word)}, "alice")
		}
	}
	embed()
	cut := w.cut(t)
	for _, item := range items {
		if item.kind != "comment" && item.kind != "message" {
			continue
		}
		if err := w.database.Pool.QueryRow(t.Context(), `select edited_at from `+item.stored()+`s where id = $1`, item.id).Scan(&item.edited); err != nil {
			t.Fatalf("read the edit time of %s at the cut: %v", item.name, err)
		}
	}
	awaitDatabasePast(t, w.database, cut.Time())

	// After the cut.
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"title": "Chart the outer passages", "status": "backlog"}, "alice")
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+restated.Key, map[string]any{"status": "backlog"}, "alice")
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/artifacts/"+handbook, map[string]any{"name": "harbour.md"}, "alice")
	asOfUpload(t, w.handler, "/api/v1/projects/"+project, names[named["the document versioned after the cut"].id], "# Notes\n\nThe tides are charted again.\n")
	w.edit(t, "/api/v1/comments/"+named["the comment edited after the cut"].id, text("seawall"))
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+named["the comment deleted after the cut"].id, nil, "alice")
	for _, name := range []string{"the comment resolved after the cut", "the document's comment resolved after the cut"} {
		asOfWrite(t, w.handler, http.MethodPost, "/api/v1/comments/"+named[name].id+"/resolve", nil, "alice")
	}
	w.edit(t, "/api/v1/comments/"+named["the comment edited after the cut to the same text"].id, text("eddyline"))
	w.edit(t, "/api/v1/messages/"+named["the message edited after the cut"].id, text("seawall"))
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+named["the message deleted after the cut"].id, nil, "alice")
	w.edit(t, "/api/v1/messages/"+named["the message edited after the cut to the same text"].id, text("leewardly"))
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+named["the ask edited after the cut"].id,
		map[string]any{"question": question("seawall")}, "alice")
	answerSearchAsk(t, w.handler, named["the ask answered after the cut"].id, map[string]any{"text": "Chart it at slack water."})
	asOfWrite(t, w.handler, http.MethodPost, "/api/v1/asks/"+named["the ask resolved after the cut"].id+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Charted by the survey."}, "alice")
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+named["the ask edited after the cut to the same wording"].id,
		map[string]any{"question": question("reefward")}, "alice")
	w.settle(t)
	recordEmbeddingProjectKeyFill(t, w.database, true)
	w.fill(t, cut)

	// Without these checks, a stale or unembedded window could explain a missing meaning hit.
	// Same-text edits must move edited_at so present and historical date filters disagree.
	for _, item := range items {
		var embedded, editedAfter, newestIsPresent, thenIsPresent bool
		if err := w.database.Pool.QueryRow(t.Context(), `
			with present as (
			  select case $5
			           when 'comment' then (select body from comments where id::text = $3)
			           when 'ask' then (select question || ' ' || ask_search_suffix(options, answer) from asks where id::text = $3)
			         end as body)
			select coalesce(bool_or(e.embedded_at <= $2), false),
			       coalesce((select edited_at > $2 from comments where id::text = $3), false)
			        or coalesce((select edited_at > $2 from asks where id::text = $3), false),
			       coalesce((select n.body = present.body from search_text_versions n, present
			         where n.kind = $5 and n.id = $3 order by n.event_seq desc limit 1), false),
			       coalesce((select n.body = present.body from search_text_versions n, present
			         where n.kind = $5 and n.id = $3 and n.started_at <= $2 order by n.event_seq desc limit 1), true)
			  from embeddings e where e.kind = $4 and split_part(e.id, '#', 1) = $1`,
			item.owner(), cut.Time(), item.id, item.windowKind(), item.stored()).Scan(&embedded, &editedAfter, &newestIsPresent, &thenIsPresent); err != nil {
			t.Fatalf("read the windows and the versions of %s: %v", item.name, err)
		}
		if !embedded && !item.deleted {
			t.Fatalf("%s has no window embedded at or before the cut: the fixture no longer gives the arm a window to test", item.name)
		}
		if item.sameText && !editedAfter {
			t.Fatalf("%s was not edited after the cut: its edit time is the case this test reads", item.name)
		}
		if item.changedText && (!newestIsPresent || thenIsPresent) {
			t.Fatalf("%s: its newest version holds its present text: %v, its version at the cut does: %v; want true and false",
				item.name, newestIsPresent, thenIsPresent)
		}
	}

	for _, scope := range []struct {
		name  string
		query url.Values
		kinds []string
		// meaning is whether the scope is a search by meaning, which finds a message as the moved
		// post it is; the keyword scopes hold the documents and comments of this build, and their
		// fixture flags say nothing of a message's words.
		meaning bool
	}{
		{"meaning naming the project", url.Values{"project": {project}}, []string{"issue", "ask", "message"}, true},
		{"meaning naming no project", url.Values{}, []string{"issue", "ask", "message"}, true},
		{"keywords naming the project", url.Values{"q": {"charted"}, "keywords_only": {"true"}, "kind": {"document", "comment"}, "project": {project}},
			[]string{"document", "comment"}, false},
		{"keywords naming no project", url.Values{"q": {"charted"}, "keywords_only": {"true"}, "kind": {"document", "comment"}},
			[]string{"document", "comment"}, false},
	} {
		t.Run(scope.name, func(t *testing.T) {
			search := func(more url.Values) searchAnswer {
				query := meaning(searchAtCutQuery)
				query.Set("limit", "50")
				maps.Copy(query, scope.query)
				maps.Copy(query, more)
				at := w.searchAt(t, query, cut)
				if at.Degraded != "" {
					t.Fatalf("the search at the cut for %s is degraded (%s)", query.Encode(), at.Degraded)
				}
				return at
			}
			at := search(nil)
			for _, item := range items {
				if !scope.meaning && item.kind == "message" {
					continue
				}
				hit := at.hit(item.stored(), item.id)
				if want := item.kept && slices.Contains(scope.kinds, item.kind); (hit != nil) != want {
					t.Errorf("the search at the cut finds %s: %t, want %t", item.name, hit != nil, want)
				}
				if hit == nil {
					continue
				}
				if !strings.Contains(hit.Snippet, item.word) {
					t.Errorf("%s at the cut has the snippet %q, which does not hold %q, a word of its text at the cut", item.name, hit.Snippet, item.word)
				}
				if item.issue == "" {
					document := cmp.Or(item.document, item.id)
					if hit.Owner.Kind != "document" || hit.Owner.ArtifactID != document || hit.Owner.Name != names[document] {
						t.Errorf("%s at the cut has the owner %+v, want the document %s with its name at the cut, %q", item.name, hit.Owner, document, names[document])
					}
				} else if hit.Owner.Kind != "issue" || hit.Owner.Key != item.issue || hit.Owner.Title != titles[item.issue] || hit.Owner.Status != model.IssueStatusTriage {
					t.Errorf("%s at the cut has the owner %+v, want the issue %s with its title and status at the cut, %q and %s",
						item.name, hit.Owner, item.issue, titles[item.issue], model.IssueStatusTriage)
				}
				if item.kind != "comment" && item.kind != "message" {
					continue
				}
				if hit.Author == nil || hit.Author.ID != "alice" {
					t.Errorf("%s at the cut has the author %+v, want alice", item.name, hit.Author)
				}
				if !sameInstant(hit.EditedAt, item.edited) {
					t.Errorf("%s at the cut has the edit time %v, want %v, its edit time at the cut", item.name, hit.EditedAt, item.edited)
				}
			}
			for _, narrowed := range []struct {
				name  string
				query url.Values
				finds func(*cutItem) bool
			}{
				{"updated_since " + since.String(), url.Values{"updated_since": {since.Time().Format(time.RFC3339Nano)}},
					func(item *cutItem) bool { return item.since }},
				{"the status every issue had at the cut", url.Values{"status": {model.IssueStatusTriage}},
					func(item *cutItem) bool { return item.kept && item.issue != "" }},
				{"the status two issues took after the cut", url.Values{"status": {"backlog"}},
					func(*cutItem) bool { return false }},
				{"alice's items", url.Values{"author": {"alice"}}, func(item *cutItem) bool { return item.kept }},
				{"bob's items", url.Values{"author": {"bob"}}, func(*cutItem) bool { return false }},
			} {
				answer := search(narrowed.query)
				for _, item := range items {
					if !scope.meaning && item.kind == "message" {
						continue
					}
					if found, want := answer.hit(item.stored(), item.id) != nil, narrowed.finds(item) && slices.Contains(scope.kinds, item.kind); found != want {
						t.Errorf("the search at the cut narrowed to %s finds %s: %t, want %t", narrowed.name, item.name, found, want)
					}
				}
			}
		})
	}
}
