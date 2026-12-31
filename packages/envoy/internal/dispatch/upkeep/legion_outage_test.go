package upkeep_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dpopreplay"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestLegionOutageWritesAreUpkept(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openCoverageFixture(t, dropped)
			f.api(t)
			send := outageWriter(t, f)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))

			var issue string
			var comments []string
			var want []outageQueuedItem
			for _, join := range []struct {
				effect             int64
				subject, lastError string
			}{
				{11, "scheduler/first", "launch refused: no pod"},
				{12, "scheduler/second", "launch refused: worker unavailable"},
			} {
				data := send(t, map[string]any{
					"action": "join", "item": int64(1), "effect": join.effect, "kind": "step",
					"subject": join.subject, "episode": join.effect, "last_error": join.lastError,
				})
				var answer struct {
					Project string `json:"project"`
					Item    int64  `json:"item"`
					Issue   string `json:"issue"`
					Ended   bool   `json:"ended"`
				}
				must(t, json.Unmarshal(data, &answer))
				if answer.Project != "UP" || answer.Item != 1 || answer.Issue == "" || answer.Ended {
					t.Fatalf("join answered %+v, want the open outage of UP/1", answer)
				}
				if issue == "" {
					issue = answer.Issue
				} else if answer.Issue != issue {
					t.Fatalf("the second join wrote issue %s, want the existing outage %s", answer.Issue, issue)
				}
				if n := number(t, f, `select count(*) from issues where project_key='UP'`); n != 1 {
					t.Fatalf("the outage has %d issues, want one", n)
				}
				comments = append(comments, fmt.Sprintf(
					"Obligation step of %s, episode %d, is in the outage.\n\nLast start error: %s",
					join.subject, join.effect, join.lastError))

				var cursors docs.BlockIndexCursors
				for {
					must(t, t.Context().Err())
					tick, err := f.documents.ReconcileBlockIndex(t.Context(), cursors, nil)
					must(t, err)
					cursors = tick.Cursor
					if !tick.Full && tick.OwedDocuments == 0 && tick.OwedItems == 0 && tick.OwedItemBlocks == 0 && tick.OwedTexts == 0 {
						break
					}
					if !tick.Full && tick.Documents+tick.Items+tick.ItemBlocks+tick.Texts+tick.Windows+tick.Marked == 0 {
						t.Fatalf("the outage's block index stopped with unpaid work: %+v", tick)
					}
				}
				drain(t, w, f)
				want = outageItemsFromSource(t, f, issue, comments)
				windows := make(map[itemID]itemState)
				for _, item := range want {
					if item.kind != "issue" {
						windows[item.itemID] = itemState{hash(item.text), "UP"}
					}
				}
				requireQueue(t, f, issue, currentText(t, f, issue))
				if mismatches := outageQueueMismatches(t, f.Pool, want); len(mismatches) != 0 {
					t.Fatalf("outage queue differs from its sources: %v", mismatches)
				}
				requireItemState(t, f, windows)
				requireHeadCounts(t, f)
				if mismatches := outageCountMismatches(t, f.Pool); len(mismatches) != 0 {
					t.Fatalf("outage counts differ from their sources: %v", mismatches)
				}
				requireDirectCoverage(t, f, fmt.Sprintf("after outage effect %d", join.effect), "")
			}

			for _, item := range want {
				tx := begin(t, f, pgx.ReadCommitted)
				tag, err := tx.Exec(t.Context(), `delete from embedding_queue where kind=$1 and id=$2`, item.kind, item.id)
				must(t, err)
				if tag.RowsAffected() != 1 {
					t.Fatalf("queue control removed %d rows for %s %s, want one", tag.RowsAffected(), item.kind, item.id)
				}
				mismatches := outageQueueMismatches(t, tx, want)
				missing := fmt.Sprintf("%s %s is not queued", item.kind, item.id)
				if len(mismatches) != 1 || mismatches[0] != missing {
					t.Fatalf("queue control reported %v, want only %q", mismatches, missing)
				}
				t.Logf("queue control fails the source assertion: %s", mismatches[0])
				must(t, tx.Rollback(t.Context()))
			}

			versions := number(t, f, `select count(*) from artifact_versions`)
			tx := begin(t, f, pgx.ReadCommitted)
			tag, err := tx.Exec(t.Context(), `update search_upkeep_counts set items=items+1
				where kind='document_version' and model='' and not matched and not dead`)
			must(t, err)
			if tag.RowsAffected() != 1 {
				t.Fatalf("count control changed %d classes, want the real document_version class", tag.RowsAffected())
			}
			mismatches := outageCountMismatches(t, tx)
			wrong := fmt.Sprintf("document_version count is %d, source wants %d", versions+1, versions)
			if len(mismatches) != 1 || mismatches[0] != wrong {
				t.Fatalf("count control reported %v, want only %q", mismatches, wrong)
			}
			t.Logf("count control fails the source assertion: %s", mismatches[0])
			must(t, tx.Rollback(t.Context()))
		})
	}
}

func outageWriter(t *testing.T, f *fixture) func(*testing.T, map[string]any) []byte {
	t.Helper()
	daemon := daemonWriter(t, f)
	return func(t *testing.T, body map[string]any) []byte {
		t.Helper()
		return daemon(t, http.MethodPost, outagesPath, body)
	}
}

const (
	outagesPath         = "/api/v2/projects/UP/legion-outages"
	fixtureDaemonOfUP   = "legion-daemon:UP"
	fixtureDaemonOrigin = "https://dispatch.example"
)

func daemonWriter(t *testing.T, f *fixture) func(t *testing.T, method, path string, body map[string]any) []byte {
	t.Helper()
	const token = "upkeep-outage-daemon-token"
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: fixtureDaemonOfUP, Person: "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"UP"},
		Scope: ciphertoken.ScopeLegionStatus, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(),
	})
	account := filepath.Join(t.TempDir(), "account-token")
	must(t, os.WriteFile(account, []byte("upkeep-fixture-account-token"), 0600))
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", account),
		Origins:   []string{fixtureDaemonOrigin}, Replay: dpopreplay.NewDPoPProofs(f.Pool),
		Address: auth.ForwardedAddress, WaitArm: testwait.BoundArm(t),
		ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
	})
	must(t, err)
	f.registerAPI(t, func(input *api.DepsInput) {
		input.BrokerTokens = verifier
		input.IssueCreateScope = true
		input.OutageIssueProjects = []string{"UP"}
	})
	var sequence int
	return func(t *testing.T, method, path string, body map[string]any) []byte {
		t.Helper()
		req := request(t, method, path, body)
		req.Header.Del("X-Dispatch-User")
		signed := caller.Signed(t, method, fixtureDaemonOrigin+path, token)
		req.Header.Set("Authorization", signed.Header.Get("Authorization"))
		req.Header.Set("DPoP", signed.Header.Get("DPoP"))
		sequence++
		req.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("upkeep-outage-%d", sequence))
		res := httptest.NewRecorder()
		f.handler.ServeHTTP(res, req)
		return answered(t, res, http.StatusOK)
	}
}

type outageQueuedItem struct {
	itemID
	text string
}

func outageItemsFromSource(t *testing.T, f *fixture, issue string, comments []string) []outageQueuedItem {
	t.Helper()
	const spec = "Legion opened this outage for project UP. Its undelivered obligations are recorded in the comments until the outage ends."
	artifact := textAt(t, f, `select id::text from artifacts where issue_key=$1 and is_primary`, issue)
	if body := textAt(t, f, `select issue_embedding_spec($1)`, issue); strings.TrimSpace(body) != spec {
		t.Fatalf("the outage spec is %q, want %q", body, spec)
	}
	want := []outageQueuedItem{{itemID{"issue", issue}, currentText(t, f, issue)}}
	markdown, blocks, err := f.documents.TextWithBlocks(t.Context(), artifact)
	must(t, err)
	if strings.TrimSpace(markdown) != spec || len(blocks) == 0 {
		t.Fatalf("the outage spec has text %q and %d blocks, want its indexed source text", markdown, len(blocks))
	}
	var documentBlocks []itemblocks.WindowBlock
	for _, block := range blocks {
		documentBlocks = append(documentBlocks, itemblocks.WindowBlock{
			ID: block.ID, Type: block.Type, Text: markdown[block.From:block.To],
		})
	}
	name := textAt(t, f, `select name from artifacts where id=$1`, artifact)
	windows := itemblocks.DocumentWindows(name, documentBlocks)
	if len(windows) == 0 {
		t.Fatal("the outage spec source renders no embedding window")
	}
	for _, window := range windows {
		want = append(want, outageQueuedItem{itemID{"document_block", artifact + "#" + window.IDSuffix}, window.Text})
	}
	if n := number(t, f, `select count(*) from comments where issue_key=$1 and deleted_at is null`, issue); n != len(comments) {
		t.Fatalf("the outage has %d comments, want %d joins' comments", n, len(comments))
	}
	title := textAt(t, f, `select title from issues where key=$1`, issue)
	for _, expected := range comments {
		var id, body string
		must(t, f.Pool.QueryRow(t.Context(), `select id::text, body from comments
			where issue_key=$1 and body=$2 and deleted_at is null`, issue, expected).Scan(&id, &body))
		var ids []string
		must(t, f.Pool.QueryRow(t.Context(), `select array_agg(block_id order by position)
			from comment_blocks where comment_id=$1 and position is not null`, id).Scan(&ids))
		blocks := itemblocks.Split(body)
		if len(blocks) == 0 || len(ids) != len(blocks) {
			t.Fatalf("comment %s has %d source blocks and %d indexed ids", id, len(blocks), len(ids))
		}
		input := make([]itemblocks.WindowBlock, len(blocks))
		for i, block := range blocks {
			input[i] = itemblocks.WindowBlock{ID: ids[i], Type: block.Type, Text: block.Text}
		}
		windows := itemblocks.Windows(title, input)
		if len(windows) == 0 {
			t.Fatalf("comment %s source renders no embedding window", id)
		}
		for _, window := range windows {
			want = append(want, outageQueuedItem{itemID{"comment_block", "comment/" + id + "#" + window.IDSuffix}, window.Text})
		}
	}
	return want
}

func outageQueueMismatches(t *testing.T, q store.Queryer, want []outageQueuedItem) []string {
	t.Helper()
	var mismatches []string
	for _, item := range want {
		var body, sum, project string
		err := q.QueryRow(t.Context(), `select text_snapshot, content_hash, coalesce(project_key, '')
			from embedding_queue where kind=$1 and id=$2`, item.kind, item.id).Scan(&body, &sum, &project)
		if errors.Is(err, pgx.ErrNoRows) {
			mismatches = append(mismatches, fmt.Sprintf("%s %s is not queued", item.kind, item.id))
			continue
		}
		must(t, err)
		if body != item.text || sum != hash(item.text) || project != "UP" {
			mismatches = append(mismatches, fmt.Sprintf("%s %s queues (%q, %q, %q), source wants (%q, %q, UP)",
				item.kind, item.id, body, sum, project, item.text, hash(item.text)))
		}
	}
	return mismatches
}

func outageCountMismatches(t *testing.T, q store.Queryer) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `with kept as (
		select kind, sum(items)::bigint as items from search_upkeep_counts group by kind
	), source as (
		select 'issue'::text as kind, count(*)::bigint as items from issues
		where issue_embedding_text(title, issue_embedding_spec(key)) ~ '[^[:space:]]'
		union all select coalesce(e.kind, q.kind), count(*)::bigint
		from embeddings e full join embedding_queue q using (kind, id)
		where coalesce(e.kind, q.kind) in ('document_block', 'comment_block', 'message_block', 'ask_part')
		and coalesce(q.text_snapshot, e.text_snapshot) ~ '[^[:space:]]'
		group by coalesce(e.kind, q.kind)
		union all select 'document_version', count(*) from artifact_versions
		union all select 'result', count(*) from check_results
		union all select 'handoff', count(*) from handoffs
		union all select 'component', count(*) from components
	)
	select coalesce(k.kind, s.kind), coalesce(k.items, 0), coalesce(s.items, 0)
	from kept k full join source s using (kind)
	where coalesce(k.items, 0) <> coalesce(s.items, 0) order by 1`)
	must(t, err)
	defer rows.Close()
	var mismatches []string
	for rows.Next() {
		var kind string
		var got, want int64
		must(t, rows.Scan(&kind, &got, &want))
		mismatches = append(mismatches, fmt.Sprintf("%s count is %d, source wants %d", kind, got, want))
	}
	must(t, rows.Err())
	return mismatches
}
