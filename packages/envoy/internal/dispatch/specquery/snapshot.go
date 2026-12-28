package specquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const payloadVersion = "requirements-read/1"

type Snap struct {
	Revision   int64
	Digest     string
	Definition string
	Record     []byte
	Payload    json.RawMessage
	TakenAt    time.Time
}

const headSQL = `select revision,digest,definition from spec_query_heads where issue_key=$1`

// Before marking, a rollback build can add facts without advancing the head.
// A current read accounts for these without writing. The next locked write
// records the same adjustment before it takes a snapshot or changes a node.
const visibleHeadSQL = `select h.revision+greatest(c.total-h.fact_count,0)+c.pending,
	case when c.total>h.fact_count then '' else h.digest end,h.definition
	from spec_query_heads h cross join lateral (` + graphstore.SpecFactCounts + `) c
	where h.issue_key=$1`

// Current requires one repeatable read for the head, nodes and accompanying
// evidence. A read alone never creates an approvable snapshot.
func Current(ctx context.Context, tx pgx.Tx, issue string) (Answer, error) {
	var head Snap
	err := tx.QueryRow(ctx, visibleHeadSQL, issue).Scan(&head.Revision, &head.Digest, &head.Definition)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Answer{}, err
	}
	answer, _, err := build(ctx, tx, issue, head)
	return answer, err
}

func build(ctx context.Context, tx pgx.Tx, issue string, head Snap) (Answer, []byte, error) {
	query, err := Read(ctx, tx, issue)
	if err != nil {
		return Answer{}, nil, err
	}
	record := Record(query)
	digest := Digest(record)
	if head.Definition != "" && (head.Definition != Definition || head.Digest != "" && head.Digest != digest) {
		return Answer{}, nil, fmt.Errorf("the specification of %s disagrees with revision %d", issue, head.Revision)
	}
	answer, err := render(ctx, tx, issue, query)
	answer.Revision, answer.Digest = head.Revision, digest
	return answer, record, err
}

// Initialize locks the first revision before reading any nodes that predate
// the head protocol. Marking alone must not create a review snapshot.
func Initialize(ctx context.Context, tx pgx.Tx, issue string) error {
	_, err := tx.Exec(ctx, `insert into spec_query_heads as h (issue_key,revision,digest,definition)
		values ($1,0,$2,$3) on conflict (issue_key) do update set revision=h.revision`, issue, Digest(nil), Definition)
	if err != nil {
		return err
	}
	query, err := Read(ctx, tx, issue)
	if err != nil {
		return err
	}
	return graphstore.RefreshSpecHead(ctx, tx, issue, query, false)
}

// Snapshot holds the same row as the writer until the surrounding approval
// transaction commits. If two reviewers arrive together, both use the first
// persisted answer, including the database's canonical JSON and timestamp.
func Snapshot(ctx context.Context, tx pgx.Tx, issue string) (Snap, error) {
	var head Snap
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select from spec_query_heads h cross join (`+graphstore.SpecFactCounts+`) c
		where h.issue_key=$1 and (c.total>h.fact_count or c.pending>0))`, issue).Scan(&pending); err != nil {
		return Snap{}, err
	}
	if pending {
		if err := Initialize(ctx, tx, issue); err != nil {
			return Snap{}, err
		}
	}
	lock := func() error {
		return tx.QueryRow(ctx, headSQL+` for share`, issue).Scan(&head.Revision, &head.Digest, &head.Definition)
	}
	err := lock()
	if errors.Is(err, pgx.ErrNoRows) {
		if err := Initialize(ctx, tx, issue); err != nil {
			return Snap{}, err
		}
		if err := lock(); err != nil {
			return Snap{}, err
		}
	} else if err != nil {
		return Snap{}, err
	}
	// A rollback writer on an unmarked ancestor does not take this lock.
	// Only store a newly rendered answer if the displayed facts stayed put.
	var answer Answer
	var record []byte
	for {
		if s, err := Stored(ctx, tx, issue, head.Revision); !errors.Is(err, pgx.ErrNoRows) {
			return s, err
		}
		answer, record, err = build(ctx, tx, issue, head)
		if err != nil {
			return Snap{}, err
		}
		var visible Snap
		if err := tx.QueryRow(ctx, visibleHeadSQL, issue).Scan(&visible.Revision, &visible.Digest, &visible.Definition); err != nil {
			return Snap{}, err
		}
		if visible.Revision == head.Revision {
			break
		}
		head = visible
	}
	payload, err := json.Marshal(answer)
	if err != nil {
		return Snap{}, err
	}
	if _, err := tx.Exec(ctx, `insert into spec_query_snapshots (issue_key,revision,digest,definition,record,payload,payload_version)
		values ($1,$2,$3,$4,$5,$6::jsonb,$7) on conflict (issue_key,revision) do nothing`,
		issue, head.Revision, answer.Digest, Definition, record, payload, payloadVersion); err != nil {
		return Snap{}, err
	}
	return Stored(ctx, tx, issue, head.Revision)
}

func Stored(ctx context.Context, q store.Queryer, issue string, revision int64) (Snap, error) {
	var s Snap
	var version string
	err := q.QueryRow(ctx, `select revision,digest,definition,record,payload,payload_version,taken_at
		from spec_query_snapshots where issue_key=$1 and revision=$2`, issue, revision).
		Scan(&s.Revision, &s.Digest, &s.Definition, &s.Record, &s.Payload, &version, &s.TakenAt)
	if err != nil {
		return Snap{}, err
	}
	if version != payloadVersion || s.Definition != Definition || s.Digest != Digest(s.Record) {
		return Snap{}, fmt.Errorf("unrecognized or inconsistent specification snapshot of %s at revision %d", issue, revision)
	}
	return s, nil
}
