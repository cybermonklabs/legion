//go:build testhooks

package search_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type cutItem struct {
	name, kind, id, word string
	issue, document      string
	kept, since          bool
	edited               *time.Time

	onDocument, renamed            bool
	deleted, sameText, changedText bool
}

func (item cutItem) windowKind() string {
	return searchMeaningArmKinds[item.kind]
}

func (item cutItem) owner() string {
	if item.kind == "issue" || item.kind == "document" {
		return item.id
	}
	return refs.ItemKind(item.kind).WindowOwnerKey(item.id)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsEachItemAsItStoodThen(t *testing.T) {
	t.Parallel()
	const project, title = "ASPT", "Chart the reef passages"
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements}, project, title, "The chart's notes.")
	other := apitest.AsOfIssue(t, w.handler, map[string]any{"project": project, "title": "Sound the outer bar", "spec": "The sounding notes."})
	restated := apitest.AsOfIssue(t, w.handler, map[string]any{"project": project, "title": "Buoy the narrow channel", "spec": "The buoyage notes."})
	titles := map[string]string{w.issue: title, other.Key: other.Title, restated.Key: restated.Title}
	text := func(word string) string { return "The " + word + " is charted on the reef." }
	question := func(word string) string { return "Do we chart the " + word + "?" }
	names := map[string]string{}
	document := func(owner, name, word string) string {
		made := apitest.AsOfUpload(t, w.handler, owner, name, "# Notes\n\n"+text(word)+"\n")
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
			item.id = apitest.CreateSearchAsk(t, w.handler, item.issue, question(item.word), "Yes", "No")
		case item.kind == "message":
			item.id = apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+item.issue+"/messages",
				map[string]any{"body": text(item.word)}, "alice")).ID
		case item.onDocument:
			item.document = handbook
			item.id = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+handbook+"/comments",
				map[string]any{"body": text(item.word)}, "alice")).ID
		default:
			item.id = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+item.issue+"/comments",
				map[string]any{"body": text(item.word)}, "alice")).ID
		}
	}
	embed := func() {
		w.Settle(t)
		testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
		for index, item := range items {
			apitest.EmbedWindowsAs(t, w.database, w.embedder, item.windowKind(), item.owner(), apitest.AngledVector(0.9-0.01*float64(index), index+2))
		}
		apitest.ProcessAllPending(t, w.database, w.embedder)
	}
	embed()
	since := apitest.DatabaseCut(t, w.database)
	apitest.AwaitDatabasePast(t, w.database, since.Time())

	for _, name := range []string{"the comment edited before the cut", "the message edited before the cut", "the ask edited before the cut"} {
		item := named[name]
		item.word += "cove"
		switch item.kind {
		case "comment":
			w.Edit(t, "/api/v1/comments/"+item.id, text(item.word))
		case "message":
			w.Edit(t, "/api/v1/messages/"+item.id, text(item.word))
		case "ask":
			apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+item.id, map[string]any{"question": question(item.word)}, "alice")
		}
	}
	embed()
	cut := w.Cut(t)
	for _, item := range items {
		if item.kind != "comment" && item.kind != "message" {
			continue
		}
		if err := w.database.Pool.QueryRow(t.Context(), `select edited_at from `+item.kind+`s where id = $1`, item.id).Scan(&item.edited); err != nil {
			t.Fatalf("read the edit time of %s at the cut: %v", item.name, err)
		}
	}
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"title": "Chart the outer passages", "status": "backlog"}, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+restated.Key, map[string]any{"status": "backlog"}, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/artifacts/"+handbook, map[string]any{"name": "harbour.md"}, "alice")
	apitest.AsOfUpload(t, w.handler, "/api/v1/projects/"+project, names[named["the document versioned after the cut"].id], "# Notes\n\nThe tides are charted again.\n")
	w.Edit(t, "/api/v1/comments/"+named["the comment edited after the cut"].id, text("seawall"))
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+named["the comment deleted after the cut"].id, nil, "alice")
	for _, name := range []string{"the comment resolved after the cut", "the document's comment resolved after the cut"} {
		apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/comments/"+named[name].id+"/resolve", nil, "alice")
	}
	w.Edit(t, "/api/v1/comments/"+named["the comment edited after the cut to the same text"].id, text("eddyline"))
	w.Edit(t, "/api/v1/messages/"+named["the message edited after the cut"].id, text("seawall"))
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+named["the message deleted after the cut"].id, nil, "alice")
	w.Edit(t, "/api/v1/messages/"+named["the message edited after the cut to the same text"].id, text("leewardly"))
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+named["the ask edited after the cut"].id,
		map[string]any{"question": question("seawall")}, "alice")
	apitest.AnswerSearchAsk(t, w.handler, named["the ask answered after the cut"].id, map[string]any{"text": "Chart it at slack water."})
	apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/asks/"+named["the ask resolved after the cut"].id+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Charted by the survey."}, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+named["the ask edited after the cut to the same wording"].id,
		map[string]any{"question": question("reefward")}, "alice")
	w.Settle(t)
	w.Fill(t, cut)

	for _, item := range items {
		var embedded, editedAfter, newestIsPresent, thenIsPresent bool
		if err := w.database.Pool.QueryRow(t.Context(), `
			with present as (
			  select case $5
			           when 'comment' then (select body from comments where id::text = $3)
			           when 'message' then (select body from messages where id::text = $3)
			           when 'ask' then (select question || ' ' || ask_search_suffix(options, answer) from asks where id::text = $3)
			         end as body)
			select coalesce(bool_or(e.embedded_at <= $2), false),
			       coalesce((select edited_at > $2 from comments where id::text = $3), false)
			        or coalesce((select edited_at > $2 from messages where id::text = $3), false)
			        or coalesce((select edited_at > $2 from asks where id::text = $3), false),
			       coalesce((select n.body = present.body from search_text_versions n, present
			         where n.kind = $5 and n.id = $3 order by n.event_seq desc limit 1), false),
			       coalesce((select n.body = present.body from search_text_versions n, present
			         where n.kind = $5 and n.id = $3 and n.started_at <= $2 order by n.event_seq desc limit 1), true)
			  from embeddings e where e.kind = $4 and split_part(e.id, '#', 1) = $1`,
			item.owner(), cut.Time(), item.id, item.windowKind(), item.kind).Scan(&embedded, &editedAfter, &newestIsPresent, &thenIsPresent); err != nil {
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
	}{
		{"meaning naming the project", url.Values{"project": {project}}, []string{"issue", "ask", "message"}},
		{"meaning naming the project and messages alone", url.Values{"project": {project}, "kind": {"message"}}, []string{"message"}},
		{"meaning naming no project", url.Values{}, []string{"issue", "ask", "message"}},
		{"keywords naming the project", url.Values{"q": {"charted"}, "keywords_only": {"true"}, "kind": {"document", "comment"}, "project": {project}},
			[]string{"document", "comment"}},
		{"keywords naming no project", url.Values{"q": {"charted"}, "keywords_only": {"true"}, "kind": {"document", "comment"}},
			[]string{"document", "comment"}},
	} {
		t.Run(scope.name, func(t *testing.T) {
			asked := func(more url.Values) url.Values {
				query := meaning(searchAtCutQuery)
				query.Set("limit", "50")
				maps.Copy(query, scope.query)
				maps.Copy(query, more)
				return query
			}
			search := func(more url.Values) searchAnswer {
				query := asked(more)
				at := w.searchAt(t, query, cut)
				if at.Degraded != "" {
					t.Fatalf("the search at the cut for %s is degraded (%s)", query.Encode(), at.Degraded)
				}
				return at
			}
			at := search(nil)
			for _, item := range items {
				hit := at.hit(item.kind, item.id)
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
				if !apitest.SameInstant(hit.EditedAt, item.edited) {
					t.Errorf("%s at the cut has the edit time %v, want %v, its edit time at the cut", item.name, hit.EditedAt, item.edited)
				}
			}
			untouched := asof.IssueUnchangedAfter("present_issue", cut.Literal())
			sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+asked(nil).Encode(), cut), cut.String(),
				"page statements that take an untouched issue from its row",
				func(sql string) bool {
					return strings.Contains(sql, untouched) && !strings.Contains(sql, wordsStatement)
				},
				func(displaymodel.SearchResponse) string { return "" })
			sent.SQL = strings.ReplaceAll(sent.SQL, untouched, "true")
			owners := map[string]string{}
			for _, hit := range cutReadResponse(t, w.database, sent, 0).Results {
				if hit.Owner.Kind == "issue" {
					owners[hit.Owner.Key] = hit.Owner.Title + ", " + hit.Owner.Status
				}
			}
			want := map[string]string{w.issue: "Chart the outer passages, backlog", other.Key: titles[other.Key] + ", " + model.IssueStatusTriage}
			if slices.Contains(scope.kinds, "issue") {
				want[restated.Key] = titles[restated.Key] + ", backlog"
			}
			if !maps.Equal(owners, want) {
				t.Errorf("control: the statement that takes every issue from its row gives the owners %q, want each as it stands today, %q", owners, want)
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
					if found, want := answer.hit(item.kind, item.id) != nil, narrowed.finds(item) && slices.Contains(scope.kinds, item.kind); found != want {
						t.Errorf("the search at the cut narrowed to %s finds %s: %t, want %t", narrowed.name, item.name, found, want)
					}
				}
			}
		})
	}
}

// No route moves a text to another project. A stored version names its own project all the same, and
// the project is tested before the look for a newer version, so that look must not test it too: it
// would miss the version of the new project, and the old one would stand. The stored ends are of the
// item's versions in every project for the same reason.
func TestATextThatLeftItsProjectIsRankedOnlyWhereItStoodAtTheCut(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "LEFT", "The old home", "no word of it")
	joined := apitest.CreateInteractionIssue(t, w.handler, "JOINED", "The new home", "no word of it")
	const body = "the lantern keeper"
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/asks", map[string]any{"question": body}, "alice"))
	texts := []string{"ask " + ask.ID, "comment " + w.Comment(t, body), "message " + w.Message(t, body)}
	before := w.Cut(t)
	w.Fill(t, before)
	after := before.Time().Add(time.Hour)
	moved, err := w.database.Pool.Exec(t.Context(), `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select kind, id, $1, 'JOINED', event_id, event_seq + 1, $2, body, body_from, search
		from search_text_versions where kind || ' ' || id = any($3)`, joined.Key, after, texts)
	if err != nil || moved.RowsAffected() != int64(len(texts)) {
		t.Fatalf("move the texts to JOINED: %v, %v", moved, err)
	}
	ranked := func(at store.TextVersions, project string, change func(string) string) []string {
		t.Helper()
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "lantern keeper", Project: project, Limit: searchkit.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
		words, err := searchkit.SearchAsOfHeldWordsForTest(t.Context(), w.database.Pool, change(searchkit.SearchAsOfWordsQueryForTest(at, 0)), parameters)
		if err != nil {
			t.Fatalf("rank the texts of %q at %+v: %v", project, at, err)
		}
		var answer struct{ Standing []struct{ Kind, ID string } }
		if err := json.Unmarshal(words, &answer); err != nil {
			t.Fatal(err)
		}
		found := make([]string, 0, len(answer.Standing))
		for _, text := range answer.Standing {
			found = append(found, text.Kind+" "+text.ID)
		}
		slices.Sort(found)
		return found
	}
	asWritten := func(sql string) string { return sql }
	for _, at := range []struct {
		name, held, other string
		cut               time.Time
	}{{"before the move", "LEFT", "JOINED", before.Time()}, {"after the move", "JOINED", "LEFT", after}} {
		for _, versions := range []store.TextVersions{{Cut: at.cut}, {Cut: at.cut, EndsMissing: true}} {
			if found := ranked(versions, at.held, asWritten); !slices.Equal(found, texts) {
				t.Errorf("%s a search of %s, ends missing %t, ranks %v, want %v", at.name, at.held, versions.EndsMissing, found, texts)
			}
			if found := ranked(versions, at.other, asWritten); len(found) != 0 {
				t.Errorf("%s a search of %s, ends missing %t, ranks %v, want none: they stood in %s", at.name, at.other, versions.EndsMissing, found, at.held)
			}
		}
	}
	const newer = "l.id = v.id and l.event_seq > v.event_seq"
	control := func(sql string) string {
		if !strings.Contains(sql, newer) {
			t.Fatalf("the statement holds no look for a newer version of the form %q", newer)
		}
		return strings.ReplaceAll(sql, newer, newer+" and l.project_key = v.project_key")
	}
	if found := ranked(store.TextVersions{Cut: after, EndsMissing: true}, "LEFT", control); !slices.Equal(found, texts) {
		t.Errorf("the control, whose look for a newer version tests the project too, ranks %v in LEFT after the move, want the texts that left it, %v", found, texts)
	}
}
