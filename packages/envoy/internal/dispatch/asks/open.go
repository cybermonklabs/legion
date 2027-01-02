package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// New is what the writer of a new ask decides.
type New struct {
	// ID and At are what the ask is written with. Without them, the database gives the id and the
	// transaction the time.
	ID string
	At time.Time

	// The ask belongs to the issue, or else to the document.
	IssueKey, ArtifactID *string
	// Spec is the issue's spec, or "".
	Spec string

	Author         model.Actor
	Kind, Question string
	Attachments    *model.AskAttachments
	Options        []model.AskOption
	Multiple       bool
	Urgency        string
	AskedOf        *string

	// Anchor is the text that the ask quotes, as its document holds it now. AnchorBefore is that
	// anchor before the caller wrote the version that the ask names, and may be nil.
	Anchor, AnchorBefore *model.Anchor

	Approval *model.AskApproval
	Block    *Block
	Under    *Under

	// Project is whose people may see the ask in the graph. Without one, the ask's owner says who.
	Project       string
	everyoneReads bool
	// Beside, where set, queues the caller's own rows about the new ask, between the ask's row
	// and its follower and links.
	Beside func(Ask) error
}

// Block is the block of a document that a settlement opens an ask for.
type Block struct {
	ID       string
	Document model.AskBlockArtifact
}

// Under is a node of an issue's conversation tree that a new ask stands under, by one part_of:
// its kind, its id and its canonical dispatch:// address, which the ask.opened event names. Rank
// is the ask's place key among the nodes right under it where the writer named the node right
// above the ask or a row it responds to, or "" where the ask stands at the time it was made.
// RespondsKind and RespondsID are the ask or comment right under the same node that the ask
// responds to (graphstore.TupleRespondsTo), "" for none.
type Under struct {
	Kind, ID, Address        string
	Rank                     string
	RespondsKind, RespondsID string
}

// NewFor starts a new ask of the issue, or else of the document, with an id, the transaction's
// time and the issue's spec.
func NewFor(ctx context.Context, u *Unsent, issueKey, artifactID *string) (New, error) {
	if err := u.refusal(); err != nil {
		return New{}, err
	}
	var spec *string
	new := New{IssueKey: issueKey, ArtifactID: artifactID}
	if err := u.writes.Tx().QueryRow(ctx, `select gen_random_uuid()::text, now(), `+EveryoneReadsSQL+`, `+refs.IssueSpec(`$1::text`), issueKey).
		Scan(&new.ID, &new.At, &new.everyoneReads, &spec); err != nil {
		return New{}, fmt.Errorf("start a new ask: %w", err)
	}
	if spec != nil {
		new.Spec = *spec
	}
	u.writes.SeedNow(new.At)
	return new, nil
}

// Open writes a new open ask, its node, its first follower and its links. Where AnchorBefore differs
// from Anchor, the event of that refresh is the Next of the event that opens the ask.
func Open(ctx context.Context, u *Unsent, lock store.OwnerLock, new New) (Ask, *Event, error) {
	if err := u.refusal(); err != nil {
		return Ask{}, nil, err
	}
	tx := u.writes.Tx()
	ask := Ask{
		ID: new.ID, IssueKey: new.IssueKey, ArtifactID: new.ArtifactID, Author: new.Author, Kind: new.Kind,
		Question: new.Question, Options: new.Options, Multiple: new.Multiple, Urgency: new.Urgency,
		Attachments: new.Attachments,
		Anchor:      new.Anchor, Approval: new.Approval, AskedOf: new.AskedOf, State: StateOpen, CreatedAt: new.At,
	}
	if ask.Options == nil {
		ask.Options = []model.AskOption{}
	}
	if err := lock.Covers(tx, ownerOf(ask)); err != nil {
		return Ask{}, nil, fmt.Errorf("open an ask: %w", err)
	}
	if ask.ID == "" {
		if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&ask.ID); err != nil {
			return Ask{}, nil, fmt.Errorf("mint an ask's id: %w", err)
		}
	}
	if ask.CreatedAt.IsZero() {
		var err error
		if ask.CreatedAt, err = u.writes.Now(ctx); err != nil {
			return Ask{}, nil, err
		}
	}
	document, quoted := ask.ArtifactID, (*string)(nil)
	if new.Block != nil {
		ask.BlockID, ask.BlockArtifactID, ask.BlockArtifact = &new.Block.ID, &new.Block.Document.ID, &new.Block.Document
		document, quoted = ask.BlockArtifactID, ask.BlockArtifactID
	}
	if ask.Anchor != nil {
		quoted = &ask.Anchor.ArtifactID
		var artifact model.AskAnchorArtifact
		if err := tx.QueryRow(ctx, `
			select coalesce(project_key, ''), slug, name, is_primary from artifacts where id = $1
		`, ask.Anchor.ArtifactID).Scan(&artifact.Project, &artifact.Slug, &artifact.Name, &artifact.Primary); err != nil {
			return Ask{}, nil, fmt.Errorf("read the document that ask %s quotes: %w", ask.ID, err)
		}
		ask.AnchorArtifact = &artifact
	}
	project, parties := new.Project, []string(nil)
	if project == "" {
		var err error
		if project, parties, err = graphstore.ScopeOf(ctx, tx, ask.IssueKey, document); err != nil {
			return Ask{}, nil, err
		}
	}
	places, err := graphstore.ReadAskPlaces(ctx, tx, quoted, ask.ArtifactID, ask.BlockArtifactID)
	if err != nil {
		return Ask{}, nil, err
	}
	nodes, facts, marked := graphstore.AskFacts(ask.ID, project, parties, ask.Author, ask.CreatedAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	if new.Under != nil {
		facts = append(facts, graphstore.PlacedUnder(graphstore.KindAsk, ask.ID, new.Under.Kind, new.Under.ID, ask.Author, ask.CreatedAt, graphstore.NoEvent))
		if new.Under.Rank != "" {
			facts = append(facts, graphstore.RankTuple(graphstore.KindAsk, ask.ID, new.Under.Rank, ask.Author, ask.CreatedAt, graphstore.NoEvent))
		}
		if new.Under.RespondsID != "" {
			facts = append(facts, graphstore.RespondedTo(graphstore.KindAsk, ask.ID, new.Under.RespondsKind, new.Under.RespondsID,
				ask.Author, ask.CreatedAt, graphstore.NoEvent))
		}
	}
	node := graphstore.PlanUncaused(nodes, facts)
	nodeKind, nodeAddress := graphstore.AskRowNode(ask.ID, marked)
	var refresh model.AnchorRefresh
	var moved bool
	if ask.Anchor != nil && new.AnchorBefore != nil {
		refresh, moved = model.AnchorRefreshOf(*new.AnchorBefore, *ask.Anchor)
	}
	row, err := newAskRow(ask, refresh.ClearedBlockID)
	if err != nil {
		return Ask{}, nil, err
	}
	if err := u.queue(ctx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("open ask "+ask.ID, `
			insert into asks (id, issue_key, artifact_id, block_id, block_artifact_id, author, question, options, multiple, urgency,
				anchor, kind, approval, created_at, asked_of, node_kind, node_address, turn,
				attached_ref, attached_ref_at, attached_pictures, attached_pictures_at, attached_question_sha256)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		`, slices.Concat(row, []any{nodeKind, nodeAddress, openingTurn(new)}, attachedColumns(ask.Question, ask.Attachments))...)
		return nil
	}); err != nil {
		return Ask{}, nil, err
	}
	if new.Beside != nil {
		if err := new.Beside(ask); err != nil {
			return Ask{}, nil, err
		}
	}
	followed := planFollowNewAsk(ask.ID, ask.Author, ask.CreatedAt)
	var following graphstore.Uncaused
	if err := u.queue(ctx, func(b *store.WriteBatch) error {
		var err error
		following, err = followed.queue(ctx, b)
		return err
	}); err != nil {
		return Ask{}, nil, err
	}
	changes, err := u.queueText(ctx, ask, nil, ask.BlockID != nil, ask.CreatedAt)
	if err != nil {
		return Ask{}, nil, fmt.Errorf("index the new ask %s: %w", ask.ID, err)
	}
	scope := refs.AskScopeOf(ask.Wire(), new.Spec)
	u.open(ask, scope, project, marked)
	payload := model.NewAskEventPayload(ask.Wire(), changes, scope)
	if new.Under != nil {
		payload.Under = new.Under.Address
	}
	opened := handOut(u, ask, model.AskOpened, ask.Author, payload, Event{
		logins: events.ThreadLoginsOf(ask.ID), stamps: true, facts: []*graphstore.Uncaused{&node, &following},
	})
	if moved {
		opened.Next = u.handRefresh(ask, scope, refresh, ask.Author)
	}
	return ask, opened, nil
}

func openingTurn(opening New) *string {
	if opening.Under == nil || opening.AskedOf != nil || opening.Author.Kind != "user" {
		return nil
	}
	return new("agent")
}

func newAskRow(ask Ask, clearedBlockID string) ([]any, error) {
	author, err := json.Marshal(ask.Author)
	if err != nil {
		return nil, fmt.Errorf("encode an ask's author: %w", err)
	}
	options, err := json.Marshal(ask.Options)
	if err != nil {
		return nil, fmt.Errorf("encode an ask's options: %w", err)
	}
	var anchor, approval any
	if ask.Anchor != nil {
		if anchor, err = json.Marshal(storedAnchor{Anchor: *ask.Anchor, ClearedBlockID: clearedBlockID, TornParts: json.RawMessage(ask.Anchor.TornParts)}); err != nil {
			return nil, fmt.Errorf("encode an ask's anchor: %w", err)
		}
	}
	if ask.Approval != nil {
		if approval, err = json.Marshal(ask.Approval); err != nil {
			return nil, fmt.Errorf("encode an approval request: %w", err)
		}
	}
	return []any{
		ask.ID, ask.IssueKey, ask.ArtifactID, ask.BlockID, ask.BlockArtifactID, author, ask.Question, options, ask.Multiple, ask.Urgency,
		anchor, ask.Kind, approval, ask.CreatedAt, ask.AskedOf,
	}, nil
}
