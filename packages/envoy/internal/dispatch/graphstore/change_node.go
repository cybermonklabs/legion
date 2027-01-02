package graphstore

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	// ErrNodeExists refuses a change that makes a new node where the store holds one.
	ErrNodeExists = errors.New("the store holds that node already")
	// ErrNoNode refuses a change of a node that the store does not hold.
	ErrNoNode = errors.New("the store holds no such node")
)

// NodeTarget is the node that ChangeNode changes, one of a work record (workRecordTypes). Make is what
// a node that the store does not hold is made with. Without it, such a node is refused (ErrNoNode). New
// needs Make, and refuses a node that the store holds (ErrNodeExists).
type NodeTarget struct {
	Type NodeType
	ID   string
	Make *NewNode
	New  bool
}

// NewNode is who makes a node, when, and the project whose people may read it, empty for a node of
// the deployment.
type NewNode struct {
	Project string
	At      time.Time
	By      model.Actor
}

// HeldNode is what the store holds of a node, as ChangeNode's judge reads it under the lock and as
// ChangeNode answers it. Attributes is JSON, since the writer of an older or newer build can hold
// fields that this build does not know. Made says that this change made the node, which then holds no
// attribute yet.
type HeldNode struct {
	Attributes []byte
	State      string
	MadeBy     model.Actor
	MadeAt     time.Time
	Made       bool
}

// NodeChange is what a judge changes of a node. Attributes is a JSON object of the fields to set, and
// each other field stays. An empty State leaves the state. Tuples are the facts of the change and the
// links that go with it, all from the node, in the order in which the store numbers them.
type NodeChange struct {
	Attributes []byte
	State      string
	Tuples     []Tuple
}

// ChangeNode locks a node, lets judge decide from what the node holds, and makes the change that judge
// answers. It answers the node as the store then holds it, and the number of its newest fact. Two
// changes of one node run one after the other, so judge reads everything that the first one wrote.
//
// It states no fact of its own. The writers of work records decide which facts a record has, and
// readers count them, so one fact more would change an answer. It refuses a field or a state that
// Tuples does not state too, since the row shows what the facts say. An error of judge ends the change
// and comes back as it is; the caller then rolls tx back, as it does for any other error.
func ChangeNode(ctx context.Context, tx pgx.Tx, target NodeTarget, judge func(HeldNode) (NodeChange, error)) (HeldNode, int64, error) {
	named := target.Type.Kind() + " " + target.ID
	if !slices.Contains(workRecordTypes[:], target.Type) {
		return HeldNode{}, 0, fmt.Errorf("change %s: only the nodes of a work record are changed this way, and Write writes every other", named)
	}
	held, err := lockNode(ctx, tx, target)
	if err != nil {
		return HeldNode{}, 0, fmt.Errorf("change %s: %w", named, err)
	}
	change, err := judge(held)
	if err != nil {
		return HeldNode{}, 0, err
	}
	if err := checkNodeChange(target, change); err != nil {
		return HeldNode{}, 0, fmt.Errorf("change %s: %w", named, err)
	}
	newest, err := writeNodeChange(ctx, tx, target, change, &held)
	if err != nil {
		return HeldNode{}, 0, fmt.Errorf("change %s: %w", named, err)
	}
	return held, newest, nil
}

func lockNode(ctx context.Context, tx pgx.Tx, target NodeTarget) (HeldNode, error) {
	var held HeldNode
	stands := true
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if target.Make != nil {
			node := Node{
				Type: target.Type, ID: target.ID, Visibility: VisibilityProject, State: StateLive,
				Project: target.Make.Project, MadeAt: target.Make.At, MadeBy: target.Make.By, SourceEvent: NoEvent,
			}
			queueSupertagCheck(b, []Node{node})
			if !queueSourceLocks(b, []Node{node}, 0, nil, nil) {
				return nil
			}
			b.QueueBuilt("make the node", `
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key
				from unnest(`+nodeArrays(1)+`) as node(`+nodeColumns+`)
				on conflict (kind, id) do nothing
				returning true`, func() ([]any, error) { return nodeParams([]Node{node}) }).QueryRow(func(row pgx.Row) error {
				if err := row.Scan(&held.Made); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if target.New && !held.Made {
					return ErrNodeExists
				}
				return nil
			})
		}
		b.QueueLockRows("lock the node", `
			select attributes, state, made_by, made_at from graph_nodes where kind = $1 and id = $2 for no key update`,
			target.Type.Kind(), target.ID).QueryRow(func(row pgx.Row) error {
			err := row.Scan(&held.Attributes, &held.State, &held.MadeBy, &held.MadeAt)
			if errors.Is(err, pgx.ErrNoRows) {
				stands = false
				return nil
			}
			return err
		})
		return nil
	})
	if err == nil && !stands {
		err = ErrNoNode
	}
	return held, err
}

func checkNodeChange(target NodeTarget, change NodeChange) error {
	stated := map[string]bool{}
	for index := range change.Tuples {
		tuple := &change.Tuples[index]
		if tuple.FromKind != target.Type.Kind() || tuple.FromID != target.ID {
			return fmt.Errorf("the fact %s is from %s %s, and a change holds facts of its own node alone", tuple.Name(), tuple.FromKind, tuple.FromID)
		}
		if err := tuple.checkName(); err != nil {
			return err
		}
		if tuple.ToKind == KindValue {
			stated[tuple.Attribute] = true
		}
	}
	var names []string
	if len(change.Attributes) > 0 {
		shape, err := pickStoreShape(target.Type.Supertag())
		if err != nil {
			return err
		}
		if _, err := shape.decode(change.Attributes, false); err != nil {
			return fmt.Errorf("the fields to set: %w", err)
		}
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(change.Attributes, &fields); err != nil {
			return fmt.Errorf("the fields to set: %w", err)
		}
		names = slices.Sorted(maps.Keys(fields))
	}
	if change.State != "" {
		if !slices.Contains(nodeStates[:], change.State) {
			return fmt.Errorf("the state %q: %w", change.State, ErrInvalidAttributeValue)
		}
		names = append(names, "state")
	}
	for _, name := range names {
		if !stated[name] {
			return fmt.Errorf("the change sets %s and states no fact of it", name)
		}
	}
	return nil
}

func writeNodeChange(ctx context.Context, tx pgx.Tx, target NodeTarget, change NodeChange, held *HeldNode) (int64, error) {
	var newest int64
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if !queueSourceLocks(b, nil, len(change.Tuples), func(index int) Tuple { return change.Tuples[index] }, nil) {
			return nil
		}
		if len(change.Attributes) > 0 || change.State != "" {
			attributes := change.Attributes
			if len(attributes) == 0 {
				attributes = []byte("{}")
			}
			b.Queue("write the node", `
				update graph_nodes set attributes = attributes || $3::jsonb, state = coalesce(nullif($4, ''), state)
				where kind = $1 and id = $2
				returning attributes, state`, target.Type.Kind(), target.ID, attributes, change.State).QueryRow(func(row pgx.Row) error {
				return row.Scan(&held.Attributes, &held.State)
			})
		}
		number := func(row pgx.Row) error { return row.Scan(&newest) }
		if len(change.Tuples) == 0 {
			b.Queue("read the node's newest fact", `
				select coalesce(max(seq), 0) from graph_tuples where from_kind = $1 and from_id = $2`,
				target.Type.Kind(), target.ID).QueryRow(number)
			return nil
		}
		b.QueueBuilt("state the node's facts", `
			with stated as (
				`+tupleInsert(1, "")+`
				returning seq
			)
			select max(seq) from stated`, func() ([]any, error) { return tupleParams(change.Tuples) }).QueryRow(number)
		return nil
	})
	return newest, err
}
