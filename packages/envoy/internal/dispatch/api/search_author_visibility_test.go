package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	authoredWord  = "marigoldscope"
	authoredMeant = "wibbleflorp"
)

type searchAuthor struct {
	name, id, stored string
	hidden           bool
	issue            string
	items, meant     []string
}

func (a searchAuthor) wants(login string, items []string) []string {
	if a.hidden && login == "bob" {
		return nil
	}
	return items
}

func hideVaultFromBob(t *testing.T, handler http.Handler, database *store.Store, deps Deps) {
	t.Helper()
	createInteractionIssue(t, handler, "VAULT", "Private work", "Private notes.")
	seedMember(t, database, deps, "bob", "full", "")
	accessWrite(t, database, "VAULT's owner and visibility", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
}

func seedAuthoredItems(t *testing.T) (projectAccessFixture, []searchAuthor) {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{authoredWord: queryVector(), authoredMeant: queryVector()}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	database.TextVersionsReachMargin = asOfReachMargin
	hideVaultFromBob(t, handler, database, deps)
	createInteractionIssue(t, handler, "SIDE", "Shared work", "Shared notes.")
	createInteractionIssue(t, handler, "HOME", "Home work", "Home notes.")
	authors := []searchAuthor{
		{name: "a session of a hidden project", id: "session-vault", hidden: true,
			stored: `{"kind":"session","id":"session-vault","project":"VAULT"}`},
		{name: "a hidden project's daemon", id: "legion-daemon:VAULT", hidden: true,
			stored: `{"kind":"session","id":"legion-daemon:VAULT"}`},
		{name: "a session that a hidden project's daemon acts for", id: "session-acted", hidden: true,
			stored: `{"kind":"session","id":"session-acted","act":{"session":"legion-daemon:VAULT"}}`},
		{name: "a session of the items' project", id: "session-home", stored: `{"kind":"session","id":"session-home","project":"HOME"}`},
		{name: "a session of a project both readers see", id: "session-side", stored: `{"kind":"session","id":"session-side","project":"SIDE"}`},
		{name: "a session that names no project", id: "session-unscoped", stored: `{"kind":"session","id":"session-unscoped"}`},
	}
	posted := func(target string, body map[string]any) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, asOfWrite(t, handler, http.MethodPost, target, body, "alice")).ID
	}
	type window struct{ kind, owner string }
	var windows []window
	documents := make([]string, len(authors))
	for index := range authors {
		author := &authors[index]
		title, spec := fmt.Sprintf("The %s survey %d", authoredWord, index), "The "+authoredWord+" field notes."
		issue := asOfIssue(t, handler, map[string]any{"project": "HOME", "title": title, "spec": spec})
		embedder.vectors[issueEmbeddingText(title, spec)] = angledVector(0.9, 2)
		document := createProjectDocument(t, handler, "HOME", fmt.Sprintf("handbook-%d.md", index), "The "+authoredWord+" handbook.\n")
		documents[index] = document.Name
		onIssue, onDocument := "/api/v1/issues/"+issue.Key, "/api/v1/artifacts/"+document.ID
		remark := map[string]any{"body": "The " + authoredWord + " remark."}
		comments := []string{posted(onIssue+"/comments", remark), posted(onDocument+"/comments", remark)}
		question := map[string]any{"question": "Where is the " + authoredWord + "?"}
		asks := []string{posted(onIssue+"/asks", question), posted(onDocument+"/asks", question)}
		message := posted(onIssue+"/messages", remark)
		seedExec(t, database, "the stored authors", `
			with authored_issue as (update issues set created_by = $1::jsonb where key = $2),
			     authored_documents as (update artifacts set created_by = $1::jsonb where id = any($3::uuid[])),
			     authored_comments as (update comments set author = $1::jsonb where id = any($4::uuid[])),
			     authored_asks as (update asks set author = $1::jsonb where id = any($5::uuid[]))
			update messages set author = $1::jsonb where id = $6::uuid`,
			author.stored, issue.Key, []string{issue.PrimaryArtifactID, document.ID}, comments, asks, message)
		author.issue = issue.Key
		author.meant = []string{"issue " + issue.Key, "ask " + asks[0], "ask " + asks[1], "message " + message}
		author.items = append([]string{"document " + issue.PrimaryArtifactID, "document " + document.ID,
			"comment " + comments[0], "comment " + comments[1]}, author.meant...)
		slices.Sort(author.meant)
		slices.Sort(author.items)
		windows = append(windows, window{"document_block", issue.PrimaryArtifactID}, window{"document_block", document.ID},
			window{"comment_block", "comment/" + comments[0]}, window{"comment_block", "comment/" + comments[1]},
			window{"ask_part", "ask/" + asks[0]}, window{"ask_part", "ask/" + asks[1]}, window{"message_block", "message/" + message})
	}
	windowOwedOwners(t, deps)
	for _, window := range windows {
		embedWindowsAs(t, database, embedder, window.kind, window.owner, angledVector(0.9, 2))
	}
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	fixture := projectAccessFixture{handler: handler, database: database, served: served, cut: databaseCut(t, database)}
	fillTextVersionsPast(t, database, fixture.cut)
	for _, name := range documents {
		asOfUpload(t, handler, "/api/v1/projects/HOME", name, "The "+authoredWord+" handbook, revised.\n")
	}
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	drainThenAnalyze(t, context.Background(), database, "analyze")
	return fixture, authors
}

func (f projectAccessFixture) requireHits(t *testing.T, what, target, login string, want []string) {
	t.Helper()
	answer := f.search(t, target, login)
	slices.Sort(answer.hits)
	if !slices.Equal(answer.hits, want) || answer.total != len(want) || answer.reachable != len(want) || answer.degraded != "" {
		t.Errorf("%s, as %s: total %d, reachable %d, degraded %q and the hits %v; want %d, %d, not degraded and %v",
			what, login, answer.total, answer.reachable, answer.degraded, answer.hits, len(want), len(want), want)
	}
}

type authoredShape struct {
	name, path string
	query      url.Values
	meantAlone bool
}

func (f projectAccessFixture) requireAuthorNarrowing(t *testing.T, authors []searchAuthor, shapes []authoredShape, at func(string) string) {
	t.Helper()
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			of := func(author searchAuthor) []string {
				if shape.meantAlone {
					return author.meant
				}
				return author.items
			}
			query := url.Values{"q": {authoredWord}, "limit": {"50"}}
			if shape.meantAlone {
				query.Set("q", authoredMeant)
			}
			for key, values := range shape.query {
				query[key] = values
			}
			var every []string
			for _, author := range authors {
				every = append(every, of(author)...)
			}
			slices.Sort(every)
			for _, login := range []string{"bob", "alice"} {
				query.Del("author")
				f.requireHits(t, "a search by no author", at(shape.path+"?"+query.Encode()), login, every)
				for _, author := range authors {
					query.Set("author", author.id)
					f.requireHits(t, "a search by "+author.name, at(shape.path+"?"+query.Encode()), login, author.wants(login, of(author)))
				}
			}
		})
	}
	const path = "/api/v1/search/results"
	for _, login := range []string{"bob", "alice"} {
		for _, author := range authors {
			t.Run(author.name+" as "+login, func(t *testing.T) {
				query := url.Values{"q": {authoredWord}, "author": {author.id}, "keywords_only": {"true"}}
				for _, kind := range searchIndexedKinds {
					query.Set("kind", kind)
					f.requireHits(t, "the count of kind "+kind, at(path+"?"+query.Encode()), login,
						author.wants(login, itemsOfKind(author.items, kind)))
				}
				query.Del("kind")
				query.Set("limit", "3")
				query.Set("offset", "3")
				page, whole := f.search(t, at(path+"?"+query.Encode()), login), author.wants(login, author.items)
				if page.total != len(whole) || page.reachable != len(whole) || len(page.hits) != min(3, len(whole)) {
					t.Errorf("the second page: total %d, reachable %d, %d hits; want %d, %d and %d",
						page.total, page.reachable, len(page.hits), len(whole), len(whole), min(3, len(whole)))
				}
				for _, keywords := range []string{"true", "false"} {
					named := f.search(t, at(path+"?"+url.Values{"q": {author.issue}, "author": {author.id}, "keywords_only": {keywords}}.Encode()), login)
					if found, want := slices.Contains(named.hits, "issue "+author.issue), author.wants(login, author.items) != nil; found != want {
						t.Errorf("a search for the key %s finds its issue: %t, want %t", author.issue, found, want)
					}
				}
			})
		}
	}
}

func itemsOfKind(items []string, kind string) []string {
	return slices.DeleteFunc(slices.Clone(items), func(item string) bool { return !strings.HasPrefix(item, kind+" ") })
}

func TestASearchByAuthorFindsAndCountsOnlyItemsWhoseAuthorTheReaderMaySee(t *testing.T) {
	t.Parallel()
	f, authors := seedAuthoredItems(t)
	const v1, v2 = "/api/v1/search/results", "/api/v2/search-results"
	keywords, meaning := url.Values{"keywords_only": {"true"}}, url.Values{}
	home, both := url.Values{"project": {"HOME"}}, url.Values{"project": {"HOME", "SIDE"}}
	until := url.Values{"to": {"2999-01-01T00:00:00Z"}}
	of := func(parts ...url.Values) url.Values {
		all := url.Values{}
		for _, part := range parts {
			for key, values := range part {
				all[key] = values
			}
		}
		return all
	}
	f.requireAuthorNarrowing(t, authors, []authoredShape{
		{"the words of every project", v1, keywords, false},
		{"the words of one project", v1, of(keywords, home), false},
		{"the words of two projects", v2, of(keywords, both), false},
		{"the words in a date window", v2, of(keywords, until), false},
		{"the words of two projects in a date window", v2, of(keywords, both, until), false},
		{"words and meaning of every project", v1, meaning, false},
		{"words and meaning of one project", v1, home, false},
		{"the meaning alone of every project", v1, meaning, true},
		{"the meaning alone of one project", v1, home, true},
		{"the meaning alone of two projects", v2, both, true},
		{"the meaning alone in a date window", v2, until, true},
		{"the meaning alone of two projects in a date window", v2, of(both, until), true},
	}, func(target string) string { return target })
}

func TestASearchByAuthorAtAPastTimeFindsAndCountsOnlyItemsWhoseAuthorTheReaderMaySee(t *testing.T) {
	t.Parallel()
	f, authors := seedAuthoredItems(t)
	const v1 = "/api/v1/search/results"
	f.requireAuthorNarrowing(t, authors, []authoredShape{
		{"the words of every project", v1, url.Values{"keywords_only": {"true"}}, false},
		{"the words of one project", v1, url.Values{"keywords_only": {"true"}, "project": {"HOME"}}, false},
		{"words and meaning of every project", v1, url.Values{}, false},
		{"words and meaning of one project", v1, url.Values{"project": {"HOME"}}, false},
		{"the meaning alone of every project", v1, url.Values{}, true},
		{"the meaning alone of one project", v1, url.Values{"project": {"HOME"}}, true},
	}, func(target string) string { return withAsOf(t, target, f.cut) })
}

func TestTheReadWithoutTextsearchNarrowsByTheAuthorsTheReaderMaySee(t *testing.T) {
	t.Parallel()
	f, authors := seedAuthoredItems(t)
	for _, login := range []string{"bob", "alice"} {
		viewer, err := access.Resolve(t.Context(), f.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve %s: %v", login, err)
		}
		for _, author := range authors {
			t.Run(author.name+" as "+login, func(t *testing.T) {
				tx, err := f.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the read: %v", err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
				read, err := readBM25ForTest(t.Context(), tx, searchParameters{text: authoredWord, author: author.id,
					limit: searchDefaultLimit, who: model.BrowserActor(login), viewer: viewer, builtin: true}, SearchStatementBound)
				if err != nil {
					t.Fatalf("run the read: %v", err)
				}
				if read.path != searchBuiltinPath {
					t.Fatalf("the read took the path %q, want %q", read.path, searchBuiltinPath)
				}
				var items []string
				for index, id := range read.ids {
					items = append(items, read.kinds[index]+" "+id)
				}
				slices.Sort(items)
				if items = slices.Compact(items); !slices.Equal(items, author.wants(login, author.items)) {
					t.Errorf("the read holds %v, want %v", items, author.wants(login, author.items))
				}
			})
		}
	}
}

func TestASearchByAuthorAddsNoIssueWhoseAuthorTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{searchAddedIssues: true})
	hideVaultFromBob(t, handler, database, deps)
	issue := createInteractionIssue(t, handler, "HOME", "Falcon ledger upkeep", "Routine notes.").Key
	plan := uploadSearchDocument(t, handler, issue, "plan.md", "# Ledger\n\nThe "+authoredWord+" ledger.\n").ID
	seedExec(t, database, "the author of the issue, who names VAULT there",
		`update issues set created_by = '{"kind":"session","id":"session-shared","project":"VAULT"}' where key = $1`, issue)
	seedExec(t, database, "the author of the plan, who names no project there",
		`update artifacts set created_by = '{"kind":"session","id":"session-shared"}' where id = $1`, plan)
	drainThenAnalyze(t, context.Background(), database, "analyze search_items")
	f := projectAccessFixture{handler: handler}
	target := "/api/v1/search/results?" + url.Values{"q": {authoredWord}, "keywords_only": {"true"}}.Encode()
	for _, search := range []struct {
		name, target, login string
		want                []string
	}{
		{"by no author", target, "bob", []string{"document " + plan, "issue " + issue}},
		{"by the shared author", target + "&author=session-shared", "bob", []string{"document " + plan}},
		{"by the shared author", target + "&author=session-shared", "alice", []string{"document " + plan, "issue " + issue}},
	} {
		answer := f.search(t, search.target, search.login)
		slices.Sort(answer.hits)
		if !slices.Equal(answer.hits, search.want) {
			t.Errorf("a search %s, as %s, finds %v, want %v", search.name, search.login, answer.hits, search.want)
		}
	}
}
