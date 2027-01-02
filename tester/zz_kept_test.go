//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzID(t *testing.T, body []byte) string {
	t.Helper()
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &read); err != nil || read.ID == "" {
		t.Fatalf("decode an id: %v: %s", err, body)
	}
	return read.ID
}

var zzRetiredIndexOfMain = regexp.MustCompile(`"message":"dispatch: an index build failed","index":"public\.(embeddings_window_unembedded_since|embeddings_window_embedded_since|embeddings_dead_model)","table":"public\.embeddings","sqlstate":"42703","error":".*column \\"dead(_model)?\\" does not exist`)

var zzDroppedTableOfMain = regexp.MustCompile(`"message":"dispatch: an index build failed","index":"public\.ci_merged_head_runs_pull_request","table":"public\.ci_merged_head_runs","sqlstate":"42P01","error":"migration 20261227152200_ci_merged_head_runs_pull_request\.up\.sql: ERROR: relation \\"public\.ci_merged_head_runs\\" does not exist \(SQLSTATE 42P01\)"`)

var zzParagraph = regexp.MustCompile(`Paragraph [a-z]+load[0-9]+x[0-9]+`)

// zzParagraphs answers the whole paragraphs of a load in a document's text, so that "0x1" is not found in "0x10".
func zzParagraphs(text string) map[string]bool {
	found := map[string]bool{}
	for _, paragraph := range zzParagraph.FindAllString(text, -1) {
		found[paragraph] = true
	}
	return found
}

func zzMissing(t *testing.T, processes map[string]*dispatchProcess) {
	t.Helper()
	for name, p := range processes {
		known, dropped := 0, 0
		for line := range strings.SplitSeq(p.Output.String(), "\n") {
			if strings.Contains(name, "older") && zzRetiredIndexOfMain.MatchString(line) {
				known++
				continue
			}
			if strings.Contains(name, "older") && zzDroppedTableOfMain.MatchString(line) {
				dropped++
				continue
			}
			for _, mark := range []string{"does not exist", "SQLSTATE 42P01", "SQLSTATE 42703", "SQLSTATE 42883", "SQLSTATE 42704", "permission denied", "SQLSTATE 42501", `"42501"`, `"42P01"`, `"42703"`, `"42883"`, `"42704"`} {
				if strings.Contains(line, mark) {
					t.Errorf("the log of %s names a missing thing (%s): %s", name, mark, line)
				}
			}
		}
		if dropped > 0 {
			t.Logf("MAIN: %s logs %d failed builds of the one index of ci_merged_head_runs, the table that #22353 drops", name, dropped)
		}
		if known > 0 {
			t.Logf("MAIN: %s logs %d failed builds of the three indexes whose columns #20677 removes (search.md says so)", name, known)
		}
	}
}

func zzMessageLists(t *testing.T, p *dispatchProcess, issue, word string) string {
	t.Helper()
	var lists []string
	for _, list := range []string{"messages", "comments"} {
		if strings.Contains(string(getJSON(t, p, "/api/v1/issues/"+issue+"/"+list, nil)), word) {
			lists = append(lists, list)
		}
	}
	return strings.Join(lists, " and ")
}

func zzProcesses(t *testing.T, ctx context.Context, builds *twoBuilds, when string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(ctx, `select left(s.commit, 12)
		|| ' barriers=' || (select count(*) from server_process_mergeable_barriers x where x.instance = s.instance)
		|| ' excerpts=' || (select count(*) from server_process_excerpts_owed_by_document x where x.instance = s.instance)
		|| ' vectors=' || (select count(*) from server_process_keyword_spec_vectors x where x.instance = s.instance)
		|| ' rank=' || (select count(*) from server_process_rank_lock_order x where x.instance = s.instance)
		|| ' forms=' || (select count(*) from server_process_version_forms x where x.instance = s.instance)
		|| ' fence=' || (select count(*) from server_process_fence_protocols x where x.instance = s.instance)
		from server_processes s order by s.started_at`)
	if err != nil {
		t.Fatalf("read the registry %s: %v", when, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the registry %s: %v", when, err)
	}
	t.Logf("server_processes %s:\n  %s", when, strings.Join(lines, "\n  "))
}

func zzWindows(t *testing.T, ctx context.Context, db *store.Pool, comment, name string) {
	t.Helper()
	began := time.Now()
	testwait.Until(t, "the windows of the comment of "+name, func() (int, bool) {
		var windows int
		if err := db.QueryRow(ctx, `select (select count(*) from embedding_queue where kind = 'comment_block' and split_part(id, '#', 1) = $1)
			+ (select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1)`, "comment/"+comment).Scan(&windows); err != nil {
			t.Fatal(err)
		}
		return windows, windows > 0
	})
	t.Logf("the comment of %s has its windows after %s", name, time.Since(began).Round(time.Second))
}

func TestZZWritesKept(t *testing.T) {
	builds := zzOnThePreviousSchema(t)
	declareClickHouseDurable(t, builds.nats)
	dispatchSlots.reserve(t, 4)
	ctx := context.Background()
	db := builds.database.Pool
	fence := newServedFence(t, builds.database)
	old := builds.startPrevious(t, fence.settings(t))
	t.Logf("the older build is %s", builds.build.commit)

	earlier := uniqueProjectKey(t, "KEPA")
	old.createProject(t, earlier, "Written before the migration")
	earlierIssue, _ := old.createIssueIn(t, earlier, "An issue from before the migration", "")
	earlierMessage := zzID(t, old.call(t, http.MethodPost, "/api/v1/issues/"+earlierIssue+"/messages", jsonBody(t, map[string]string{"body": "First words quokkaearlier.\n\nSecond paragraph, with more words in it."}), http.StatusCreated))

	page := lanePage(t)
	step := startLaneMigrate(t, builds.executable, builds.databaseURL(t), page, nil)
	commit := requireLaneMigrate(t, builds.database, page, step)
	var newest []string
	if err := db.QueryRow(ctx, `select array_agg(version::text) from (select version from schema_migrations order by version desc limit 3) v`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	t.Logf("the new build's migrate step (release %s) ended while the older build served; newest versions %v", commit, newest)
	control := os.Getenv("ZZ_CONTROL")
	if control == "facts" {
		if _, err := db.Exec(ctx, `drop trigger server_process_facts_kept on server_processes`); err != nil {
			t.Fatal(err)
		}
		t.Log("CONTROL: the trigger server_process_facts_kept is gone")
	}
	current := builds.startCurrent(t, fence.settings(t))
	all := map[string]*dispatchProcess{"the older build": old, "the new build": current}
	zzProcesses(t, ctx, builds, "with both builds up")
	for name, p := range all {
		testwait.Until(t, "the message from before the migration in a list of "+name, func() (string, bool) {
			listed := zzMessageLists(t, p, earlierIssue, "quokkaearlier")
			return listed, listed != ""
		})
		t.Logf("%s lists the message from before the migration in %s", name, zzMessageLists(t, p, earlierIssue, "quokkaearlier"))
	}
	windows := 0
	for began := time.Now(); windows == 0 && time.Since(began) < 30*time.Second; time.Sleep(time.Second) {
		if err := db.QueryRow(ctx, `select (select count(*) from embedding_queue where split_part(id, '#', 1) in ($1, $2))
			+ (select count(*) from embeddings where split_part(id, '#', 1) in ($1, $2))`, "comment/"+earlierMessage, "message/"+earlierMessage).Scan(&windows); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("the message from before the migration has %d search windows", windows)

	project := uniqueProjectKey(t, "KEPT")
	old.createProject(t, project, "Writes kept")
	issue, document := old.createIssueIn(t, project, "An issue both builds write", "The first text.")
	type side struct {
		name, word string
		p, other   *dispatchProcess
	}
	sides := []side{{"the older build", "quokkaolder", old, current}, {"the new build", "quokkanewer", current, old}}
	for _, s := range sides {
		say := func(kind string) string { return s.word + kind }
		comment := zzID(t, s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			jsonBody(t, map[string]string{"body": "First paragraph " + say("comment") + ".\n\nSecond paragraph, with more words in it."}), http.StatusCreated))
		s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]string{"question": "Is " + say("ask") + " kept?"}), http.StatusCreated)
		s.p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", jsonBody(t, map[string]string{"body": "A message " + say("message")}), http.StatusCreated)
		s.p.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", paragraphEdit(t, "A paragraph "+say("document")), http.StatusOK)
		for kind, path := range map[string]string{
			"comment": "/api/v1/issues/" + issue + "/comments", "ask": "/api/v1/issues/" + issue + "/asks?state=all",
			"document": "/api/v1/artifacts/" + document + "/text",
		} {
			if body := getJSON(t, s.other, path, nil); !strings.Contains(string(body), say(kind)) {
				t.Errorf("the %s that %s wrote is not in the other build's GET %s: %s", kind, s.name, path, body)
			}
		}
		if listed := zzMessageLists(t, s.other, issue, say("message")); listed == "" {
			t.Errorf("the message that %s wrote is in no list of the other build", s.name)
		} else {
			t.Logf("the message that %s wrote stands in the other build's %s", s.name, listed)
		}
		for _, kind := range []string{"comment", "ask", "message", "document"} {
			testwait.Until(t, "the other build's search to find the "+kind+" of "+s.name, func() (string, bool) {
				body := getJSON(t, s.other, "/api/v1/search?q="+url.QueryEscape(say(kind)), nil)
				return string(body), strings.Contains(string(body), issue) && strings.Contains(string(body), say(kind))
			})
		}
		zzWindows(t, ctx, db, comment, s.name)
		t.Logf("%s: a comment, an ask, a message and a document change are read and found by the other build, and the comment has its windows", s.name)
	}

	ranks, boards, removedDocuments := map[string]string{}, map[string][]string{}, []string{}
	for _, s := range sides {
		var cards []string
		for _, title := range []string{"first", "second", "third", "moved"} {
			key, _ := s.p.createIssueIn(t, project, s.word+" card "+title, "")
			cards = append(cards, key)
		}
		setRankAcrossCards(t, ctx, builds.database, [][2]string{{cards[0], "K"}, {cards[1], "K"}, {cards[2], "K"}, {cards[3], "T"}})
		moved := s.p.send(t, http.MethodPatch, "/api/v1/issues/"+cards[3], fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, cards[0], cards[1]), asUser(dispatchTestLogin))
		if moved.status != http.StatusOK {
			t.Errorf("%s answered a move between two neighbours of one rank %s, want 200", s.name, moved)
		}
		if order := rankAcrossOrder(t, ctx, builds.database, cards...); strings.Join(order, " ") != strings.Join([]string{cards[0], cards[3], cards[1], cards[2]}, " ") {
			t.Errorf("after the move of %s the board reads %v", s.name, order)
		}
		var own, others struct {
			Rank string `json:"rank"`
		}
		getJSON(t, s.p, "/api/v1/issues/"+cards[3], &own)
		getJSON(t, s.other, "/api/v1/issues/"+cards[3], &others)
		if own.Rank == "" || own.Rank != others.Rank {
			t.Errorf("the rank of the card that %s moved reads %q there and %q in the other build", s.name, own.Rank, others.Rank)
		}
		ranks[cards[3]] = own.Rank
		boards[cards[3]] = []string{cards[0], cards[3], cards[1], cards[2]}
		t.Logf("%s moved a card between two neighbours of one rank, and both builds read its rank as %q", s.name, own.Rank)
	}

	for _, s := range sides {
		empty := makeTypedDocument(t, s.p, builds.buildName(s.p), issue, "Removed through "+s.word+".md")
		stands := func(when string, rows, status int) {
			var n int
			if err := db.QueryRow(ctx, `select count(*) from artifacts where id = $1`, empty.id).Scan(&n); err != nil || n != rows {
				t.Errorf("%s the document that %s removes has %d rows, want %d: %v", when, s.name, n, rows, err)
			}
			for _, reader := range sides {
				if read := reader.p.send(t, http.MethodGet, "/api/v1/artifacts/"+empty.id+"/text", "", asUser(dispatchTestLogin)); read.status != status {
					t.Errorf("%s %s answers the read of the document that %s removes %s, want %d", when, reader.name, s.name, read, status)
				}
			}
		}
		stands("before the removal", 1, http.StatusOK)
		if removed := s.p.send(t, http.MethodDelete, "/api/v1/artifacts/"+empty.id, "", asUser(dispatchTestLogin)); removed.status != http.StatusNoContent {
			t.Errorf("%s answered the removal of a document %s, want 204", s.name, removed)
		}
		stands("after the removal", 0, http.StatusNotFound)
		removedDocuments = append(removedDocuments, empty.id)
		t.Logf("%s removed a document as the request role, and neither build reads it after that", s.name)
	}

	current.createProject(t, servedFenceA, "A fence beside an older build")
	raise := func(p *dispatchProcess, name string, epoch int) {
		fence.process = p
		answer := fence.daemonWrite(t, servedFenceA, http.MethodPut, "/api/v2/projects/"+servedFenceA+"/legion/fence", "", nil, jsonBody(t, map[string]int{"epoch": epoch}))
		if answer.status != http.StatusOK {
			t.Errorf("%s answered the raise of the fence to %d %s, want 200", name, epoch, answer)
			return
		}
		if o, n := fenceOf(t, old, servedFenceA), fenceOf(t, current, servedFenceA); o != int64(epoch) || n != int64(epoch) {
			t.Errorf("after the raise to %d through %s the older build reads %d and the new build %d", epoch, name, o, n)
		}
		t.Logf("%s raised the fence to %d, and both builds read it", name, epoch)
	}
	raise(current, "the new build", 1)
	raise(old, "the older build", 2)

	secondOld := builds.build.executable().start(t, builds.databaseURL(t), func() dispatchOptions {
		options := builds.options(fence.settings(t))
		options.WebDist = builds.build.path("web")
		return options
	}())
	waitTwoBuildHealthy(t, secondOld)
	secondNew := builds.launchCurrent(t, builds.databaseURL(t), fence.settings(t))
	waitTwoBuildReady(t, secondNew)
	all["a second older build"], all["a second new build"] = secondOld, secondNew
	zzProcesses(t, ctx, builds, "with a second process of each build started beside the fence")
	if control != "" {
		return
	}

	const perBuild, length = 3, 30 * time.Second
	card := func(title string) string { key, _ := current.createIssueIn(t, project, title, ""); return key }
	left, right, middle := card("left"), card("right"), card("middle")
	setRankAcrossCards(t, ctx, builds.database, [][2]string{{left, "M"}, {right, "M"}, {middle, "W"}})
	var mu sync.Mutex
	statuses, slowest, posted, created := map[string]int{}, map[string]time.Duration{}, []string{}, []string{}
	var group sync.WaitGroup
	end := time.Now().Add(length)
	for _, s := range sides {
		for i := range perBuild {
			group.Go(func() {
				for n := 0; time.Now().Before(end); n++ {
					word := fmt.Sprintf("%sload%dx%d", s.word, i, n)
					requests := []struct{ kind, method, path, body string }{
						{"title", http.MethodPatch, "/api/v1/issues/" + issue, jsonBody(t, map[string]string{"title": "Title " + word})},
						{"comment", http.MethodPost, "/api/v1/issues/" + issue + "/comments", jsonBody(t, map[string]string{"body": "A comment " + word})},
						{"document", http.MethodPost, "/api/v1/artifacts/" + document + "/edits", paragraphEdit(t, "Paragraph "+word)},
						{"rank", http.MethodPatch, "/api/v1/issues/" + middle, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, left, right)},
						{"create", http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{"project": project, "title": "Created " + word, "spec": "Spec " + word, "force": true})},
					}
					for _, r := range requests {
						began := time.Now()
						answer, err := s.p.trySend(r.method, r.path, r.body, asUser(dispatchTestLogin))
						took := time.Since(began)
						mu.Lock()
						what := s.name + " " + r.kind
						switch {
						case err != nil:
							statuses[what+" error "+err.Error()]++
						case answer.status >= 300:
							statuses[fmt.Sprintf("%s %d %s", what, answer.status, answer.code())]++
						default:
							statuses[fmt.Sprintf("%s %d", what, answer.status)]++
							if r.kind == "comment" {
								posted = append(posted, word)
							}
							if r.kind == "create" {
								created = append(created, "Created "+word)
							}
						}
						slowest[what] = max(slowest[what], took)
						mu.Unlock()
					}
				}
			})
		}
	}
	group.Wait()
	for what, n := range statuses {
		t.Logf("load: %s: %d", what, n)
		if !strings.HasSuffix(what, " 200") && !strings.HasSuffix(what, " 201") {
			t.Errorf("under load %s: %d times", what, n)
		}
	}
	for what, took := range slowest {
		t.Logf("load: slowest %s: %s", what, took.Round(time.Millisecond))
		if took > 3*time.Second {
			t.Errorf("a write waited %s: %s", took, what)
		}
	}

	var titled, titledAlone struct {
		Title string `json:"title"`
	}
	getJSON(t, current, "/api/v1/issues/"+issue, &titled)
	for key, before := range ranks {
		var inNew, inOld struct {
			Rank string `json:"rank"`
		}
		getJSON(t, current, "/api/v1/issues/"+key, &inNew)
		getJSON(t, old, "/api/v1/issues/"+key, &inOld)
		var renumbered int
		if err := db.QueryRow(ctx, `select count(*) from events where type = 'issue.updated' and issue_key = $1 and payload->'cause'->>'kind' = 'rank'`, key).Scan(&renumbered); err != nil {
			t.Errorf("count the renumberings of %s: %v", key, err)
		}
		if inNew.Rank == "" || inNew.Rank != inOld.Rank || inNew.Rank != before && renumbered == 0 {
			t.Errorf("after the load the rank of %s reads %q in the new build and %q in the older one, was %q, with %d events of a renumbering", key, inNew.Rank, inOld.Rank, before, renumbered)
		}
		if order := rankAcrossOrder(t, ctx, builds.database, boards[key]...); strings.Join(order, " ") != strings.Join(boards[key], " ") {
			t.Errorf("after the load the board reads %v, want %v", order, boards[key])
		}
		t.Logf("RANK: after the load both builds read the rank of %s as %q, was %q, with %d events of a renumbering, and its board keeps its order", key, inNew.Rank, before, renumbered)
		ranks[key] = inNew.Rank
	}
	stop(t, secondOld, secondNew, current, old)
	if os.Getenv("ZZ_ROLLBACK") != "" {
		conn, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"20270101082501_drop_event_notifications.down.sql", "20270101082500_drop_search_queue_notifications.down.sql"} {
			text, err := os.ReadFile("../../internal/dispatch/store/migrations/" + file)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Conn().PgConn().Exec(ctx, string(text)).ReadAll(); err != nil {
				t.Fatalf("run %s: %v", file, err)
			}
			t.Logf("ROLLBACK STEP of main, for a build before v82.0.0: ran %s", file)
		}
		conn.Release()
	}
	again := builds.startPrevious(t, fence.settings(t))
	all["the older build, started again alone"] = again
	zzProcesses(t, ctx, builds, "with the older build alone again")
	var stored int
	if err := db.QueryRow(ctx, `select count(*) from comments where issue_key = $1 and split_part(body, 'A comment ', 2) = any($2)`, issue, posted).Scan(&stored); err != nil || stored != len(posted) {
		t.Errorf("the database holds %d of the %d comments that were answered 201 (%v)", stored, len(posted), err)
	}
	var madeIssues, distinctKeys int
	if err := db.QueryRow(ctx, `select count(*), count(distinct key) from issues where project_key = $1 and title = any($2)`, project, created).Scan(&madeIssues, &distinctKeys); err != nil || madeIssues != len(created) || distinctKeys != len(created) || len(created) == 0 {
		t.Errorf("the database holds %d issues under %d keys of the %d that were answered 201 (%v)", madeIssues, distinctKeys, len(created), err)
	}
	t.Logf("the database holds all %d issues that the load created", madeIssues)
	text := string(getJSON(t, again, "/api/v1/artifacts/"+document+"/text", nil))
	comments := string(getJSON(t, again, "/api/v1/issues/"+issue+"/comments", nil))
	for _, s := range sides {
		if !strings.Contains(text, s.word+"document") || !strings.Contains(comments, s.word+"comment") {
			t.Errorf("the older build alone does not read the document change and the comment of %s", s.name)
		}
		if listed := zzMessageLists(t, again, issue, s.word+"message"); listed == "" {
			t.Errorf("the older build alone lists the message of %s nowhere", s.name)
		} else {
			t.Logf("the older build alone lists the message of %s in %s", s.name, listed)
		}
	}
	if listed := zzMessageLists(t, again, earlierIssue, "quokkaearlier"); listed == "" {
		t.Error("the older build alone lists the message from before the migration nowhere")
	}
	getJSON(t, again, "/api/v1/issues/"+issue, &titledAlone)
	if !strings.HasPrefix(titled.Title, "Title ") || titledAlone.Title != titled.Title {
		t.Errorf("the older build alone reads the title %q, want %q", titledAlone.Title, titled.Title)
	}
	for key, rank := range ranks {
		var card struct {
			Rank string `json:"rank"`
		}
		getJSON(t, again, "/api/v1/issues/"+key, &card)
		if card.Rank != rank {
			t.Errorf("the older build alone reads the rank of %s as %q, want %q", key, card.Rank, rank)
		}
	}
	for _, id := range removedDocuments {
		if read := again.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text", "", asUser(dispatchTestLogin)); read.status != http.StatusNotFound {
			t.Errorf("the older build alone answers the read of a removed document %s, want 404", read)
		}
	}
	asks := string(getJSON(t, again, "/api/v1/issues/"+issue+"/asks?state=all", nil))
	for _, s := range sides {
		if !strings.Contains(asks, s.word+"ask") {
			t.Errorf("the older build alone does not read the ask of %s", s.name)
		}
		for _, kind := range []string{"comment", "ask", "message", "document"} {
			testwait.Until(t, "the search of the older build alone to find the "+kind+" of "+s.name, func() (string, bool) {
				body := getJSON(t, again, "/api/v1/search?q="+url.QueryEscape(s.word+kind), nil)
				return string(body), strings.Contains(string(body), issue) && strings.Contains(string(body), s.word+kind)
			})
		}
	}
	t.Logf("ALONE: the older build alone reads the title %q, %d moved ranks, both asks and no removed document of %d, and its search finds each text of both builds", titledAlone.Title, len(ranks), len(removedDocuments))
	paragraphs := zzParagraphs(text)
	for _, word := range posted {
		if !paragraphs["Paragraph "+word] {
			t.Errorf("the older build alone does not read the paragraph %s", word)
		}
	}
	returned := zzID(t, again.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "After the return quokkareturn"}), http.StatusCreated))
	testwait.Until(t, "the search of the older build alone to find its new comment", func() (string, bool) {
		body := getJSON(t, again, "/api/v1/search?q=quokkareturn", nil)
		return string(body), strings.Contains(string(body), issue)
	})
	zzWindows(t, ctx, db, returned, "the older build alone")
	if epoch := fenceOf(t, again, servedFenceA); epoch != 2 {
		t.Errorf("the older build alone reads the fence at %d, want 2", epoch)
	}
	t.Logf("the older build alone holds all %d comments and paragraphs of the load", len(posted))
	stop(t, again)
	zzMissing(t, all)
}

func TestZZReadToken(t *testing.T) {
	builds := zzOnBothSchemas(t)
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	db := builds.database.Pool
	old := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	t.Logf("the older build is %s", builds.build.commit)
	project := uniqueProjectKey(t, "TOKN")
	current.createProject(t, project, "Read-only tokens")
	issue, _ := current.createIssueIn(t, project, "An issue a read-only token reads", "A spec to read.")
	type side struct {
		name string
		p    *dispatchProcess
	}
	sides := []side{{"the older build", old}, {"the new build", current}}
	type minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
		Name  string `json:"name"`
	}
	mint := func(s side, name string) minted {
		var token minted
		body := s.p.call(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{"name": name, "scopes": []string{model.ScopeRead, model.ScopePerson}}), http.StatusCreated)
		if err := json.Unmarshal(body, &token); err != nil || token.Token == "" || token.ID == "" {
			t.Fatalf("decode a token: %v: %s", err, body)
		}
		return token
	}
	comment := func(p *dispatchProcess, token minted) httpAnswer {
		return p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]any{
			"body": "Under " + token.Name, "actor": map[string]string{"kind": "session", "id": "zz-reader"},
		}), http.Header{"Authorization": {"Bearer " + token.Token}})
	}
	var tokens []minted
	for _, maker := range sides {
		token := mint(maker, "made by "+maker.name)
		tokens = append(tokens, token)
		for _, s := range sides {
			if read := s.p.send(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.Header{"Authorization": {"Bearer " + token.Token}}); read.status != http.StatusOK {
				t.Errorf("%s answered the read with the token %s %s", s.name, token.Name, read)
			}
			if write := comment(s.p, token); write.status != http.StatusForbidden || write.code() != contracts.DispatchReadOnlyToken {
				t.Errorf("%s answered the comment with the token %s %s, want 403 %s", s.name, token.Name, write, contracts.DispatchReadOnlyToken)
			} else {
				t.Logf("%s reads the issue and refuses the comment (403 %s) with the token %s", s.name, write.code(), token.Name)
			}
		}
	}
	refuseScopes := func(s side, token minted) {
		for _, scopes := range [][]string{{model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}, {model.ScopeRead}} {
			answer := s.p.send(t, http.MethodPatch, "/api/v2/me/agent-tokens/"+token.ID, jsonBody(t, map[string]any{"scopes": scopes}), asUser(dispatchTestLogin))
			if answer.status != http.StatusBadRequest || answer.code() != "TOKEN_SCOPES_INPUT" {
				t.Errorf("%s answered the change of the token %s to %v %s, want 400 TOKEN_SCOPES_INPUT", s.name, token.Name, scopes, answer)
			}
		}
	}
	for _, token := range tokens {
		for _, s := range sides {
			refuseScopes(s, token)
		}
		for _, s := range sides {
			if write := comment(s.p, token); write.status != http.StatusForbidden || write.code() != contracts.DispatchReadOnlyToken {
				t.Errorf("after the refused changes %s answered the comment with the token %s %s, want 403", s.name, token.Name, write)
			}
		}
	}
	t.Log("each build answers each change of each token's scopes 400 TOKEN_SCOPES_INPUT, and each token still cannot write")
	lists := map[string]string{}
	for _, s := range sides {
		var list []map[string]any
		getJSON(t, s.p, "/api/v1/me/agent-tokens", &list)
		for _, token := range tokens {
			var found []string
			for _, row := range list {
				if row["id"] == token.ID {
					found = append(found, fmt.Sprintf("created_at=%v scopes=%v name=%v", row["created_at"], row["scopes"], row["name"]))
				}
			}
			if len(found) != 1 {
				t.Errorf("the list of %s holds the token %s %d times", s.name, token.Name, len(found))
				continue
			}
			if before, held := lists[token.ID]; held && before != found[0] {
				t.Errorf("the two lists differ for %s: %s and %s", token.Name, before, found[0])
			}
			lists[token.ID] = found[0]
		}
	}
	t.Logf("each list holds each token once, alike: %v", lists)
	for i, token := range tokens {
		maker, other := sides[i], sides[1-i]
		for _, s := range []side{other, maker} {
			answer := s.p.send(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, "", asUser(dispatchTestLogin))
			t.Logf("%s answered the revoke of the token %s %d %s", s.name, token.Name, answer.status, answer.code())
			if s == other && answer.status >= 300 {
				t.Errorf("%s did not revoke the token %s: %s", s.name, token.Name, answer)
			}
		}
		time.Sleep(6 * time.Second)
		for _, s := range sides {
			if answer := s.p.send(t, http.MethodGet, "/api/v1/whoami", "", http.Header{"Authorization": {"Bearer " + token.Token}}); answer.status != http.StatusUnauthorized {
				t.Errorf("6 s after the revoke %s answers the token %s %s, want 401", s.name, token.Name, answer)
			}
		}
	}

	moved := []minted{mint(sides[1], "a row moved, for the older build"), mint(sides[1], "a row moved, for the new build")}
	if _, err := db.Exec(ctx, `alter table agent_tokens drop constraint agent_tokens_scopes_check`); err != nil {
		t.Fatal(err)
	}
	var columns string
	if err := db.QueryRow(ctx, `select string_agg(quote_ident(a.column_name), ', ') from information_schema.columns a
		join information_schema.columns b on b.table_name = 'agent_read_tokens' and b.column_name = a.column_name and b.table_schema = a.table_schema
		where a.table_name = 'agent_tokens' and a.table_schema = 'public' and a.is_generated = 'NEVER'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	for _, token := range moved {
		tag, err := db.Exec(ctx, `with gone as (delete from agent_read_tokens where id = $1 returning *) insert into agent_tokens (`+columns+`) select `+columns+` from gone`, token.ID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the row of %s: %v (%d rows)", token.Name, err, tag.RowsAffected())
		}
	}
	refuseScopes(sides[1], moved[1])
	harm := comment(old, moved[0])
	t.Logf("CONTROL: with a row of scope read in agent_tokens, the older build answers the comment %d %s", harm.status, harm.code())
	if write := comment(current, moved[1]); write.status != http.StatusForbidden || write.code() != contracts.DispatchReadOnlyToken {
		t.Errorf("with a row of scope read in agent_tokens the new build answered the comment %s, want 403 %s", write, contracts.DispatchReadOnlyToken)
	} else {
		t.Logf("with a row of scope read in agent_tokens the new build answers the comment 403 %s", write.code())
	}
	zzMissing(t, map[string]*dispatchProcess{"the older build": old, "the new build": current})
}
