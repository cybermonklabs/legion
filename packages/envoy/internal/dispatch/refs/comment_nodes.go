package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CommentStoreJoins = `
		left join artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
		left join artifacts owner on owner.id = c.artifact_id`

var CommentInTheStore = `(anchor.ref_key is null or octet_length(anchor.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `)
		  and (owner.ref_key is null or octet_length(owner.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `)`

const CommentScopeJoins = `
		left join issues issue on issue.key = c.issue_key
		left join comments head on head.id = c.reply_to`

const CommentScopeColumns = `coalesce(issue.project_key, owner.project_key, ''), coalesce(owner.session_id, ''),
		       coalesce(c.direct_session_id, ''), coalesce(head.author, c.author)`

type CommentScopeRow struct {
	project, fileSession, directSession string
	head                                []byte
}

func (r *CommentScopeRow) Targets() []any {
	return []any{&r.project, &r.fileSession, &r.directSession, &r.head}
}

func (r CommentScopeRow) Scope() (string, []string, error) {
	var head model.Actor
	if err := json.Unmarshal(r.head, &head); err != nil {
		return "", nil, fmt.Errorf("read the author of a comment's thread head: %w", err)
	}
	project, parties := graphstore.CommentScope(r.project, r.fileSession, r.directSession, head)
	return project, parties, nil
}

type commentRow struct {
	id        string
	author    model.Actor
	createdAt time.Time
	anchor    string
	owner     string
	event     int64
	project   string
	parties   []string
}

func CommentsNamingNoNode(ctx context.Context, q store.Queryer, ids []string, causes []int64) (CommentWrite, error) {
	rows, err := q.Query(ctx, `
		select c.id::text, c.author, c.created_at,
		       coalesce(anchor.ref_key, ''), coalesce(owner.ref_key, ''), named.cause,
		       `+CommentScopeColumns+`
		from unnest($1::uuid[], $2::bigint[]) as named (id, cause)
		join comments c on c.id = named.id`+CommentStoreJoins+CommentScopeJoins+`
		where c.node_kind is null and `+CommentInTheStore+`
		order by c.id
	`, ids, causes)
	if err != nil {
		return CommentWrite{}, fmt.Errorf("read the comments the events name that name no node: %w", err)
	}
	batch, err := scanCommentRows(rows)
	if err != nil {
		return CommentWrite{}, err
	}
	return commentWriteOf(batch), nil
}

// LockCommentOwnersWithin is LockCommentOwners with bound for every lock together. The server ends the
// statement that waits past it, and the error is a store.ErrLockBound.
func LockCommentOwnersWithin(ctx context.Context, tx pgx.Tx, ids []string, bound time.Duration) error {
	deadline := time.Now().Add(bound)
	left := func() error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(deadline))); err != nil {
			return fmt.Errorf("bound the locks of %d comments: %w", len(ids), err)
		}
		return nil
	}
	if err := lockCommentOwners(ctx, tx, ids, left); err != nil {
		return store.PastLockBound(ctx, err)
	}
	if _, err := tx.Exec(ctx, `set local statement_timeout to default`); err != nil {
		return fmt.Errorf("lift the bound of the locks of %d comments: %w", len(ids), err)
	}
	return nil
}

func LockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string) error {
	return lockCommentOwners(ctx, tx, ids, func() error { return nil })
}

func lockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string, beforeLock func() error) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select distinct issue_key, artifact_id::text, direct_session_id from comments where id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	var owners []store.Owner
	var sessions []string
	for rows.Next() {
		var issueKey, artifactID, session *string
		if err := rows.Scan(&issueKey, &artifactID, &session); err != nil {
			rows.Close()
			return fmt.Errorf("read the owner of a comment: %w", err)
		}
		if owner := store.OwnerOf(issueKey, artifactID); owner != nil {
			owners = append(owners, *owner)
		}
		if session != nil {
			sessions = append(sessions, *session)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	if err := beforeLock(); err != nil {
		return err
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock comments %v: %w", ids, err)
	}
	if err := beforeLock(); err != nil {
		return err
	}
	if err := store.ExecLockWait(ctx, tx, `
		select 1 from comments
		where id = any($1::uuid[]) and issue_key is null and artifact_id is null
		order by id for no key update
	`, ids); err != nil {
		return fmt.Errorf("lock comments %v owned by sessions %v: %w", ids, sessions, err)
	}
	return nil
}

// OwnersOfComments answers the owners of the comments ids, whose events are causes, for as many of
// the first of those events as have at most most owners (store.OwnersOfFirst). before is the first
// event whose comment is left, and zero where none is.
func OwnersOfComments(ctx context.Context, q store.Queryer, ids []string, causes []int64, most int) (owners []store.Owner, before int64, err error) {
	if len(ids) == 0 {
		return nil, 0, nil
	}
	rows, err := q.Query(ctx, `
		select named.cause, c.issue_key, c.artifact_id::text
		from unnest($1::uuid[], $2::bigint[]) as named (id, cause)
		join comments c on c.id = named.id
		order by named.cause
	`, ids, causes)
	if err != nil {
		return nil, 0, fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	var byCause []int64
	var held []store.Owner
	var cause int64
	var issueKey, artifactID *string
	if _, err := pgx.ForEachRow(rows, []any{&cause, &issueKey, &artifactID}, func() error {
		owner := store.OwnerOf(issueKey, artifactID)
		if owner == nil {
			owner = &store.Owner{}
		}
		byCause, held = append(byCause, cause), append(held, *owner)
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	taken, owners := store.OwnersOfFirst(held, most)
	if taken < len(held) {
		before = byCause[taken]
	}
	return owners, before, nil
}

func scanCommentRows(rows pgx.Rows) ([]commentRow, error) {
	defer rows.Close()
	var batch []commentRow
	for rows.Next() {
		var row commentRow
		var author []byte
		var scope CommentScopeRow
		if err := rows.Scan(append([]any{&row.id, &author, &row.createdAt, &row.anchor, &row.owner, &row.event}, scope.Targets()...)...); err != nil {
			return nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		if err := json.Unmarshal(author, &row.author); err != nil {
			return nil, fmt.Errorf("read the author of comment %s: %w", row.id, err)
		}
		var err error
		if row.project, row.parties, err = scope.Scope(); err != nil {
			return nil, fmt.Errorf("read the scope of comment %s: %w", row.id, err)
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

type CommentWrite struct {
	Nodes          []graphstore.Node
	Tuples         []graphstore.Tuple
	ids            []string
	baseAttributes int64
}

func (w CommentWrite) Comments() int { return len(w.ids) }

func (w CommentWrite) BaseAttributes() int64 { return w.baseAttributes }

func (w CommentWrite) Queue(b *store.WriteBatch) {
	graphstore.QueueWrite(b, w.Nodes, w.Tuples)
	b.Queue("name the nodes of a comment batch on their rows", `
		update comments c
		set node_kind = $3, node_address = p.address
		from unnest($1::text[], $2::text[]) as p (id, address)
		where c.id = p.id::uuid
	`, w.ids, w.ids, graphstore.KindComment)
}

func commentWriteOf(batch []commentRow) CommentWrite {
	write := CommentWrite{Nodes: make([]graphstore.Node, 0, 2*len(batch)), ids: make([]string, 0, len(batch))}
	written := map[[2]string]struct{}{}
	for _, row := range batch {
		var node graphstore.Node
		node, write.Tuples = graphstore.CommentFacts(write.Tuples, row.id, row.author, row.createdAt, row.event, row.anchor, row.owner, row.project, row.parties)
		write.Nodes = append(write.Nodes, node)
		if authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, row.id, row.author, row.createdAt, row.event); named {
			for _, author := range authors {
				if _, made := written[[2]string{author.Type.Kind(), author.ID}]; !made {
					written[[2]string{author.Type.Kind(), author.ID}] = struct{}{}
					author.Restates = true
					write.Nodes = append(write.Nodes, author)
				}
			}
			write.Tuples = append(write.Tuples, facts...)
		}
		write.ids = append(write.ids, row.id)
		write.baseAttributes += 2
		if row.project != "" || len(row.parties) > 0 {
			write.baseAttributes++
		}
	}
	return write
}
