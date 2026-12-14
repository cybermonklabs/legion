package readingcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedFile is the census's seeded database: one stored text of each class and a control in each
// source (scripts/dispatch/__fixtures__/reading-change-census-seed.json), written as Dispatch
// stores each one.
type seedFile struct {
	Project string     `json:"project"`
	Items   []seedItem `json:"items"`
}

type seedItem struct {
	Name        string        `json:"name"`
	Source      string        `json:"source"`
	Artifact    string        `json:"artifact"`
	Versions    []seedVersion `json:"versions"`
	Body        string        `json:"body"`
	RepliesTo   string        `json:"replies_to"`
	Question    string        `json:"question"`
	Options     []seedOption  `json:"options"`
	Answer      string        `json:"answer"`
	Resolution  string        `json:"resolution"`
	Description string        `json:"description"`
	Live        string        `json:"live_markdown"`
}

type seedVersion struct {
	Markdown string `json:"markdown"`
	Approved bool   `json:"approved"`
	Reason   string `json:"reason"`
}

type seedOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

const seedActor = `{"kind":"person","id":"seed@example.com","name":"Seed"}`

func (item seedItem) replyTarget(blocks map[string]string) (any, error) {
	if item.RepliesTo == "" {
		return nil, nil
	}
	node, ok := blocks[item.RepliesTo]
	if !ok {
		return nil, fmt.Errorf("seed item %s: reply block %q was not seeded", item.Name, item.RepliesTo)
	}
	return node, nil
}

func TestReadingCensusSeedReplyTargets(t *testing.T) {
	t.Parallel()
	blocks := map[string]string{
		"comment-answered#0": "comment/c#b-code",
		"comment-answered#1": "comment/c#b-list",
	}
	for _, tc := range []struct {
		name      string
		reference string
		want      any
		wantError bool
	}{
		{name: "no reply"},
		{name: "indexed block", reference: "comment-answered#0", want: "comment/c#b-code"},
		{name: "missing block", reference: "comment-answered#2", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item := seedItem{Name: "reply", RepliesTo: tc.reference}
			got, err := item.replyTarget(blocks)
			if (err != nil) != tc.wantError {
				t.Fatalf("reply target error = %v, want error %v", err, tc.wantError)
			}
			if got != tc.want {
				t.Fatalf("reply target = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadingCensusSeed(t *testing.T) {
	dsn, path := os.Getenv("READING_CENSUS_SEED_DSN"), os.Getenv("READING_CENSUS_SEED_FILE")
	if dsn == "" || path == "" {
		t.Skip("READING_CENSUS_SEED_DSN and READING_CENSUS_SEED_FILE name the database and the seed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var seed seedFile
	if err := json.Unmarshal(data, &seed); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	opened, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	issue := seed.Project + "-1"
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'seed@example.com')`, seed.Project)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, 1, 'Seed', $3, 'm')`,
		issue, seed.Project, seedActor)
	artifacts := map[string]string{}
	items := map[string]string{}
	// The block ids a reply may name: "<item name>#<position>" is the stored block of that item at
	// that position, which the seed writes into the block index as itemblocks.Split cuts it.
	blocks := map[string]string{}
	for _, item := range seed.Items {
		switch item.Source {
		case "document-version", "live-document":
			artifacts[item.Artifact] = writeDocument(t, ctx, conn, seed.Project, issue, item)
		case "issue-comment", "document-comment":
			var id string
			var issueKey, artifact any
			if item.Source == "issue-comment" {
				issueKey = issue
			} else {
				artifact = artifacts[item.Artifact]
			}
			repliesTo, err := item.replyTarget(blocks)
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, `insert into comments (issue_key, artifact_id, author, body, replies_to_block)
				values ($1, $2, $3, $4, $5) returning id`, issueKey, artifact, seedActor, item.Body, repliesTo).Scan(&id); err != nil {
				t.Fatalf("comment %s: %v", item.Name, err)
			}
			items[item.Name] = id
			cut, err := itemblocks.Split(item.Body)
			if err != nil {
				t.Fatalf("split comment %s: %v", item.Name, err)
			}
			for position, block := range cut {
				blockID := fmt.Sprintf("b-%s-%d", item.Name, position)
				node := "comment/" + id + "#" + blockID
				exec(`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
					values ($1, $2, $3, $4, $5, $6, '', 1, now())`, id, blockID, node, position, block.Type, block.Hash)
				blocks[item.Name+"#"+strconv.Itoa(position)] = node
			}
		case "issue-message", "direct-message":
			var id string
			var issueKey, target any
			if item.Source == "issue-message" {
				issueKey = issue
			} else {
				target = "session:seed"
			}
			repliesTo, err := item.replyTarget(blocks)
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, `insert into messages (issue_key, target, author, body, replies_to_block)
				values ($1, $2, $3, $4, $5) returning id`, issueKey, target, seedActor, item.Body, repliesTo).Scan(&id); err != nil {
				t.Fatalf("message %s: %v", item.Name, err)
			}
			items[item.Name] = id
		case "ask":
			options, err := json.Marshal(item.Options)
			if err != nil {
				t.Fatal(err)
			}
			// An ask holds an answer only while answered and a resolution only once resolved
			// (asks_answer_state_check, asks_resolution_state_check).
			state := "open"
			var answer, resolution any
			if item.Answer != "" {
				state, answer = "answered", fmt.Sprintf(`{"text":%q,"by":%s}`, item.Answer, seedActor)
			}
			if item.Resolution != "" {
				state, resolution = "resolved", fmt.Sprintf(`{"reason":%q,"by":%s}`, item.Resolution, seedActor)
			}
			var id string
			if err := conn.QueryRow(ctx, `insert into asks (issue_key, author, question, options, state, answer, resolution)
				values ($1, $2, $3, $4, $5, $6, $7) returning id`, issue, seedActor, item.Question, string(options), state, answer, resolution).Scan(&id); err != nil {
				t.Fatalf("ask %s: %v", item.Name, err)
			}
			items[item.Name] = id
		case "priority-description":
			attributes, err := json.Marshal(map[string]string{"title": item.Name, "description": item.Description})
			if err != nil {
				t.Fatal(err)
			}
			exec(`insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('priority', $1, 'priority', 'public', 'open', $2, now(), $3, 1)`, item.Name, string(attributes), seedActor)
			items[item.Name] = item.Name
		default:
			t.Fatalf("seed item %s: unknown source %q", item.Name, item.Source)
		}
	}
	written, err := json.Marshal(map[string]any{"artifacts": artifacts, "items": items})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(string(written))
}

// writeDocument stores a document's versions, an approved version's review, and its live state:
// the update that writes the last version's tree, and, where the item names live Markdown, a
// second update to that Markdown's tree, which no version holds yet.
func writeDocument(t *testing.T, ctx context.Context, conn *pgx.Conn, project, issue string, item seedItem) string {
	t.Helper()
	var artifact string
	if err := conn.QueryRow(ctx, `insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
		values ($1, $2, $3, $3, 'doc', $4) returning id`, project, issue, item.Artifact, seedActor).Scan(&artifact); err != nil {
		t.Fatalf("artifact %s: %v", item.Artifact, err)
	}
	for index, version := range item.Versions {
		if _, err := conn.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
			artifact, index+1, version.Markdown); err != nil {
			t.Fatalf("version %d of %s: %v", index+1, item.Artifact, err)
		}
		if version.Approved || version.Reason != "" {
			state := "changes_requested"
			if version.Approved {
				state = "approved"
			}
			if _, err := conn.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, actor, reason) values ($1, $2, $3, $4, $5)`,
				artifact, index+1, state, seedActor, version.Reason); err != nil {
				t.Fatalf("review of version %d of %s: %v", index+1, item.Artifact, err)
			}
		}
	}
	if item.Source != "live-document" || len(item.Versions) == 0 {
		return artifact
	}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	updates := [][]byte{}
	minted := 0
	mint := func() string {
		minted++
		return fmt.Sprintf("b-%s-%d", item.Artifact, minted)
	}
	for _, markdown := range []string{item.Versions[len(item.Versions)-1].Markdown, item.Live} {
		if markdown == "" {
			continue
		}
		tree, err := pmdoc.ParseWithBlockIDs(markdown, mint)
		if err != nil {
			t.Fatalf("live %s: %v", item.Artifact, err)
		}
		before := doc.StateVector()
		doc.Transact(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, frag, tree) })
		if err != nil {
			t.Fatalf("live %s: %v", item.Artifact, err)
		}
		updates = append(updates, crdt.EncodeStateAsUpdateV1(doc, before))
	}
	for index, update := range updates {
		if _, err := conn.Exec(ctx, `insert into doc_updates (artifact_id, version, update) values ($1, $2, $3)`,
			artifact, index+1, update); err != nil {
			t.Fatalf("update %d of %s: %v", index+1, item.Artifact, err)
		}
	}
	return artifact
}
