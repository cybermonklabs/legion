package refs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A read of a run's own address answers its frames as they stood when it checked the run's
// sources: a citation of a source its reader cannot read, committed by the running answer between
// the read's two reads, is answered neither as a frame nor as a withdrawal, and the next read
// withdraws the answer.
func TestTheReadOfARunsAddressAnswersNoCitationCommittedDuringIt(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	const (
		textMarker = "The answer's text marker."
		vaultIssue = "VAULT-1"
	)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('VAULT', 'VAULT', 'alice')`,
		`update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('VAULT-1', 'VAULT', 1, 'Vault title', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the private project bob cannot read: %v", err)
		}
	}
	var run string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"bob"}', '', 'Where is the vault?', now() + interval '10 minutes')
			returning id::text
		`).Scan(&run); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, $2, $3::jsonb)`,
			run, contracts.GoingEventText, `{"text":"`+textMarker+`"}`); err != nil {
			return err
		}
		_, err := graphstore.WriteRun(ctx, tx, run)
		return err
	}); err != nil {
		t.Fatalf("record bob's running answer with its first words: %v", err)
	}

	cited := false
	betweenInteractionReads = func() {
		if cited {
			return
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values ($1::uuid, 2, $2, $3::jsonb)`,
				run, contracts.GoingEventItem, `{"kind":"issue","id":"`+vaultIssue+`","title":"Vault title","href":"/issues/`+vaultIssue+`"}`); err != nil {
				return err
			}
			frames, err := graphstore.ReadRunFrames(ctx, tx, run, true)
			if err != nil {
				return err
			}
			batch := &pgx.Batch{}
			for _, frame := range frames {
				if err := graphstore.QueueFrameTuple(batch, frame); err != nil {
					return err
				}
			}
			return tx.SendBatch(ctx, batch).Close()
		}); err != nil {
			t.Errorf("commit the answer's citation of %s during the read: %v", vaultIssue, err)
			return
		}
		cited = true
	}
	t.Cleanup(func() { betweenInteractionReads = nil })

	read := func(when string) string {
		t.Helper()
		node, found, err := Node(ctx, pool, model.BrowserActor("bob"), graphstore.KindInteraction, run, true)
		if err != nil || !found {
			t.Fatalf("bob's read of his run %s: found %t, %v", when, found, err)
		}
		frames, err := json.Marshal(node.Frames)
		if err != nil {
			t.Fatal(err)
		}
		return string(frames)
	}
	during := read("while the answer cites " + vaultIssue)
	if !cited {
		t.Fatalf("the citation of %s never committed: the read made no second read after its first", vaultIssue)
	}
	if !strings.Contains(during, textMarker) || strings.Contains(during, vaultIssue) || strings.Contains(during, contracts.GoingErrorAnswerWithdrawn) {
		t.Errorf("the read during which the answer cited %s answers %s; want the run's frames before the citation, its words alone: one read reads one snapshot",
			vaultIssue, during)
	}
	betweenInteractionReads = nil
	if after := read("after the answer cited " + vaultIssue); strings.Contains(after, textMarker) || strings.Contains(after, vaultIssue) ||
		!strings.Contains(after, contracts.GoingErrorAnswerWithdrawn) {
		t.Errorf("the read after the answer cited %s, which bob cannot read, answers %s; want the withdrawal alone", vaultIssue, after)
	}
}
