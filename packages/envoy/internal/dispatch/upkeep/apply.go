package upkeep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type issueTextMark struct {
	id        int64
	xid       pgtype.Uint64
	writtenAt time.Time
	body      *string
}

type issueApplied struct {
	ids                        []int64
	queued, satisfied, repairs int
}

// applyIssue runs with the issue's owner and slot already locked. The first read
// happened before those locks; a fresh read includes every mark of the issue that
// committed before we took its slot, and later writers wait until this batch commits.
func (r *runner) applyIssue(ctx context.Context, tx pgx.Tx, key string) (issueApplied, error) {
	var applied issueApplied
	rows, err := tx.Query(ctx, `select m.id, m.source, m.xid, m.written_at,
		case when m.source = 'issue_text' then issue_embedding_text(m.title, v.markdown) end
		from search_upkeep_marks m
		left join artifact_versions v on m.source = 'issue_text' and v.id = m.version_id
		where m.source = any($1) and m.source in ('issue_text', 'issue_item') and m.key = $2
		  and pg_visible_in_snapshot(m.xid, pg_current_snapshot()) order by m.id`, OwnSources, key)
	if err != nil {
		return applied, err
	}
	var texts []issueTextMark
	for rows.Next() {
		var m issueTextMark
		var source string
		if err := rows.Scan(&m.id, &source, &m.xid, &m.writtenAt, &m.body); err != nil {
			rows.Close()
			return applied, err
		}
		applied.ids = append(applied.ids, m.id)
		if source == "issue_text" {
			texts = append(texts, m)
		}
	}
	if err := rows.Err(); err != nil {
		return applied, err
	}
	if len(texts) == 0 {
		return applied, nil
	}
	// Read preserved markdown after reading the version rows, and let it win. A
	// replacement and its preservation commit together, so either read can see it.
	ids := make([]int64, len(texts))
	for i, m := range texts {
		ids[i] = m.id
	}
	kept, err := tx.Query(ctx, `select m.id, issue_embedding_text(m.title, t.markdown)
		from search_upkeep_mark_texts t join search_upkeep_marks m on m.id = t.mark_id
		where m.source = any($1) and m.id = any($2) order by m.id`, OwnSources, ids)
	if err != nil {
		return applied, err
	}
	for i := 0; kept.Next(); {
		var id int64
		var body *string
		if err := kept.Scan(&id, &body); err != nil {
			kept.Close()
			return applied, err
		}
		for texts[i].id < id {
			i++
		}
		texts[i].body = body
	}
	if err := kept.Err(); err != nil {
		return applied, err
	}
	if r.afterIssueMarks != nil {
		if err := r.afterIssueMarks(ctx); err != nil {
			return applied, err
		}
	}

	var storedHash, queuedHash, vectorHash *string
	if err := tx.QueryRow(ctx, `select embedded_hash,
		case when embedding is not null then embedded_hash end
		from embeddings where kind = 'issue' and id = $1 for share`, key).
		Scan(&storedHash, &vectorHash); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return applied, err
	}
	if err := tx.QueryRow(ctx, `select content_hash from embedding_queue where kind = 'issue' and id = $1`, key).
		Scan(&queuedHash); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return applied, err
	}
	previous := ""
	if queuedHash != nil {
		previous = *queuedHash
	} else if storedHash != nil {
		previous = *storedHash
	}

	notify := false
	for _, m := range texts {
		if m.body == nil { // The issue was deleted in this write.
			if err := clearIssueQueue(ctx, tx, key); err != nil {
				return applied, err
			}
			previous = ""
			continue
		}
		hash := contentHash(*m.body)
		if hash == previous {
			continue
		}
		previous = hash
		satisfied := vectorHash != nil && *vectorHash == hash
		outcome := "queued"
		if satisfied {
			outcome = "satisfied"
			applied.satisfied++
		} else {
			applied.queued++
			notify = true
		}
		if err := applyEnqueue(ctx, tx, key, *m.body, hash, outcome, m.xid, &m.writtenAt, satisfied); err != nil {
			return applied, err
		}
	}

	var body string
	err = tx.QueryRow(ctx, `select issue_embedding_text(title, issue_embedding_spec(key)) from issues where key = $1`, key).Scan(&body)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if err := clearIssueQueue(ctx, tx, key); err != nil {
			return applied, err
		}
	case err != nil:
		return applied, err
	default:
		if hash := contentHash(body); hash != previous {
			satisfied := vectorHash != nil && *vectorHash == hash
			if err := applyEnqueue(ctx, tx, key, body, hash, "repair", pgtype.Uint64{}, nil, satisfied); err != nil {
				return applied, err
			}
			notify = notify || !satisfied
			applied.repairs++
		}
	}
	if notify {
		if _, err := tx.Exec(ctx, `select pg_notify('dispatch_embeddings', '')`); err != nil {
			return applied, err
		}
	}
	return applied, nil
}

func contentHash(text string) string {
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:])
}

// The queue transition and its witness commit together. The two modifying CTEs
// are mutually exclusive: a text already held by the vector needs no queue row.
func applyEnqueue(ctx context.Context, tx pgx.Tx, key, body, hash, outcome string, xid pgtype.Uint64, writtenAt *time.Time, satisfied bool) error {
	_, err := tx.Exec(ctx, `with removed as (
		delete from embedding_queue where kind = 'issue' and id = $1 and $7
	), queued as (
		insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, pending_since)
		select 'issue', $1, $2, $3, embeddings_owner_project_key('issue', $1), coalesce($4, now()) where not $7
		on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot,
		  content_hash = excluded.content_hash, project_key = excluded.project_key, pending_since = excluded.pending_since,
		  covers = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(), dead = false, dead_model = null
	)
	insert into search_upkeep_enqueues (write_xid, written_at, kind, id, content_hash, outcome)
	values ($5, coalesce($4, now()), 'issue', $1, $3, $6)`, key, body, hash, writtenAt, xid, outcome, satisfied)
	return err
}

func clearIssueQueue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `delete from embedding_queue where kind = 'issue' and id = $1`, key)
	return err
}

// SaveIssueClasses removes missing issue rows and saves changed classes from the
// previous and current CTEs, in issue key order.
const SaveIssueClasses = `removed as (
	delete from search_upkeep_issues s using previous p where s.key = p.key
	and not exists (select from current c where c.key = p.key)
), saved as (
	insert into search_upkeep_issues as s (key, has_text, matched, model, dead, waited_since)
	select key, has_text, matched, model, dead, waited_since from current order by key
	on conflict (key) do update set has_text = excluded.has_text, matched = excluded.matched,
	  model = excluded.model, dead = excluded.dead, waited_since = excluded.waited_since
	where (s.has_text, s.matched, s.model, s.dead, s.waited_since) is distinct from
	  (excluded.has_text, excluded.matched, excluded.model, excluded.dead, excluded.waited_since)
)`

func applyIssueClasses(ctx context.Context, tx pgx.Tx, keys []string, deltas map[class]int64) error {
	rows, err := tx.Query(ctx, `with previous as materialized (
		select key, has_text, matched, model, dead from search_upkeep_issues
		where key = any($1) order by key for update
	), current as materialized (
		select * from search_upkeep_issue_classes($1)
	), `+SaveIssueClasses+`
	select model, matched, dead, sum(items)::bigint from (
		select model, matched, dead, -1 as items from previous where has_text
		union all select model, matched, dead, 1 from current where has_text
	) changes group by model, matched, dead having sum(items) <> 0`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		c := class{kind: "issue"}
		var n int64
		if err := rows.Scan(&c.model, &c.matched, &c.dead, &n); err != nil {
			return fmt.Errorf("read the issue class changes: %w", err)
		}
		deltas[c] += n
	}
	return rows.Err()
}
