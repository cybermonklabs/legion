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
		       coalesce(c.direct_session_id, ''), coalesce(c.carried_role, ''), coalesce(head.author, c.author)`

type CommentScopeRow struct {
	project, fileSession, directSession, carriedRole string
	head                                             []byte
}

func (r *CommentScopeRow) Targets() []any {
	return []any{&r.project, &r.fileSession, &r.directSession, &r.carriedRole, &r.head}
}

func (r CommentScopeRow) Scope() (string, []string, error) {
	var head model.Actor
	if err := json.Unmarshal(r.head, &head); err != nil {
		return "", nil, fmt.Errorf("read the author of a comment's thread head: %w", err)
	}
	project, parties := graphstore.CommentScope(r.project, r.fileSession, r.directSession, r.carriedRole, head)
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

func LockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select distinct issue_key, artifact_id::text from comments where id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	var owners []store.Owner
	for rows.Next() {
		var issueKey, artifactID *string
		if err := rows.Scan(&issueKey, &artifactID); err != nil {
			rows.Close()
			return fmt.Errorf("read the owner of a comment: %w", err)
		}
		if owner := store.OwnerOf(issueKey, artifactID); owner != nil {
			owners = append(owners, *owner)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	if err := store.ExecLockWait(ctx, tx, `
		select 1 from comments
		where id = any($1::uuid[]) and issue_key is null and artifact_id is null
		order by id for no key update
	`, ids); err != nil {
		return fmt.Errorf("lock the rows of the comments of %d that no owner holds: %w", len(ids), err)
	}
	return nil
}

// RestateOwnerMoves restates, in tx, the node of each comment of ids that comment_owner_moves
// names and that names its node, between the parties of its conversation now (CommentScopeRow),
// and deletes each move it read. It answers how many nodes it restated. graphstore's node write
// moves a node's parties where they differ (Node.Restates keeps its state and its visibility), and
// states them as the move made them: at the time the move was recorded, signed by the node's own
// maker, at the sentinel, since the mirror's trigger that records a base write's move appends no
// event the comment names, and keeping the node's cause (Node.KeepsCause). A comment no pass has
// stated the node of yet is left to the census's comment pass, which states its node with the
// parties its owner gives it now, and so is one whose parties the store refuses
// (graphstore.PartiesValue), which the census names. Either way its move is deleted.
//
// It takes the lock every comment of ids stands under first (LockCommentOwners), as every writer
// of a comments row does: a post on no issue and no document, which is every post whose owner
// moves, stands under its own row. A move recorded again after the read, at a later time, is left
// for a later restatement: the delete names the time it read.
func RestateOwnerMoves(ctx context.Context, tx pgx.Tx, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if err := LockCommentOwners(ctx, tx, ids); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `
		select m.comment_id::text, m.moved_at, n.made_by, `+CommentScopeColumns+`
		from comment_owner_moves m
		join comments c on c.id = m.comment_id`+CommentStoreJoins+CommentScopeJoins+`
		left join graph_nodes n on n.kind = c.node_kind and n.id = c.node_address
		where m.comment_id = any($1::uuid[])
		order by m.comment_id
	`, ids)
	if err != nil {
		return 0, fmt.Errorf("read a batch of owner moves: %w", err)
	}
	var read []string
	var readAt []time.Time
	var nodes []graphstore.Node
	for rows.Next() {
		var id string
		var movedAt time.Time
		var madeBy []byte
		var scope CommentScopeRow
		if err := rows.Scan(append([]any{&id, &movedAt, &madeBy}, scope.Targets()...)...); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read an owner move: %w", err)
		}
		read, readAt = append(read, id), append(readAt, movedAt)
		project, parties, err := scope.Scope()
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the scope of comment %s: %w", id, err)
		}
		if _, refused := graphstore.PartiesValue(parties); madeBy == nil || refused != nil {
			continue
		}
		var maker model.Actor
		if err := json.Unmarshal(madeBy, &maker); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the maker of the node of comment %s: %w", id, err)
		}
		nodes = append(nodes, graphstore.Node{
			Kind: graphstore.KindComment, ID: id, Supertag: graphstore.KindComment,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: project, Parties: parties,
			MadeAt: movedAt, MadeBy: maker, SourceEvent: graphstore.NoEvent, Restates: true, KeepsCause: true,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read a batch of owner moves: %w", err)
	}
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		return 0, fmt.Errorf("restate the parties of the comments whose owner moved: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		delete from comment_owner_moves m
		using unnest($1::uuid[], $2::timestamptz[]) as read (comment_id, moved_at)
		where m.comment_id = read.comment_id and m.moved_at = read.moved_at
	`, read, readAt); err != nil {
		return 0, fmt.Errorf("delete the owner moves read: %w", err)
	}
	return int64(len(nodes)), nil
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
				if _, made := written[[2]string{author.Kind, author.ID}]; !made {
					written[[2]string{author.Kind, author.ID}] = struct{}{}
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
