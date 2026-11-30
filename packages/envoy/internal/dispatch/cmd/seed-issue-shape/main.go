// Command seed-issue-shape fills a migrated Dispatch database with one issue of a given shape: its
// documents and files with their versions, its children, an issue it blocks, its open asks, and
// the links that point at it from other issues' documents, comments, messages and asks, each kind
// in the count a shape file gives. A shape file holds the counts of one real issue, read on a
// production database, so a measurement of the issue read on a development database reads an issue
// of that shape: the backlink count's arms each read the rows they read there.
//
// It writes the rows as SQL in one transaction, as the count's own tests do, and prints what it
// wrote as JSON. The issue is SHAPE-1 of project SHAPE; the sources that cite it hang under
// SHAPE-2.
//
// Usage:
//
//	go run ./internal/dispatch/cmd/seed-issue-shape --database-url <url> --shape <file.json> [--no-migrate]
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// Shape is a shape file: the counts of one issue and of what points at it. Every count is a
// number of rows the seed writes; Versions and VersionBytes shape the documents' histories.
type Shape struct {
	// Source says where the counts were read, which the seed prints back.
	Source string `json:"source"`
	// Docs, Files and Images are the issue's own documents, files and pictures.
	Docs   int `json:"docs"`
	Files  int `json:"files"`
	Images int `json:"images"`
	// Versions is how many versions all of them hold together, LargestVersions the versions of
	// the documents that hold the most, largest first, which the seed gives its first documents.
	// Every other document and file holds one, and the rest go round its documents one at a time.
	Versions        int   `json:"versions"`
	LargestVersions []int `json:"largest_versions"`
	// VersionBytes is the size of each document version's text.
	VersionBytes int `json:"version_bytes"`
	// Children are the issue's children, BlockedIssues the issues it blocks, OpenAsks its open
	// asks.
	Children      int `json:"children"`
	BlockedIssues int `json:"blocked_issues"`
	OpenAsks      int `json:"open_asks"`
	// The links of other issues' document blocks, in the store: CitingDocuments documents hold
	// BlockRelations blocks that state a mention of the issue, CurrentRelations of which state it
	// now while the rest retracted it, in TupleRows tuples in all (a relation's older tuples
	// beside its newest). DocumentMentions of the documents mention the issue themselves too,
	// a mention their blocks hold.
	CitingDocuments  int `json:"citing_documents"`
	BlockRelations   int `json:"block_relations"`
	CurrentRelations int `json:"current_relations"`
	TupleRows        int `json:"tuple_rows"`
	DocumentMentions int `json:"document_mentions"`
	// Comments, Messages and Asks are other issues' items that cite the issue from Links current
	// blocks in all, one or two each, and mention it themselves, a mention their blocks hold.
	Comments ItemLinks `json:"comments"`
	Messages ItemLinks `json:"messages"`
	Asks     ItemLinks `json:"asks"`
}

// ItemLinks is how many items of one kind cite the issue and from how many current blocks.
type ItemLinks struct {
	Items int `json:"items"`
	Links int `json:"links"`
}

// refusal is the first count of the shape that the seed cannot write, or "".
func (s Shape) refusal() string {
	for _, field := range []struct {
		name  string
		count int
	}{
		{"docs", s.Docs},
		{"files", s.Files},
		{"images", s.Images},
		{"versions", s.Versions},
		{"version_bytes", s.VersionBytes},
		{"children", s.Children},
		{"blocked_issues", s.BlockedIssues},
		{"open_asks", s.OpenAsks},
		{"citing_documents", s.CitingDocuments},
		{"block_relations", s.BlockRelations},
		{"current_relations", s.CurrentRelations},
		{"tuple_rows", s.TupleRows},
		{"document_mentions", s.DocumentMentions},
	} {
		if field.count < 0 {
			return field.name + " is below 0"
		}
	}
	largest := 0
	for _, versions := range s.LargestVersions {
		if versions < 1 {
			return "largest_versions holds a document of no version"
		}
		largest += versions
	}
	minimumVersions := largest + (s.Docs + s.Files + s.Images - len(s.LargestVersions))
	switch {
	case s.Docs < 1:
		return "docs must be at least 1: the versions go round the issue's documents"
	case len(s.LargestVersions) > s.Docs:
		return "largest_versions names more documents than docs"
	case s.Versions < minimumVersions:
		return "versions is fewer than largest_versions and one for every other document and file"
	case len(s.LargestVersions) == s.Docs && s.Versions > minimumVersions:
		return "versions is more than largest_versions and one for every file, with no document left to take the rest"
	case s.CurrentRelations > s.BlockRelations:
		return "current_relations is more than block_relations"
	case s.TupleRows < s.BlockRelations || s.TupleRows-s.BlockRelations > s.CurrentRelations:
		return "tuple_rows must be at least block_relations, with at most one older tuple for each current relation"
	case s.BlockRelations > 0 && s.CitingDocuments < 1:
		return "block_relations needs at least one citing document"
	case s.DocumentMentions > s.CitingDocuments || (s.DocumentMentions > 0 && s.CurrentRelations < s.CitingDocuments):
		return "document_mentions needs a citing document with a current block for each"
	}
	for _, item := range []struct {
		kind  string
		links ItemLinks
	}{
		{"comments", s.Comments},
		{"messages", s.Messages},
		{"asks", s.Asks},
	} {
		if item.links.Items < 0 || item.links.Links < item.links.Items || item.links.Links > 2*item.links.Items {
			return item.kind + " needs one or two links for each item"
		}
	}
	return ""
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// Go's flag package quotes the argument it refuses, which can be a database URL and its
	// password, so its own output is discarded and the refusal names no argument.
	flags := flag.NewFlagSet("seed-issue-shape", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to fill (required)")
	shapeFile := flags.String("shape", "", "the shape file, JSON (required)")
	noMigrate := flags.Bool("no-migrate", false, "do not migrate the database; use it as somebody else migrated it")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "seed-issue-shape: the arguments are refused and not printed, since one can be a database URL and its password; the command takes --database-url, --shape and --no-migrate")
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return 2
	}
	if strings.TrimSpace(*databaseURL) == "" || strings.TrimSpace(*shapeFile) == "" {
		fmt.Fprintln(stderr, "seed-issue-shape: --database-url and --shape are required")
		return 2
	}
	if err := pgdsn.Refusal("--database-url", *databaseURL); err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: %v\n", err)
		return 2
	}
	if _, err := pgxpool.ParseConfig(*databaseURL); err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: %v\n", pgdsn.ConnectError("--database-url", *databaseURL, err))
		return 2
	}
	raw, err := os.ReadFile(*shapeFile)
	if err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: read the shape: %v\n", err)
		return 2
	}
	var shape Shape
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&shape); err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: decode the shape: %v\n", err)
		return 2
	}
	if refusal := shape.refusal(); refusal != "" {
		fmt.Fprintf(stderr, "seed-issue-shape: the shape: %s\n", refusal)
		return 2
	}
	written, err := seed(ctx, *databaseURL, !*noMigrate, shape)
	if err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: %v\n", err)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(written); err != nil {
		fmt.Fprintf(stderr, "seed-issue-shape: print the report: %v\n", err)
		return 1
	}
	return 0
}

// Report is what the seed wrote: the shape it was given, and each count read back from the
// tables, which a measurement records beside its timings.
type Report struct {
	Issue  string           `json:"issue"`
	Shape  Shape            `json:"shape"`
	Counts map[string]int64 `json:"counts"`
}

// seed migrates the database where migrate says so, writes the shape in one transaction and reads
// each count back.
func seed(ctx context.Context, databaseURL string, migrate bool, shape Shape) (Report, error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return Report{}, fmt.Errorf("open the database: %w", err)
	}
	defer database.Pool.Close()
	if migrate {
		if err := database.Migrate(ctx); err != nil {
			return Report{}, fmt.Errorf("migrate the database: %w", err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("begin the seed: %w", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range steps(shape) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return Report{}, fmt.Errorf("%s: %w", step.what, err)
		}
	}
	if err := openAsks(ctx, tx, shape.OpenAsks); err != nil {
		return Report{}, err
	}
	// The citing asks itemSteps wrote under the host get their opening events here: a read that
	// lists an ask without its opening fails (applyOpenedEventIDs in api/asks.go), so without them
	// every read of the host's asks would.
	if err := appendAskOpenings(ctx, tx, shapeHost, "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, shapeHost); err != nil {
		return Report{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Report{}, fmt.Errorf("commit the seed: %w", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		return Report{}, fmt.Errorf("analyze the seeded database: %w", err)
	}
	report := Report{Issue: shapeIssue, Shape: shape, Counts: map[string]int64{}}
	for name, statement := range readBacks {
		var count int64
		if err := database.Pool.QueryRow(ctx, statement, shapeIssue).Scan(&count); err != nil {
			return Report{}, fmt.Errorf("read back %s: %w", name, err)
		}
		report.Counts[name] = count
	}
	return report, nil
}

// shapeIssue is the issue the seed shapes; shapeHost is the issue every source citing it hangs
// under. Both are of project SHAPE.
const (
	shapeIssue = "SHAPE-1"
	shapeHost  = "SHAPE-2"
	shapeActor = `{"kind":"user","id":"shape-seed"}`
)

// step is one statement of the seed and what it writes, which a failure names.
type step struct {
	what      string
	statement string
	args      []any
}

// steps is every statement of the seed for shape, in order. Each writes one kind of row with
// generate_series, its counts bound as arguments.
func steps(shape Shape) []step {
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
	all := []step{
		{"create the project", `insert into projects (key, name, default_assignee) values ('SHAPE', 'Issue shape', 'shape-seed')`, nil},
		{"create the issue, the host, the children and the blocked issues", `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select 'SHAPE-' || n, 'SHAPE', n, 'Issue shape ' || n,
			       case when n between 3 and 2 + $1 then $2 end, $3::jsonb, 'U'
			from generate_series(1, 2 + $1 + $4) n`,
			[]any{shape.Children, shapeIssue, shapeActor, shape.BlockedIssues}},
		{"block the issues the issue blocks", `
			insert into issue_links (issue_key, kind, target_key)
			select 'SHAPE-' || n, 'blocked_by', $2 from generate_series(3 + $1, 2 + $1 + $3) n`,
			[]any{shape.Children, shapeIssue, shape.BlockedIssues}},
		{"create the issue's documents, files and pictures", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select $1, 'SHAPE', kind || '-' || n, kind || '-' || n, kind, $5::jsonb
			from (select 'doc' as kind, n from generate_series(1, $2) n
			      union all select 'file', n from generate_series(1, $3) n
			      union all select 'image', n from generate_series(1, $4) n) a`,
			[]any{shapeIssue, shape.Docs, shape.Files, shape.Images, shapeActor}},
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
			[]any{shapeIssue, largest, spread, shape.Docs, shape.VersionBytes, shapeActor}},
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select $1, 'SHAPE', 'cite-' || n, 'cite-' || n, 'doc', $3::jsonb from generate_series(1, $2) n`,
			[]any{shapeHost, shape.CitingDocuments, shapeActor}},
		// Block b of the citing documents is the (b mod documents)'th document's: the current
		// relations come first, so every document holds a current one where there are enough.
		{"list the citing blocks", `
			create temporary table shape_blocks on commit drop as
			select a.id as artifact_id, a.ref_key || '#b' || b as node_id, 'b' || b as block_id,
			       b <= $3 as current, b <= $4 as twice
			from generate_series(1, $2) b
			join artifacts a on a.issue_key = $5 and a.slug = 'cite-' || ((b - 1) % $1 + 1)`,
			[]any{shape.CitingDocuments, shape.BlockRelations, shape.CurrentRelations, shape.TupleRows - shape.BlockRelations, shapeHost}},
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
			[]any{shapeIssue, shapeActor}},
		{"carry the current relations", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, 'issue', $1, 'mentions', 1, 'block', node_id from shape_blocks where current`,
			[]any{shapeIssue}},
		{"mention the issue from the citing documents", `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select 'artifact', a.id::text, 'issue', $1 from artifacts a
			where a.issue_key = $2 and substr(a.slug, 6)::int <= $3`,
			[]any{shapeIssue, shapeHost, shape.DocumentMentions}},
	}
	all = append(all, itemSteps("comment", "body", true, shape.Comments)...)
	all = append(all, itemSteps("message", "body", false, shape.Messages)...)
	all = append(all, itemSteps("ask", "question", true, shape.Asks)...)
	return all
}

// openAsks writes the issue's own open asks, each with the event that opened it, which the issue
// read reads an open ask's identity from.
func openAsks(ctx context.Context, tx pgx.Tx, count int) error {
	return appendAskOpenings(ctx, tx, shapeIssue, "open the issue's asks", `
		insert into asks (issue_key, author, question)
		select $1, $2::jsonb, 'An open question of the issue ' || n || '?' from generate_series(1, $3) n
		returning id::text, question`, shapeIssue, shapeActor, count)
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
			}, model.ReferenceChanges{}),
		}); err != nil {
			return fmt.Errorf("append the opening of ask %s: %w", ask.ID, err)
		}
	}
	return nil
}

// itemCites is the text every item the seed writes to cite the issue holds, by which the seed
// reads its items back: the host holds no other.
const itemCites = "Cites the shaped issue."

// itemSteps writes links.Items items of kind under the host, their text column holding itemCites,
// with each item's own mention of the issue; then one current block of each citing the issue, and
// a second for the first (Links - Items) of them, in its blocks and block-refs tables. revised
// says the blocks table carries the revision a block changed at. The citing asks' opening events
// are seed's to append, after every step.
func itemSteps(kind, text string, revised bool, links ItemLinks) []step {
	table := kind + "s"
	blocks := kind + "_blocks"
	refs := kind + "_block_refs"
	revision, revisionValue := "", ""
	if revised {
		revision, revisionValue = ", changed_revision", ", 1"
	}
	listed := "shape_" + kind + "_blocks"
	return []step{
		{"create the citing " + table, `
			insert into ` + table + ` (issue_key, author, ` + text + `)
			select $1, $2::jsonb, $3 from generate_series(1, $4)`,
			[]any{shapeHost, shapeActor, itemCites, links.Items}},
		{"mention the issue from the citing " + table, `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select '` + kind + `', id::text, 'issue', $1 from ` + table + ` where issue_key = $2 and ` + text + ` = $3`,
			[]any{shapeIssue, shapeHost, itemCites}},
		{"list the citing " + table + "' blocks", `
			create temporary table ` + listed + ` on commit drop as
			select s.id, 'b' || b as block_id, '` + kind + `/' || s.id || '#b' || b as node_id, b - 1 as position
			from (select id, row_number() over (order by id) as place from ` + table + `
			      where issue_key = $2 and ` + text + ` = $3) s
			cross join generate_series(1, 2) b
			where b = 1 or s.place <= $1`,
			[]any{links.Links - links.Items, shapeHost, itemCites}},
		{"index the citing " + table + "' blocks", `
			insert into ` + blocks + ` (` + kind + `_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at` + revision + `)
			select id, block_id, node_id, position, 'paragraph', 'sha', 'excerpt', now(), now()` + revisionValue + ` from ` + listed, nil},
		{"cite the issue from the citing " + table + "' blocks", `
			insert into ` + refs + ` (` + kind + `_id, block_id, from_node, to_kind, to_id, kind)
			select id, block_id, node_id, 'issue', $1, 'mentions' from ` + listed,
			[]any{shapeIssue}},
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
	"comment_block_links":      `select count(*) from comment_block_refs where to_kind = 'issue' and to_id = $1`,
	"message_block_links":      `select count(*) from message_block_refs where to_kind = 'issue' and to_id = $1`,
	"ask_block_links":          `select count(*) from ask_block_refs where to_kind = 'issue' and to_id = $1`,
	"graph_edges_to_the_issue": `select count(*) from graph_edges where to_kind = 'issue' and to_id = $1`,
}
