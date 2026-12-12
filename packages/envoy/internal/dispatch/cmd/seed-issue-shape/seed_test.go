// Package seedissueshape fills a migrated Dispatch database with issues of a given shape: for
// each project it seeds, one issue with its documents and files with their versions, its
// children, an issue it blocks, its open asks, and the links that point at it from other issues'
// documents, comments, messages and asks, each kind in the count a shape file gives. A shape file
// holds the counts of one real issue, read on a production database, so a measurement of the
// issue read on a development database reads an issue of that shape: the backlink count's arms
// each read the rows they read there.
//
// It writes the rows as SQL, in one transaction for each project, as the count's own tests do,
// and prints what it wrote as JSON, one report for each project. The issue of project SHAPE is
// SHAPE-1, and the sources that cite it hang under SHAPE-2. The seed is a test,
// TestSeedIssueShape, so the censuses of the writers of the store and of its projections, which
// read the module's non-test files alone, hold none of its statements to the server's writers.
//
// Every item the seed writes to cite the issue - a comment, an issue message, an ask - names it
// in its own text, in the reference form every deployment's parser reads, once for each block
// that must cite it (citingItems). A re-index of that text with the server's grammar, which a
// server's start drains (refs.ReindexOwed), then writes back the links the seed wrote beside it,
// so a server started over a seeded database leaves the shape as it found it
// (TestTheSeededShapeSurvivesReindex).
//
// To seed a database, name it and the shape file:
//
//	cd packages/envoy && ISSUE_SHAPE_DATABASE_URL=<url> ISSUE_SHAPE_FILE=<shape.json> go test ./internal/dispatch/cmd/seed-issue-shape -run TestSeedIssueShape -count=1 -v
//
// The test migrates that database, seeds it and prints the report. go test runs a test in its
// package's directory, so a relative ISSUE_SHAPE_FILE is read from the module's root,
// packages/envoy, the nearest directory above the package that holds go.mod, where the command
// above starts; an absolute one is read as it is. Two more variables shape the run:
// ISSUE_SHAPE_PROJECTS names the projects to seed, one copy of the shape in each
// (SHAPEA,SHAPEB,...), where the default is the one project SHAPE; and
// ISSUE_SHAPE_MIGRATE_THROUGH names one migration to migrate the database through alone
// (store.Store.MigrateThrough), so a corpus can be seeded at the schema an earlier release left,
// which a later build migrates its own copy of at its start.
//
// With neither the database nor the file set, the test checks the seed instead: it seeds a small
// shape of its own (checkedShape) into a database of its own on the server
// DISPATCH_TEST_DATABASE_URL names (storetest.Open), one copy for each of two projects, and holds
// each count it reads back to what that shape implies, and each rule of refusal to a shape that
// breaks it. Where DISPATCH_TEST_DATABASE_URL is unset too, the database's half is skipped with
// its reason, as storetest.Open skips every Postgres test of Dispatch.
package seedissueshape

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/pgdsn"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// TestSeedIssueShape seeds the database ISSUE_SHAPE_DATABASE_URL names with the shape
// ISSUE_SHAPE_FILE holds where both are set (seedNamedDatabase), and checks the seed where
// neither is (checkTheRefusals, checkTheCounts). One of them set alone is refused: a person who
// meant to seed a database and named half of what it takes would otherwise read the check's pass
// on a database of the test's own as their seed's.
func TestSeedIssueShape(t *testing.T) {
	databaseURL, shapeFile := os.Getenv(databaseURLEnv), os.Getenv(shapeFileEnv)
	named, shaped := strings.TrimSpace(databaseURL) != "", strings.TrimSpace(shapeFile) != ""
	switch {
	case named && shaped:
		seedNamedDatabase(t, databaseURL, shapeFile)
	case named || shaped:
		t.Fatalf("%s and %s are set together, to seed that database with that shape, or neither, to check the seed on a database of the test's own",
			databaseURLEnv, shapeFileEnv)
	default:
		t.Run("refusals", checkTheRefusals)
		t.Run("counts", checkTheCounts)
	}
}

// seedNamedDatabase refuses a database URL it cannot read or parse, without printing it, since it
// can hold a password; refuses the projects and the migration the other variables name; finds the
// shape file and reads it (readShape), refusing what readShape refuses before it opens the
// database; then migrates the database, seeds a copy of the shape into each project and prints
// the reports, on stdout and in the test's log.
func seedNamedDatabase(t *testing.T, databaseURL, shapeFile string) {
	if err := pgdsn.Refusal(databaseURLEnv, databaseURL); err != nil {
		t.Fatal(err)
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		t.Fatal(pgdsn.ConnectError(databaseURLEnv, databaseURL, err))
	}
	projects, err := seededProjects(os.Getenv(projectsEnv), []string{defaultProject})
	if err != nil {
		t.Fatal(err)
	}
	version, through, err := migrateThroughVersion(os.Getenv(migrateThroughEnv))
	if err != nil {
		t.Fatal(err)
	}
	path, err := shapePath(shapeFile)
	if err != nil {
		t.Fatalf("find the shape: %v", err)
	}
	shape, err := readShape(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	defer database.Pool.Close()
	if through {
		if err := database.MigrateThrough(ctx, version); err != nil {
			t.Fatalf("migrate the database through %d: %v", version, err)
		}
	} else if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database: %v", err)
	}
	written := make([]Report, 0, len(projects))
	for _, project := range projects {
		report, err := seed(ctx, database, project, shape)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, report)
	}
	report, err := json.MarshalIndent(written, "", "  ")
	if err != nil {
		t.Fatalf("print the report: %v", err)
	}
	fmt.Println(string(report))
	t.Log(string(report))
}

// checkTheCounts seeds checkedShape into a database of the test's own, one copy for each project
// (checkedProjects, or those ISSUE_SHAPE_PROJECTS names), and holds each count each copy reads
// back to what the shape implies (wantCounts), or to the reason it is held to no number
// (uncheckedCounts). The copies share one database, so a statement that wrote a project's key
// rather than binding it, and a read-back that read another copy's rows, fail here.
func checkTheCounts(t *testing.T) {
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	shape := checkedShape()
	want := wantCounts(shape)
	for _, project := range projects {
		written, err := seed(t.Context(), database, project, shape)
		if err != nil {
			t.Fatal(err)
		}
		if written.Issue != shapeIssue(project) {
			t.Errorf("the report names the issue %s, want %s", written.Issue, shapeIssue(project))
		}
		for name, count := range written.Counts {
			expected, held := want[name]
			if _, unchecked := uncheckedCounts[name]; !held && !unchecked {
				t.Errorf("the seed reads %s back, %d, and this test holds it to nothing: say what the shape implies of it (wantCounts), or why it cannot (uncheckedCounts)",
					name, count)
				continue
			}
			if held && count != expected {
				t.Errorf("the seed of %s reads %s back as %d, and the shape implies %d", project, name, count, expected)
			}
		}
		for name := range want {
			if _, read := written.Counts[name]; !read {
				t.Errorf("the seed reads no %s back, which the shape implies a count of", name)
			}
		}
		t.Logf("the seed of the checked shape into %s reads back %v", project, written.Counts)
	}
}

// wantCounts is each count of readBacks that shape implies: the issue's documents, files and
// pictures, and every version of them; its children, the issues it blocks and its open asks;
// every tuple of the citing blocks, and a block_refs row for each current relation alone; the
// mentions of the citing documents that mention the issue and of every citing item, none of them
// owed an excerpt; and the links of each citing item kind's current blocks.
func wantCounts(shape Shape) map[string]int64 {
	return map[string]int64{
		"issue_artifacts":          int64(shape.Docs + shape.Files + shape.Images),
		"issue_versions":           int64(shape.Versions),
		"children":                 int64(shape.Children),
		"blocked_issues":           int64(shape.BlockedIssues),
		"open_asks":                int64(shape.OpenAsks),
		"block_tuple_rows":         int64(shape.TupleRows),
		"block_refs_carried":       int64(shape.CurrentRelations),
		"mentions":                 int64(shape.DocumentMentions + shape.Comments.Items + shape.Messages.Items + shape.Asks.Items),
		"mentions_owed_an_excerpt": 0,
		"comment_block_links":      int64(shape.Comments.Links),
		"message_block_links":      int64(shape.Messages.Links),
		"ask_block_links":          int64(shape.Asks.Links),
	}
}

// uncheckedCounts are the counts of readBacks no number of a shape states, each with why.
var uncheckedCounts = map[string]string{
	"graph_edges_to_the_issue": "graph_edges is a view of many arms - the mentions, the children, the blocking link, " +
		"the carried block links block_ref_listed lists, each item kind's current block links and more - and which " +
		"of the seed's rows each arm lists is the view's rule, not a count of the shape",
}

// Report is what the seed wrote: the shape it was given, and each count read back from the
// tables, which a measurement records beside its timings.
type Report struct {
	Issue  string           `json:"issue"`
	Shape  Shape            `json:"shape"`
	Counts map[string]int64 `json:"counts"`
}

// seed writes the shape into database, which is migrated, in one transaction for project and
// reads each count back.
func seed(ctx context.Context, database *store.Store, project string, shape Shape) (Report, error) {
	return seedCiting(ctx, database, project, shape, citingItems)
}

// seedCiting is seed with cites, what each item that cites the issue holds, which the control of
// TestTheSeededShapeSurvivesReindex replaces with text a re-index reads no link from.
func seedCiting(ctx context.Context, database *store.Store, project string, shape Shape, cites citing) (Report, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("begin the seed: %w", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range steps(project, shape, cites) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return Report{}, fmt.Errorf("%s of %s: %w", step.what, project, err)
		}
	}
	if err := openAsks(ctx, tx, project, shape.OpenAsks); err != nil {
		return Report{}, err
	}
	// The citing asks itemSteps wrote under the host get their opening events here: a read that
	// lists an ask without its opening fails (applyOpenedEventIDs in api/asks.go), so without them
	// every read of the host's asks would.
	if err := appendAskOpenings(ctx, tx, shapeHost(project), "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, shapeHost(project)); err != nil {
		return Report{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Report{}, fmt.Errorf("commit the seed: %w", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		return Report{}, fmt.Errorf("analyze the seeded database: %w", err)
	}
	report := Report{Issue: shapeIssue(project), Shape: shape, Counts: map[string]int64{}}
	for name, statement := range readBacks {
		var count int64
		if err := database.Pool.QueryRow(ctx, statement, shapeIssue(project)).Scan(&count); err != nil {
			return Report{}, fmt.Errorf("read back %s of %s: %w", name, shapeIssue(project), err)
		}
		report.Counts[name] = count
	}
	return report, nil
}

// shapeIssue is the issue the seed shapes in project, shapeHost the issue every source citing it
// hangs under: the project's first two issues, SHAPE-1 and SHAPE-2 of project SHAPE.
func shapeIssue(project string) string { return project + "-1" }
func shapeHost(project string) string  { return project + "-2" }

// shapeActor is who the seed writes every row as.
const shapeActor = `{"kind":"user","id":"shape-seed"}`

// step is one statement of the seed and what it writes, which a failure names.
type step struct {
	what      string
	statement string
	args      []any
}

// steps is every statement of the seed of shape into project, in order. Each writes one kind of
// row with generate_series, its counts bound as arguments and the project's key bound with them,
// so one database holds a copy of the shape for each project the seed is given. cites is what
// the items that cite the issue hold.
func steps(project string, shape Shape, cites citing) []step {
	// pgx binds a nil slice as null, whose cardinality is null, which would give every document
	// one version and drop the spread: a shape without largest_versions binds an empty array.
	largest := shape.LargestVersions
	if largest == nil {
		largest = []int{}
	}
	others := shape.Docs + shape.Files + shape.Images - len(largest)
	spread := shape.Versions
	for _, versions := range largest {
		spread -= versions
	}
	spread -= others
	issue, host := shapeIssue(project), shapeHost(project)
	all := []step{
		{"create the project", `insert into projects (key, name, default_assignee) values ($1, 'Issue shape ' || $1, 'shape-seed')`,
			[]any{project}},
		{"create the issue, the host, the children and the blocked issues", `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select $5 || '-' || n, $5, n, 'Issue shape ' || n,
			       case when n between 3 and 2 + $1 then $2 end, $3::jsonb, 'U'
			from generate_series(1, 2 + $1 + $4) n`,
			[]any{shape.Children, issue, shapeActor, shape.BlockedIssues, project}},
		// An issue's create takes projects.next_number (api/issue_create.go), so the seed moves it
		// past the issues it wrote: a create in the project after the seed writes the next key,
		// rather than the issue's own, which its unique key refuses.
		{"move the project's next issue number past the seeded issues", `
			update projects set next_number = 3 + $1 + $2 where key = $3`,
			[]any{shape.Children, shape.BlockedIssues, project}},
		{"block the issues the issue blocks", `
			insert into issue_links (issue_key, kind, target_key)
			select $4 || '-' || n, 'blocked_by', $2 from generate_series(3 + $1, 2 + $1 + $3) n`,
			[]any{shape.Children, issue, shape.BlockedIssues, project}},
		// The issue's first document is its primary one: every issue a create writes holds one
		// (api/issue_create.go's spec.md), today's issue page draws nothing of an issue without it,
		// and the shape's document count holds the issue's own.
		{"create the issue's documents, files and pictures", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, $6, kind || '-' || n, kind || '-' || n, kind, kind = 'doc' and n = 1, $5::jsonb
			from (select 'doc' as kind, n from generate_series(1, $2) n
			      union all select 'file', n from generate_series(1, $3) n
			      union all select 'image', n from generate_series(1, $4) n) a`,
			[]any{issue, shape.Docs, shape.Files, shape.Images, shapeActor, project}},
		{"give each other issue of the project its primary document, as a create does", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select i.key, $1, 'spec', 'spec.md', 'doc', true, $3::jsonb
			from issues i where i.project_key = $1 and i.key <> $2`,
			[]any{project, issue, shapeActor}},
		{"write each of those primary documents' first version", `
			insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named)
			select a.id, 1, '', 'text/markdown', jsonb_build_array($3::jsonb), 'Version 1', true
			from artifacts a where a.project_key = $1 and a.issue_key <> $2 and a.slug = 'spec'`,
			[]any{project, issue, shapeActor}},
		// Each document's version count: largest_versions for the first ones, then one each, and
		// the spread round the documents after the largest, a document at a time.
		{"write the documents' and files' versions", `
			with listed as (
				select a.id, a.kind, row_number() over (order by a.kind, substr(a.slug, strpos(a.slug, '-') + 1)::int) as place
				from artifacts a where a.issue_key = $1
			), counted as (
				select l.id, l.kind,
				       case when l.kind = 'doc' and l.place <= cardinality($2::int[]) then ($2::int[])[l.place]
				            when l.kind = 'doc' and $4 > cardinality($2::int[])
				            then 1 + $3 / ($4 - cardinality($2::int[]))
				                   + case when l.place - cardinality($2::int[]) <= $3 % ($4 - cardinality($2::int[])) then 1 else 0 end
				            else 1 end as versions
				from listed l
			)
			insert into artifact_versions (artifact_id, number, markdown, content, mime, size, authors, summary, named)
			select c.id, v,
			       case when c.kind = 'doc' then repeat('x', $5) end,
			       case when c.kind <> 'doc' then '\x00'::bytea end,
			       case when c.kind = 'doc' then 'text/markdown' when c.kind = 'image' then 'image/png' else 'application/octet-stream' end,
			       case when c.kind <> 'doc' then 1 end,
			       jsonb_build_array($6::jsonb), 'Version ' || v, v = 1
			from counted c cross join lateral generate_series(1, c.versions) v`,
			[]any{issue, largest, spread, shape.Docs, shape.VersionBytes, shapeActor}},
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select $1, $4, 'cite-' || n, 'cite-' || n, 'doc', $3::jsonb from generate_series(1, $2) n`,
			[]any{host, shape.CitingDocuments, shapeActor, project}},
		// Block b of the citing documents is the (b mod documents)'th document's: the current
		// relations come first, so every document holds a current one where there are enough.
		{"list the citing blocks", `
			create temporary table shape_blocks on commit drop as
			select a.id as artifact_id, a.ref_key || '#b' || b as node_id, 'b' || b as block_id,
			       b <= $3 as current, b <= $4 as twice
			from generate_series(1, $2) b
			join artifacts a on a.issue_key = $5 and a.slug = 'cite-' || ((b - 1) % $1 + 1)`,
			[]any{shape.CitingDocuments, shape.BlockRelations, shape.CurrentRelations, shape.TupleRows - shape.BlockRelations, host}},
		{"index the citing blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now() from shape_blocks`, nil},
		{"store the citing blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), $1::jsonb, 0 from shape_blocks`,
			[]any{shapeActor}},
		// A current relation's older tuple first where it has one, then each relation's newest:
		// a current relation states the mention, any other has retracted it.
		{"state the blocks' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', 'issue', $1, now(), $2::jsonb, 0, asserted
			from (select node_id, 1 as turn, true as asserted from shape_blocks where twice
			      union all select node_id, 2, current from shape_blocks) t
			order by turn, node_id`,
			[]any{issue, shapeActor}},
		{"carry the current relations", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, 'issue', $1, 'mentions', 1, 'block', node_id from shape_blocks where current`,
			[]any{issue}},
		// A citing document with no version has no excerpt, so its mention starts at
		// excerpt_version 0. Leaving it null would give the benchmark an artificial backlog
		// of owed excerpts.
		{"mention the issue from the citing documents, their excerpts recorded", `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
			select 'artifact', a.id::text, 'issue', $1, 0 from artifacts a
			where a.issue_key = $2 and a.slug = any (select 'cite-' || n from generate_series(1, $3) n)`,
			[]any{issue, host, shape.DocumentMentions}},
	}
	all = append(all, itemSteps(project, "comment", "body", true, cites(project, "comment", shape.Comments))...)
	all = append(all, itemSteps(project, "message", "body", false, cites(project, "message", shape.Messages))...)
	all = append(all, itemSteps(project, "ask", "question", true, cites(project, "ask", shape.Asks))...)
	return all
}

// openAsks writes the issue's own open asks, each with the event that opened it, which the issue
// read reads an open ask's identity from.
func openAsks(ctx context.Context, tx pgx.Tx, project string, count int) error {
	return appendAskOpenings(ctx, tx, shapeIssue(project), "open the issue's asks", `
		insert into asks (issue_key, author, question)
		select $1, $2::jsonb, 'An open question of the issue ' || n || '?' from generate_series(1, $3) n
		returning id::text, question`, shapeIssue(project), shapeActor, count)
}

// appendAskOpenings runs statement, which answers (id::text, question) of asks under issueKey,
// and appends each ask's opening event through the broker, the one writer of the event log
// (events.Broker.Append), which takes the issue's next sequence under its row lock. A failure
// names what.
func appendAskOpenings(ctx context.Context, tx pgx.Tx, issueKey, what, statement string, args ...any) error {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Question string }])
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	broker := events.NewBroker()
	issue := issueKey
	actor := model.Actor{Kind: "user", ID: "shape-seed"}
	for _, ask := range opened {
		if _, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &issue, Type: "ask.opened", Actor: actor,
			Payload: model.NewAskEventPayload(model.Ask{
				ID: ask.ID, IssueKey: &issue, Author: actor, Question: ask.Question, State: "open",
			}, model.ReferenceChanges{}, ""),
		}); err != nil {
			return fmt.Errorf("append the opening of ask %s: %w", ask.ID, err)
		}
	}
	return nil
}

// itemCites is the text the seed wrote in every citing item before this build, which names the
// issue in no form the index's parser reads: the control of TestTheSeededShapeSurvivesReindex
// writes it in one comment, whose links a re-index of that text then takes out.
const itemCites = "Cites the shaped issue."

// citing is what the items of one kind that cite the issue of a project hold (citingItems), which
// that control replaces.
type citing func(project, kind string, links ItemLinks) []citingItem

// citingItem is one item the seed writes under the host to cite the issue: the text its own text
// column holds, the label of the option an ask cites the issue from a second time, and how many
// blocks of the item's index cite it.
type citingItem struct {
	text   string
	label  string
	blocks int
}

// citingItems is the items of kind that cite the issue of project: one for each of links.Items,
// the first (Links - Items) of them citing it twice and the rest once, which is every way a shape
// may count them (Shape.refusal). Each text names its kind and its number, so no two items of a
// copy hold one text and the seed reads each item's rows back by its own.
//
// A comment's and a message's second citation is a second paragraph, since the blocks of their
// index are the paragraphs the body splits into (itemblocks.Split); an ask's is an option, since
// the blocks of an ask's index are its question, each of its options and its answer, one each
// (refs.AskParts), so a question of two paragraphs would still hold one link.
func citingItems(project, kind string, links ItemLinks) []citingItem {
	items := make([]citingItem, 0, links.Items)
	for number := 1; number <= links.Items; number++ {
		item := citingItem{text: citingLine(project, kind, number, ""), blocks: 1}
		if number <= links.Links-links.Items {
			second := citingLine(project, kind, number, " a second time")
			item.blocks = 2
			if kind == "ask" {
				item.label = second
			} else {
				item.text += "\n\n" + second
			}
		}
		items = append(items, item)
	}
	return items
}

// citingLine is one line of an item's text: the kind and the number of the item, so the line is
// that item's alone, and the issue as `dispatch://<key>`, the reference form every deployment's
// parser reads, with again the words that tell a second citation from the first. A re-index of
// the line writes the link the seed writes beside it.
func citingLine(project, kind string, number int, again string) string {
	return fmt.Sprintf("Shape %s %d cites dispatch://%s%s.", kind, number, shapeIssue(project), again)
}

// oneCommentCitesNothing is citingItems with the first comment holding itemCites: the seed writes
// that comment's mention and its blocks' links as the shape asks, and a re-index of its text
// writes neither back. It is the control of TestTheSeededShapeSurvivesReindex.
func oneCommentCitesNothing(project, kind string, links ItemLinks) []citingItem {
	items := citingItems(project, kind, links)
	if kind == "comment" && len(items) > 0 {
		items[0].text, items[0].label = itemCites, ""
	}
	return items
}

// itemSteps writes an item of kind under the host for each of items: its text column holds that
// item's text, and an ask's options column the option it cites the issue from; then the item's
// own mention of the issue, and one block for each of the item's blocks, in its blocks and
// block-refs tables, each citing the issue. column names the item's text column and revised says
// the blocks table carries the revision a block changed at. The citing asks' opening events are
// seed's to append, after every step.
//
// The items are read back by their text, which is each item's own, so each item takes the blocks
// its own text holds: the index a re-index of that text writes holds one block where this writes
// one (TestTheSeededShapeSurvivesReindex).
func itemSteps(project, kind, column string, revised bool, items []citingItem) []step {
	table := kind + "s"
	blocks := kind + "_blocks"
	blockRefs := kind + "_block_refs"
	revision, revisionValue := "", ""
	if revised {
		revision, revisionValue = ", changed_revision", ", 1"
	}
	listed := "shape_" + kind + "_blocks"
	texts, labels, counts := make([]string, 0, len(items)), make([]string, 0, len(items)), make([]int, 0, len(items))
	for _, item := range items {
		texts = append(texts, item.text)
		labels = append(labels, item.label)
		counts = append(counts, item.blocks)
	}
	host, issue := shapeHost(project), shapeIssue(project)
	write := step{"create the citing " + table, `
		insert into ` + table + ` (issue_key, author, ` + column + `)
		select $1, $2::jsonb, t.cites from unnest($3::text[]) t(cites)`,
		[]any{host, shapeActor, texts}}
	if kind == "ask" {
		write = step{"create the citing asks", `
			insert into asks (issue_key, author, question, options)
			select $1, $2::jsonb, t.cites,
			       case when t.label = '' then '[]'::jsonb
			            else jsonb_build_array(jsonb_build_object('label', t.label)) end
			from unnest($3::text[], $4::text[]) t(cites, label)`,
			[]any{host, shapeActor, texts, labels}}
	}
	return []step{
		write,
		{"mention the issue from the citing " + table, `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select '` + kind + `', id::text, 'issue', $1 from ` + table + `
			where issue_key = $2 and ` + column + ` = any($3::text[])`,
			[]any{issue, host, texts}},
		{"list the citing " + table + "' blocks", `
			create temporary table ` + listed + ` on commit drop as
			select s.id, 'b' || b as block_id, '` + kind + `/' || s.id || '#b' || b as node_id, b - 1 as position
			from ` + table + ` s
			join unnest($2::text[], $3::int[]) t(cites, blocks) on t.cites = s.` + column + `
			cross join lateral generate_series(1, t.blocks) b
			where s.issue_key = $1`,
			[]any{host, texts, counts}},
		{"index the citing " + table + "' blocks", `
			insert into ` + blocks + ` (` + kind + `_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at` + revision + `)
			select id, block_id, node_id, position, 'paragraph', 'sha', 'excerpt', now(), now()` + revisionValue + ` from ` + listed, nil},
		{"cite the issue from the citing " + table + "' blocks", `
			insert into ` + blockRefs + ` (` + kind + `_id, block_id, from_node, to_kind, to_id, kind)
			select id, block_id, node_id, 'issue', $1, 'mentions' from ` + listed,
			[]any{issue}},
	}
}

// readBacks are the counts the seed reads back from the tables, each over the issue's key as $1,
// named as the report prints them.
var readBacks = map[string]string{
	"issue_artifacts":          `select count(*) from artifacts where issue_key = $1`,
	"issue_versions":           `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1`,
	"children":                 `select count(*) from issues where parent_key = $1`,
	"blocked_issues":           `select count(*) from issue_links where target_key = $1 and kind = 'blocked_by'`,
	"open_asks":                `select count(*) from asks where issue_key = $1 and state = 'open'`,
	"block_tuple_rows":         `select count(*) from graph_tuples where to_kind = 'issue' and to_id = $1 and from_kind = 'block'`,
	"block_refs_carried":       `select count(*) from block_refs where to_kind = 'issue' and to_id = $1 and node_kind = 'block'`,
	"mentions":                 `select count(*) from refs where to_kind = 'issue' and to_id = $1`,
	"mentions_owed_an_excerpt": `select count(*) from refs where to_kind = 'issue' and to_id = $1 and from_kind = 'artifact' and excerpt_version is null`,
	"comment_block_links":      `select count(*) from comment_block_refs where to_kind = 'issue' and to_id = $1`,
	"message_block_links":      `select count(*) from message_block_refs where to_kind = 'issue' and to_id = $1`,
	"ask_block_links":          `select count(*) from ask_block_refs where to_kind = 'issue' and to_id = $1`,
	"graph_edges_to_the_issue": `select count(*) from graph_edges where to_kind = 'issue' and to_id = $1`,
}
