// Package conversationnodes writes the requirement and check nodes of an issue's conversation
// tree, and moves its asks and root comments in it: the ops of POST
// /api/v2/issues/{key}/node-operations, applied in one transaction under the issue's owner lock.
// The store's writer holds each write to the rules of the requirement and check kinds
// (graphstore.ConversationStateRefusal and the source check) and judges the end of the whole batch
// once (graphstore.WriteEach); this package turns ops into writes and answers each refusal with its
// code (StoreRefusal).
package conversationnodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// MaxOperations is the most ops one write takes.
const MaxOperations = 100

// The ops a write takes.
const (
	OpCreate   = "create"
	OpText     = "text"
	OpSet      = "set"
	OpMove     = "move"
	OpSettle   = "settle"
	OpUnsettle = "unsettle"
	OpDelete   = "delete"
	OpRestore  = "restore"
)

// NodeOperation is one op of a write. create takes kind, text, under (a check may leave it out and
// stand under the first requirement it serves), after, serves, informed_by and fields; text takes
// node and text; set takes node and any of fields, serves and informed_by, serves and informed_by
// each replacing the whole list and an empty field value clearing the field; move takes node, under
// and after; settle, unsettle, delete and restore take node. Only a check takes serves, and only a
// requirement takes informed_by: the asks, comments, messages and constraints of its issue that
// informed it beside its source, each one the writer reads. On an issue with a parent issue under of
// a requirement is a requirement of the parent issue or a plan_task block of one of its documents,
// and each requirement under or serves names is of an issue the writer reads, else refused as an
// address nothing has; a set of serves keeps each one the check serves that the writer may not read.
// after is the address of the node that stands right above the node's place under its parent, or the
// parent's own address for the first place, a rejected or withdrawn node included, since it stays on
// the page; a create without it stands after every node under the parent made before it, and after
// each node an earlier op of the same write placed under that parent, and a move without it after
// every node under the parent, but a move to the parent the node already has, without it, changes
// nothing.
// Every op but create may take the node's revision, and a revision that is not the node's current
// one refuses the write. A text or set by a writer without approve that names none, where no
// earlier op of the write named the node's revision, is refused the same way when it would replace
// a value whose newest tuple a person's act that held approve wrote: an agent never replaces a
// person's words unseen. In serves and under of a create, op:N names the node that op N of the same
// write created, N counting from 1, so one write proposes a requirement and the check that serves it.
// A move also takes, as its node, an ask or a root comment of the issue that every reader of the
// issue sees (dispatch://ISSUE/ask/<uuid>, dispatch://ISSUE/comment/<uuid>), and gives it a new
// place in the tree (movePost): no other op takes one.
// A create of a supersession (graphstore.KindSupersession) takes kind, under and of alone. under is the
// head of the branch it supersedes, an ask, a comment or a message of the issue that every reader sees,
// and of, answer, makes the head the current answer of the ask under names. It is written proposed for
// every writer: settle is the agreement of a person, and there node may be op:N, the supersession that
// op N of the same write created. A supersession takes no text, set or move.
type NodeOperation struct {
	Op         string            `json:"op" required:"true" enum:"create,text,set,move,settle,unsettle,delete,restore"`
	Kind       string            `json:"kind,omitempty" enum:"requirement,check,supersession"`
	Of         string            `json:"of,omitempty" enum:"answer" description:"In a create of a supersession, answer supersedes the current answer of the ask under names, and not the ask."`
	Node       string            `json:"node,omitempty" description:"In a settle, op:N names the supersession that op N of the same write made, N counting from 1."`
	Text       string            `json:"text,omitempty"`
	Under      string            `json:"under,omitempty" description:"In a create, op:N names the node that op N of the same write made, N counting from 1."`
	After      string            `json:"after,omitempty"`
	Serves     []string          `json:"serves,omitempty" description:"In a create, op:N names the requirement that op N of the same write made, N counting from 1."`
	InformedBy []string          `json:"informed_by,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
	Revision   string            `json:"revision,omitempty"`
}

// Written is one node a write leaves, as the store holds it once the whole write is applied: a
// requirement, a check or a supersession of the issue Issue, or an ask or a comment a move placed,
// whose State is its graph node's, live.
type Written struct {
	Kind, ID, Issue, State, Revision string
}

// Address is the written node's address.
func (w Written) Address() string {
	if graphstore.IsConversationKind(w.Kind) {
		return Address(w.Kind, w.ID)
	}
	return PostAddress(w.Issue, w.Kind, w.ID)
}

// Address is the address of the requirement, check or supersession kind/id.
func Address(kind, id string) string { return "dispatch://" + kind + "/" + id }

// PostAddress is the address of the ask or comment kind/id of issue.
func PostAddress(issue, kind, id string) string { return "dispatch://" + issue + "/" + kind + "/" + id }

// Refusal is a write refused for a reason of its caller's: Code answers it, Detail says why. A
// NODE_CHANGED refusal names the node and its current revision, and a REQUIREMENT_HAS_CHECKS one the
// checks that would serve nothing.
type Refusal struct {
	Code            apicode.Code
	Detail          string
	Node            string
	CurrentRevision string
	Checks          []string
}

func (r *Refusal) Error() string { return r.Detail }

func refuse(code apicode.Code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

type nodeKey struct{ kind, id string }

type batch struct {
	tx      pgx.Tx
	write   graphstore.WriteFunc
	writer  model.Actor
	issue   string
	project string
	child   bool
	at      time.Time
	checked map[nodeKey]bool
	placed  map[nodeKey]bool
	before  map[nodeKey]string
	ops     []NodeOperation
	made    []nodeKey
	current int
}

// Apply applies ops for writer to the issue in tx, in order, and answers the node each op leaves,
// as the store holds it after the last op. writer carries its request's credential, whose approve
// scope makes a write a person's own. A refused op refuses the whole write: the caller rolls tx back.
func Apply(ctx context.Context, tx pgx.Tx, writer model.Actor, issue string, ops []NodeOperation) ([]Written, error) {
	if len(ops) == 0 || len(ops) > MaxOperations {
		return nil, refuse(apicode.NodeOperationInput, "a write takes 1 to %d ops, and this one holds %d", MaxOperations, len(ops))
	}
	b := &batch{
		tx: tx, writer: writer, issue: issue, checked: map[nodeKey]bool{}, placed: map[nodeKey]bool{},
		before: map[nodeKey]string{}, ops: ops, made: make([]nodeKey, len(ops)),
	}
	var open bool
	err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue),
		`select project_key, closed_at is null, parent_key is not null from issues where key = $1`, []any{issue}, &b.project, &open, &b.child)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, refuse(apicode.IssueNotFound, "no issue %s", issue)
	}
	if err != nil {
		return nil, fmt.Errorf("lock the issue %s: %w", issue, err)
	}
	if !open {
		return nil, refuse(apicode.IssueClosed, "issue %s is closed, and a closed issue takes no change to its requirements and checks", issue)
	}
	if err := tx.QueryRow(ctx, `select now()`).Scan(&b.at); err != nil {
		return nil, fmt.Errorf("read the time of the write: %w", err)
	}
	b.at = b.at.UTC()
	err = graphstore.WriteEach(ctx, tx, func(write graphstore.WriteFunc) error {
		b.write = write
		for index, op := range ops {
			b.current = index
			key, err := b.apply(ctx, op)
			if err != nil {
				return opRefusal(index, op, err)
			}
			b.made[index] = key
		}
		return nil
	})
	if err != nil {
		return nil, StoreRefusal(err)
	}
	written := make([]Written, len(b.made))
	for index, key := range b.made {
		state, err := writtenState(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		revision, err := graphstore.NodeRevision(ctx, tx, key.kind, key.id)
		if err != nil {
			return nil, err
		}
		written[index] = Written{Kind: key.kind, ID: key.id, Issue: issue, State: state, Revision: revision}
	}
	return written, nil
}

func writtenState(ctx context.Context, tx pgx.Tx, key nodeKey) (string, error) {
	if graphstore.IsConversationKind(key.kind) {
		held, _, err := graphstore.ReadConversationNode(ctx, tx, key.kind, key.id)
		return held.State, err
	}
	var state string
	if err := tx.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, key.kind, key.id).Scan(&state); err != nil {
		return "", fmt.Errorf("read the state of the %s %s: %w", key.kind, key.id, err)
	}
	return state, nil
}

func opRefusal(index int, op NodeOperation, err error) error {
	err = StoreRefusal(err)
	var refusal *Refusal
	if errors.As(err, &refusal) {
		named := *refusal
		named.Detail = fmt.Sprintf("op %d (%s): %s", index+1, op.Op, refusal.Detail)
		return &named
	}
	return fmt.Errorf("op %d (%s): %w", index+1, op.Op, err)
}

// StoreRefusal is err as a refusal of its caller's where the store's writer refused a write of a
// requirement or a check for a reason of the caller's: a state the credential may not give
// (SETTLE_NOT_PERMITTED, DELETE_NOT_PERMITTED), a move no write makes (NODE_NOT_PROPOSED,
// NODE_GONE), a part_of to no source or a check under a requirement it does not serve
// (NODE_NEEDS_SOURCE), a serves to no requirement (NODE_OPERATION_INPUT), and checks left serving
// no requirement that is not gone (409 REQUIREMENT_HAS_CHECKS, naming them). Any other error is
// err itself.
func StoreRefusal(err error) error {
	var permission *graphstore.ConversationPermissionError
	var move *graphstore.ConversationMoveError
	var link *graphstore.ConversationLinkError
	var unserved *graphstore.CheckUnservedError
	var stranded *graphstore.ChecksServingNothingError
	switch {
	case errors.As(err, &permission):
		code := apicode.SettleNotPermitted
		if permission.To == graphstore.StateGone || permission.From == graphstore.StateGone {
			code = apicode.DeleteNotPermitted
		}
		return &Refusal{Code: code, Detail: permission.Error()}
	case errors.As(err, &move):
		code := apicode.NodeNotProposed
		if move.From == graphstore.StateGone {
			code = apicode.NodeGone
		}
		return &Refusal{Code: code, Detail: move.Error()}
	case errors.As(err, &link) && link.Link == graphstore.TupleServes:
		return &Refusal{Code: apicode.NodeOperationInput, Detail: link.Error()}
	case errors.As(err, &link):
		return &Refusal{Code: apicode.NodeNeedsSource, Detail: link.Error()}
	case errors.As(err, &unserved):
		return refuse(apicode.NodeNeedsSource, "the check %s stands under the requirement %s, which it does not serve: "+
			"a check stands under a requirement only one it serves", Address(graphstore.KindCheck, unserved.ID),
			Address(graphstore.KindRequirement, unserved.Requirement))
	case errors.As(err, &stranded):
		checks := make([]string, len(stranded.Checks))
		for index, id := range stranded.Checks {
			checks[index] = Address(graphstore.KindCheck, id)
		}
		return &Refusal{
			Code: apicode.RequirementHasChecks, Checks: checks,
			Detail: fmt.Sprintf("this write leaves checks of %s that serve no requirement that is not gone: %s; "+
				"delete or move them in the same write, or keep a requirement they serve", stranded.Issue, strings.Join(checks, ", ")),
		}
	}
	return err
}

func (b *batch) apply(ctx context.Context, op NodeOperation) (nodeKey, error) {
	if op.Op == OpCreate {
		return b.create(ctx, op)
	}
	if op.Kind != "" || op.Of != "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput, "only create takes kind and of")
	}
	if op.Op == OpSettle {
		var err error
		if op.Node, err = b.madeAddress("node", op.Node, graphstore.KindSupersession); err != nil {
			return nodeKey{}, err
		}
	}
	key, ok := parseNodeAddress(op.Node)
	if !ok {
		if post, isPost := postNodeOf(b.issue, op.Node); isPost {
			return post, b.movePost(ctx, op, post)
		}
		return nodeKey{}, refuse(apicode.NodeOperationInput,
			"node %q is no address of a requirement or a check, dispatch://requirement/<uuid> or dispatch://check/<uuid>, "+
				"nor of a supersession, dispatch://supersession/<uuid>, "+
				"nor, for a move, of an ask or a comment of %[2]s, dispatch://%[2]s/ask/<uuid> or dispatch://%[2]s/comment/<uuid>",
			op.Node, b.issue)
	}
	switch op.Op {
	case OpSettle, OpUnsettle, OpDelete, OpRestore:
		if op.Text != "" || op.Under != "" || op.After != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil {
			return key, refuse(apicode.NodeOperationInput,
				"%s takes node and revision alone: it writes the state of the node, and reads no text, under, after, serves, informed_by or fields", op.Op)
		}
	case OpText, OpSet, OpMove:
		if key.kind == graphstore.KindSupersession {
			return key, refuse(apicode.NodeOperationInput,
				"a supersession has no text and no fields and keeps its head, so it takes no %s: delete it and create another", op.Op)
		}
	}

	held, err := b.lock(ctx, key)
	if err != nil {
		return key, err
	}
	if err := b.refuseOldRevision(ctx, op, key); err != nil {
		return key, err
	}
	if err := refuseHeldState(op, key, held); err != nil {
		return key, err
	}
	switch op.Op {
	case OpText, OpSet, OpMove:
		return key, b.change(ctx, op, key, held)
	case OpSettle:
		return key, b.writeState(ctx, key, held, graphstore.StateSettled)
	case OpUnsettle:
		return key, b.writeState(ctx, key, held, graphstore.StateProposed)
	case OpDelete:
		return key, b.writeState(ctx, key, held, graphstore.StateGone)
	case OpRestore:
		if err := b.writeState(ctx, key, held, held.RestoresTo()); err != nil || key.kind != graphstore.KindSupersession {
			return key, err
		}
		return key, b.refuseSecondSupersession(ctx, key)
	}
	return key, refuse(apicode.NodeOperationInput, "op %q is none of create, text, set, move, settle, unsettle, delete, restore", op.Op)
}

func refuseHeldState(op NodeOperation, key nodeKey, held graphstore.ConversationHeld) error {
	address := Address(key.kind, key.id)
	switch {
	case op.Op == OpRestore && held.State != graphstore.StateGone:
		return refuse(apicode.NodeNotGone, "the %s %s is %s, and only a gone node is restored", key.kind, address, held.State)
	case op.Op == OpRestore:
		return nil
	case held.State == graphstore.StateGone:
		return refuse(apicode.NodeGone, "the %s %s is gone: restore it first", key.kind, address)
	case op.Op == OpSettle && held.State != graphstore.StateProposed:
		return refuse(apicode.NodeNotProposed, "the %s %s is %s, and only a proposed node is settled", key.kind, address, held.State)
	case op.Op == OpUnsettle && held.State != graphstore.StateSettled:
		return refuse(apicode.NodeNotSettled, "the %s %s is %s, and only a settled node is unsettled", key.kind, address, held.State)
	}
	return nil
}

func (b *batch) refuseOldRevision(ctx context.Context, op NodeOperation, key nodeKey) error {
	current, err := b.revisionBeforeTheWrite(ctx, key)
	if err != nil || op.Revision == "" {
		return err
	}
	if current != op.Revision {
		return &Refusal{
			Code: apicode.NodeChanged, Node: op.Node, CurrentRevision: current,
			Detail: fmt.Sprintf("node %s changed: revision %s is not its current revision %s", op.Node, op.Revision, current),
		}
	}
	b.checked[key] = true
	return nil
}

func (b *batch) revisionBeforeTheWrite(ctx context.Context, key nodeKey) (string, error) {
	if revision, read := b.before[key]; read {
		return revision, nil
	}
	revision, err := graphstore.NodeRevision(ctx, b.tx, key.kind, key.id)
	if err != nil {
		return "", err
	}
	b.before[key] = revision
	return revision, nil
}

func (b *batch) lock(ctx context.Context, key nodeKey) (graphstore.ConversationHeld, error) {
	missing := refuse(apicode.NotFound, "no %s %s on issue %s", key.kind, Address(key.kind, key.id), b.issue)
	if held, found, err := graphstore.ReadConversationNode(ctx, b.tx, key.kind, key.id); err != nil {
		return graphstore.ConversationHeld{}, err
	} else if !found || held.Issue != b.issue {
		return graphstore.ConversationHeld{}, missing
	}
	if err := store.ExecLockWait(ctx, b.tx, graphstore.NodeRowLockSQL, key.kind, key.id); err != nil {
		return graphstore.ConversationHeld{}, fmt.Errorf("lock the %s %s: %w", key.kind, key.id, err)
	}
	held, found, err := graphstore.ReadConversationNode(ctx, b.tx, key.kind, key.id)
	if err != nil {
		return graphstore.ConversationHeld{}, err
	}
	if !found {
		return graphstore.ConversationHeld{}, missing
	}
	return held, nil
}

func (b *batch) tuple(key nodeKey, kind, toKind, toID string, asserted bool) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: key.kind, FromID: key.id, Kind: kind, ToKind: toKind, ToID: toID,
		At: b.at, Who: b.writer, SourceEvent: graphstore.NoEvent, Asserted: asserted,
	}
}

func (b *batch) create(ctx context.Context, op NodeOperation) (nodeKey, error) {
	switch op.Kind {
	case graphstore.KindSupersession:
		return b.supersede(ctx, op)
	case graphstore.KindRequirement, graphstore.KindCheck:
	default:
		return nodeKey{}, refuse(apicode.NodeOperationInput, "create takes kind requirement, check or supersession")
	}
	if op.Of != "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput, "only a supersession takes of")
	}
	if op.Node != "" || op.Revision != "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput, "create takes no node and no revision")
	}
	words, err := nodeText(op.Text)
	if err != nil {
		return nodeKey{}, err
	}
	key := nodeKey{kind: op.Kind, id: uuid.NewString()}
	served := slices.Clone(op.Serves)
	for index, address := range served {
		if served[index], err = b.madeAddress("serves", address, graphstore.KindRequirement); err != nil {
			return key, err
		}
	}
	serves, err := servedRequirements(op.Kind, served, true)
	if err != nil {
		return key, err
	}
	under, err := b.madeAddress("under", op.Under, "")
	if err != nil {
		return key, err
	}
	if under == "" && op.Kind == graphstore.KindCheck && len(served) > 0 {
		under = served[0]
	}
	parent, err := b.parseSource(key, under)
	if err != nil {
		return key, err
	}
	if err := b.refuseHidden(ctx, key, parent, serves); err != nil {
		return key, err
	}
	fields, err := checkFields(op.Kind, op.Fields, nil, true)
	if err != nil {
		return key, err
	}
	informed, err := b.informedBy(ctx, key, op.InformedBy)
	if err != nil {
		return key, err
	}
	state := graphstore.StateProposed
	if graphstore.MaySettleConversationNode(b.writer) {
		state = graphstore.StateSettled
	}
	tuples := []graphstore.Tuple{b.tuple(key, graphstore.AttributeText, graphstore.KindValue, words, true)}
	if op.After != "" || b.placed[parent] {
		position, err := b.place(ctx, key, parent, under, op.After)
		if err != nil {
			return key, err
		}
		tuples = append(tuples, b.tuple(key, graphstore.AttributePlace, graphstore.KindValue, position, true))
	}
	b.placed[parent] = true
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		tuples = append(tuples, b.tuple(key, name, graphstore.KindValue, fields[name], true))
	}
	for _, requirement := range serves {
		tuples = append(tuples, b.tuple(key, graphstore.TupleServes, graphstore.KindRequirement, requirement, true))
	}
	for _, source := range informed {
		tuples = append(tuples, b.tuple(key, graphstore.TupleInformedBy, source.kind, source.id, true))
	}
	return key, b.writeNew(key, parent, state, tuples)
}

func (b *batch) writeNew(key, parent nodeKey, state string, values []graphstore.Tuple) error {
	nodes, facts, named := graphstore.AuthorFacts(key.kind, key.id, b.writer, b.at, graphstore.NoEvent)
	for index := range nodes {
		nodes[index].Restates = true
	}
	nodes = append(nodes, graphstore.Node{
		Kind: key.kind, ID: key.id, Supertag: key.kind, Visibility: graphstore.VisibilityProject, State: state,
		Project: b.project, Attributes: graphstore.NoAttributes{}, MadeAt: b.at, MadeBy: b.writer,
		SourceEvent: graphstore.NoEvent, Changed: true,
	})
	tuples := append([]graphstore.Tuple{
		b.tuple(key, graphstore.TupleOfIssue, graphstore.KindIssue, b.issue, true),
		b.tuple(key, graphstore.TuplePartOf, parent.kind, parent.id, true),
	}, values...)
	if named {
		tuples = append(tuples, facts...)
	}
	return b.write(nodes, tuples)
}

func (b *batch) change(ctx context.Context, op NodeOperation, key nodeKey, held graphstore.ConversationHeld) error {
	values, err := currentValues(ctx, b.tx, key)
	if err != nil {
		return err
	}
	var changes, notes []graphstore.Tuple
	switch op.Op {
	case OpText:
		if op.Under != "" || op.After != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil {
			return refuse(apicode.NodeOperationInput, "text takes node, text and revision alone")
		}
		words, err := nodeText(op.Text)
		if err != nil {
			return err
		}
		if words != values[graphstore.AttributeText] {
			changes = append(changes, b.tuple(key, graphstore.AttributeText, graphstore.KindValue, words, true))
		}
	case OpSet:
		if op.Under != "" || op.After != "" || op.Text != "" || op.Serves == nil && op.InformedBy == nil && op.Fields == nil {
			return refuse(apicode.NodeOperationInput, "set takes node, any of fields, serves and informed_by, and revision alone")
		}
		fields, err := checkFields(key.kind, op.Fields, values, false)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			switch was, value := values[name], fields[name]; {
			case value == "" && was != "":
				changes = append(changes, b.tuple(key, name, graphstore.KindValue, was, false))
			case value != "" && value != was:
				changes = append(changes, b.tuple(key, name, graphstore.KindValue, value, true))
			}
		}
		if op.Serves != nil {
			served, err := b.servesChanges(ctx, key, op.Serves)
			if err != nil {
				return err
			}
			changes = append(changes, served...)
		}
		if op.InformedBy != nil {
			if notes, err = b.informedByChanges(ctx, key, op.InformedBy); err != nil {
				return err
			}
		}
	case OpMove:
		if op.Text != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil {
			return refuse(apicode.NodeOperationInput, "move takes node, under, after and revision alone")
		}
		parent, err := b.parseSource(key, op.Under)
		if err != nil {
			return err
		}
		if err := b.refuseHidden(ctx, key, parent, nil); err != nil {
			return err
		}
		beneath, err := graphstore.StandsUnder(ctx, b.tx, parent.kind, parent.id, key.kind, key.id)
		if err != nil {
			return err
		}
		if beneath {
			return refuse(apicode.NodeUnderItself,
				"%[1]s stands beneath the %[2]s dispatch://%[2]s/%[3]s, or is that %[2]s, and a node cannot stand under itself: name a source that is not beneath it",
				op.Under, key.kind, key.id)
		}
		placed, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TuplePartOf})
		if err != nil {
			return err
		}
		stays := false
		for _, was := range placed {
			if was.ToKind == parent.kind && was.ToID == parent.id {
				stays = true
				continue
			}
			changes = append(changes, b.tuple(key, graphstore.TuplePartOf, was.ToKind, was.ToID, false))
		}
		if stays {
			if there, err := b.standsThere(ctx, key, parent, op.Under, op.After); err != nil || there {
				return err
			}
		}
		position, err := b.place(ctx, key, parent, op.Under, op.After)
		if err != nil {
			return err
		}
		if !stays {
			changes = append(changes, b.tuple(key, graphstore.TuplePartOf, parent.kind, parent.id, true))
		}
		changes = append(changes, b.tuple(key, graphstore.AttributePlace, graphstore.KindValue, position, true))
		b.placed[parent] = true
	}
	if len(changes) == 0 && len(notes) == 0 {
		return nil
	}
	approve := graphstore.MaySettleConversationNode(b.writer)
	if !approve && !b.checked[key] && op.Op != OpMove {
		if err := b.refuseUnseen(ctx, key, slices.Concat(changes, notes)); err != nil {
			return err
		}
	}
	var nodes []graphstore.Node
	switch {
	case len(changes) > 0 && held.State == graphstore.StateSettled && !approve:
		node, err := b.stateNode(ctx, key, graphstore.StateProposed)
		if err != nil {
			return err
		}
		nodes = []graphstore.Node{node}
	case len(changes) > 0 && held.State == graphstore.StateSettled && op.Op != OpMove:
		node, err := b.stateNode(ctx, key, graphstore.StateSettled)
		if err != nil {
			return err
		}
		nodes = []graphstore.Node{node}
		changes = append(changes, b.tuple(key, graphstore.AttributeState, graphstore.KindValue, graphstore.StateSettled, true))
	}
	return b.write(nodes, append(changes, notes...))
}

func (b *batch) refuseUnseen(ctx context.Context, key nodeKey, changes []graphstore.Tuple) error {
	var kinds []string
	for _, change := range changes {
		if !slices.Contains(kinds, change.Kind) {
			kinds = append(kinds, change.Kind)
		}
	}
	rows, err := b.tx.Query(ctx, graphstore.NewestWritersSQL, key.kind, key.id, kinds)
	if err != nil {
		return fmt.Errorf("read who wrote the values of %s %s: %w", key.kind, key.id, err)
	}
	var kind, approved string
	var who []byte
	if _, err := pgx.ForEachRow(rows, []any{&kind, &who}, func() error {
		var writer model.Actor
		if err := json.Unmarshal(who, &writer); err != nil {
			return fmt.Errorf("decode the writer of the %s of %s %s: %w", kind, key.kind, key.id, err)
		}
		if approved == "" && graphstore.ActedWithApprove(writer) {
			approved = kind
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read who wrote the values of %s %s: %w", key.kind, key.id, err)
	}
	if approved == "" {
		return nil
	}
	current, err := b.revisionBeforeTheWrite(ctx, key)
	if err != nil {
		return err
	}
	address := Address(key.kind, key.id)
	return &Refusal{
		Code: apicode.NodeChanged, Node: address, CurrentRevision: current,
		Detail: fmt.Sprintf("a person who holds approve wrote the %s of node %s, and this op names no revision: read the node, "+
			"then send the op again with its revision, now %s", approved, address, current),
	}
}

func (b *batch) stateNode(ctx context.Context, key nodeKey, state string) (graphstore.Node, error) {
	node, found, err := graphstore.ReadAnyNode(ctx, b.tx, key.kind, key.id)
	if err != nil {
		return graphstore.Node{}, err
	}
	if !found {
		return graphstore.Node{}, refuse(apicode.NotFound, "no %s %s", key.kind, Address(key.kind, key.id))
	}
	node.State, node.Restates, node.KeepsCause, node.Changed = state, false, true, true
	node.MadeBy, node.MadeAt, node.SourceEvent = b.writer, b.at, graphstore.NoEvent
	return node, nil
}

func (b *batch) writeState(ctx context.Context, key nodeKey, held graphstore.ConversationHeld, state string) error {
	if err := graphstore.ConversationStateRefusal(key.kind, key.id, &held, state, b.writer, false); err != nil {
		return err
	}
	node, err := b.stateNode(ctx, key, state)
	if err != nil {
		return err
	}
	return b.write([]graphstore.Node{node}, nil)
}

func nodeText(words string) (string, error) {
	words = lineending.ToLF(words)
	if strings.TrimSpace(words) == "" {
		return "", refuse(apicode.NodeOperationInput, "a requirement or a check needs text that is not blank")
	}
	return words, nil
}

func parseNodeAddress(address string) (nodeKey, bool) {
	rest, ok := strings.CutPrefix(address, "dispatch://")
	if !ok {
		return nodeKey{}, false
	}
	kind, id, ok := strings.Cut(rest, "/")
	if !ok || !graphstore.IsConversationKind(kind) || uuid.Validate(id) != nil || strings.ToLower(id) != id {
		return nodeKey{}, false
	}
	return nodeKey{kind: kind, id: id}, true
}

const madeByOp = "op:"

func (b *batch) madeAddress(field, address, kind string) (string, error) {
	number, ok := strings.CutPrefix(address, madeByOp)
	if !ok {
		return address, nil
	}
	n, err := strconv.Atoi(number)
	switch {
	case err != nil || n < 1 || strconv.Itoa(n) != number:
		return "", refuse(apicode.NodeOperationInput,
			"%s names %q: op:N names a node an earlier create of this write made, N its number counting from 1", field, address)
	case n > b.current:
		return "", refuse(apicode.NodeOperationInput,
			"%s names %q, which is this op or a later one: op:N names only a node an earlier create of this write made", field, address)
	case b.ops[n-1].Op != OpCreate:
		return "", refuse(apicode.NodeOperationInput, "%s names %q, but op %d is a %s and makes no node", field, address, n, b.ops[n-1].Op)
	}
	made := b.made[n-1]
	if kind != "" && made.kind != kind {
		return "", refuse(apicode.NodeOperationInput, "%s names %q, the %s op %d made, and takes only a %s", field, address, made.kind, n, kind)
	}
	return Address(made.kind, made.id), nil
}

func (b *batch) parseSource(key nodeKey, address string) (nodeKey, error) {
	if address == "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput, "the %s needs under, the address of its source", key.kind)
	}
	if node, ok := b.treeNode(address); ok && uuid.Validate(node.id) == nil {
		return node, nil
	}
	if block, ok := blockOf(address); ok {
		return block, nil
	}
	return nodeKey{}, b.needsSource(key, address)
}

func (b *batch) needsSource(key nodeKey, address string) error {
	return b.linkRefusal(key, graphstore.TuplePartOf, nodeKey{kind: "address", id: address})
}

func (b *batch) linkRefusal(key nodeKey, link string, to nodeKey) error {
	return &graphstore.ConversationLinkError{Kind: key.kind, ID: key.id, Link: link, ToKind: to.kind, ToID: to.id, Child: b.child}
}

// blockOf is the node of the document block address names. dispatch://KEY/plan names the plan of KEY
// as its page does.
func blockOf(address string) (nodeKey, bool) {
	if issue, block, ok := strings.Cut(address, "/plan#b-"); ok && strings.Count(issue, "/") == 2 {
		address = issue + "/artifact/plan-md#b-" + block
	}
	ref, ok := text.ParseRef(address, text.Origins{})
	if !ok || ref.Kind != refs.BlockNodeKind || ref.Item != "" || ref.Session != "" || ref.Pin != 0 {
		return nodeKey{}, false
	}
	return nodeKey{kind: ref.Kind, id: text.TargetID(ref)}, true
}

var namedIssuesSQL = `
	select named.kind, named.id, coalesce(case named.kind
		when '` + graphstore.KindRequirement + `' then (
			select o.to_id from graph_tuples o
			where o.from_kind = named.kind and o.from_id = named.id and o.kind = '` + graphstore.TupleOfIssue + `'
			  and o.to_kind = '` + graphstore.KindIssue + `' and o.asserted
			order by o.seq desc limit 1)
		when '` + refs.BlockNodeKind + `' then (
			select a.issue_key from document_blocks d join artifacts a on a.id = d.artifact_id where d.node_id = named.id limit 1)
		else $3 end, '')
	from unnest($1::text[], $2::text[]) as named(kind, id)`

// hidden is which of named are requirements and blocks of another issue that this writer may not read,
// or that no issue holds. A write to an issue with no parent issue names nothing of another issue, so
// there it asks nothing.
func (b *batch) hidden(ctx context.Context, named []nodeKey) (map[nodeKey]bool, error) {
	if !b.child {
		return nil, nil
	}
	kinds, ids := make([]string, len(named)), make([]string, len(named))
	for index, node := range named {
		kinds[index], ids[index] = node.kind, node.id
	}
	rows, err := b.tx.Query(ctx, namedIssuesSQL, kinds, ids, b.issue)
	if err != nil {
		return nil, fmt.Errorf("read the issues of the nodes a write names: %w", err)
	}
	elsewhere := map[nodeKey]string{}
	var node nodeKey
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&node.kind, &node.id, &issue}, func() error {
		if issue != b.issue {
			elsewhere[node] = issue
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues of the nodes a write names: %w", err)
	}
	readable, err := refs.ReadableIssues(ctx, b.tx, b.writer, slices.Collect(maps.Values(elsewhere)))
	if err != nil {
		return nil, err
	}
	hidden := map[nodeKey]bool{}
	for node, issue := range elsewhere {
		hidden[node] = !slices.Contains(readable, issue)
	}
	return hidden, nil
}

// refuseHidden refuses a node that is to stand under parent and serve serves where the writer may not
// read the issue of one of them, in the words for an address nothing has.
func (b *batch) refuseHidden(ctx context.Context, key, parent nodeKey, serves []string) error {
	hidden, err := b.hidden(ctx, append(requirementKeys(serves), parent))
	if err != nil {
		return err
	}
	if hidden[parent] {
		return b.linkRefusal(key, graphstore.TuplePartOf, parent)
	}
	for _, served := range requirementKeys(serves) {
		if hidden[served] {
			return b.linkRefusal(key, graphstore.TupleServes, served)
		}
	}
	return nil
}

func requirementKeys(ids []string) []nodeKey {
	keys := make([]nodeKey, len(ids))
	for index, id := range ids {
		keys[index] = nodeKey{kind: graphstore.KindRequirement, id: id}
	}
	return keys
}

func (b *batch) treeNode(address string) (nodeKey, bool) {
	return treeNodeOf(b.issue, address)
}

func treeNodeOf(issue, address string) (nodeKey, bool) {
	if node, ok := parseNodeAddress(address); ok {
		return node, node.kind != graphstore.KindSupersession
	}
	ref, ok := text.ParseRef(address, text.Origins{})
	if !ok || ref.Block != "" || ref.Document != "" {
		return nodeKey{}, false
	}
	switch ref.Kind {
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		if ref.IssueKey != issue {
			return nodeKey{}, false
		}
	case graphstore.KindConstraint:
	default:
		return nodeKey{}, false
	}
	return nodeKey{kind: ref.Kind, id: ref.ID}, true
}

// AfterNode is the node a write's after names in issue's conversation tree, other than the
// parent the write names: a constraint, or a requirement, a check, an ask, a comment or a message
// of issue, deleted or not, that every reader of the issue sees (its graph row is of the project's
// visibility, with no parties). ok is false for any other address. Whether the node stands right
// under the parent is graphstore.PlaceRank's to answer.
func AfterNode(ctx context.Context, q store.Queryer, issue, after string) (kind, id string, ok bool, err error) {
	named, ok := treeNodeOf(issue, after)
	if !ok {
		return "", "", false, nil
	}
	if graphstore.IsConversationKind(named.kind) {
		ok, err = treeParentShown(ctx, q, issue, named)
	} else {
		ok, err = seenByEveryReader(ctx, q, named)
	}
	if err != nil || !ok {
		return "", "", false, err
	}
	return named.kind, named.id, true, nil
}

func seenByEveryReader(ctx context.Context, q store.Queryer, node nodeKey) (bool, error) {
	var shown bool
	if err := q.QueryRow(ctx, `
		select exists (select from graph_nodes n
			where n.kind = $1 and n.id = $2 and n.visibility = $3 and coalesce(cardinality(n.parties), 0) = 0)
	`, node.kind, node.id, graphstore.VisibilityProject).Scan(&shown); err != nil {
		return false, fmt.Errorf("read who sees the %s %s: %w", node.kind, node.id, err)
	}
	return shown, nil
}

func servedRequirements(kind string, addresses []string, create bool) ([]string, error) {
	if kind != graphstore.KindCheck {
		if len(addresses) > 0 {
			return nil, refuse(apicode.NodeOperationInput, "only a check serves requirements")
		}
		return nil, nil
	}
	if len(addresses) == 0 && (create || addresses != nil) {
		return nil, refuse(apicode.NodeOperationInput, "a check serves at least one requirement")
	}
	var ids []string
	for _, address := range addresses {
		requirement, ok := parseNodeAddress(address)
		if !ok || requirement.kind != graphstore.KindRequirement {
			return nil, refuse(apicode.NodeOperationInput, "serves names %q, which is no requirement's address", address)
		}
		if !slices.Contains(ids, requirement.id) {
			ids = append(ids, requirement.id)
		}
	}
	return ids, nil
}

func (b *batch) servesChanges(ctx context.Context, key nodeKey, addresses []string) ([]graphstore.Tuple, error) {
	wanted, err := servedRequirements(key.kind, addresses, false)
	if err != nil {
		return nil, err
	}
	served, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TupleServes})
	if err != nil {
		return nil, err
	}
	names := requirementKeys(wanted)
	for _, was := range served {
		names = append(names, nodeKey{kind: was.ToKind, id: was.ToID})
	}
	hidden, err := b.hidden(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, requirement := range requirementKeys(wanted) {
		if hidden[requirement] {
			return nil, b.linkRefusal(key, graphstore.TupleServes, requirement)
		}
	}
	var changes []graphstore.Tuple
	var kept []string
	for _, was := range served {
		if slices.Contains(wanted, was.ToID) || hidden[nodeKey{kind: was.ToKind, id: was.ToID}] {
			kept = append(kept, was.ToID)
			continue
		}
		changes = append(changes, b.tuple(key, graphstore.TupleServes, was.ToKind, was.ToID, false))
	}
	for _, requirement := range wanted {
		if !slices.Contains(kept, requirement) {
			changes = append(changes, b.tuple(key, graphstore.TupleServes, graphstore.KindRequirement, requirement, true))
		}
	}
	return changes, nil
}

var informedByKinds = []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage, graphstore.KindConstraint}

var informedBySQL = `
	select key.kind, key.id
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	where not exists (
		select 1 from graph_nodes n
		where n.kind = key.kind and n.id = key.id and n.state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("n", "$4") + `
		  and case key.kind
			when '` + graphstore.KindAsk + `' then exists (
				select 1 from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a where a.id = key.id::uuid and a.issue_key = $3)
			when '` + graphstore.KindComment + `' then exists (
				select 1 from comments c where c.id = key.id::uuid and c.issue_key = $3 and c.deleted_at is null)
			when '` + graphstore.KindMessage + `' then exists (
				select 1 from messages m where m.id = key.id::uuid and m.issue_key = $3 and m.deleted_at is null)
			else coalesce((
				select p.asserted from graph_tuples p
				where p.from_kind = n.kind and p.from_id = n.id and p.kind = '` + graphstore.TuplePartOf + `'
				  and p.to_kind = '` + graphstore.KindIssue + `' and p.to_id = $3
				order by p.seq desc limit 1), false)
		  end)
	order by key.position
	limit 1`

func (b *batch) informedByAddress(source nodeKey) string {
	if source.kind == graphstore.KindConstraint {
		return Address(source.kind, source.id)
	}
	return "dispatch://" + b.issue + "/" + source.kind + "/" + source.id
}

func (b *batch) unreadable(address string) error {
	return refuse(apicode.InformedByUnreadable,
		"informed_by names %s, which is no ask, comment, message or constraint of issue %s that this writer reads", address, b.issue)
}

func (b *batch) informedBy(ctx context.Context, key nodeKey, addresses []string) ([]nodeKey, error) {
	if key.kind != graphstore.KindRequirement {
		if addresses != nil {
			return nil, refuse(apicode.NodeOperationInput, "only a requirement takes informed_by")
		}
		return nil, nil
	}
	var sources []nodeKey
	for _, address := range addresses {
		ref, ok := text.ParseRef(address, text.Origins{})
		id, err := uuid.Parse(ref.ID)
		if !ok || err != nil || ref.Block != "" || ref.Document != "" || !slices.Contains(informedByKinds, ref.Kind) {
			return nil, refuse(apicode.NodeOperationInput,
				"informed_by names %q, which is no address of an ask, a comment, a message or a constraint", address)
		}
		if ref.Kind != graphstore.KindConstraint && ref.IssueKey != b.issue {
			return nil, b.unreadable(address)
		}
		if source := (nodeKey{kind: ref.Kind, id: id.String()}); !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, len(sources)), make([]string, len(sources))
	for index, source := range sources {
		kinds[index], ids[index] = source.kind, source.id
	}
	var unseen nodeKey
	stop := access.Span(ctx)
	err := b.tx.QueryRow(ctx, informedBySQL, kinds, ids, b.issue, refs.VisibilityArg(b.writer)).Scan(&unseen.kind, &unseen.id)
	stop()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return sources, nil
	case err != nil:
		return nil, fmt.Errorf("read the nodes informed_by names: %w", err)
	}
	return nil, b.unreadable(b.informedByAddress(unseen))
}

func (b *batch) informedByChanges(ctx context.Context, key nodeKey, addresses []string) ([]graphstore.Tuple, error) {
	wanted, err := b.informedBy(ctx, key, addresses)
	if err != nil {
		return nil, err
	}
	held, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TupleInformedBy})
	if err != nil {
		return nil, err
	}
	var changes []graphstore.Tuple
	var kept []nodeKey
	for _, was := range held {
		if source := (nodeKey{kind: was.ToKind, id: was.ToID}); slices.Contains(wanted, source) {
			kept = append(kept, source)
			continue
		}
		changes = append(changes, b.tuple(key, graphstore.TupleInformedBy, was.ToKind, was.ToID, false))
	}
	for _, source := range wanted {
		if !slices.Contains(kept, source) {
			changes = append(changes, b.tuple(key, graphstore.TupleInformedBy, source.kind, source.id, true))
		}
	}
	return changes, nil
}

func checkFields(kind string, supplied, held map[string]string, create bool) (map[string]string, error) {
	if kind != graphstore.KindCheck {
		if len(supplied) > 0 {
			return nil, refuse(apicode.NodeOperationInput, "only a check takes fields")
		}
		return nil, nil
	}
	attributes, _ := pmdoc.BlockTypeAttributes(graphstore.KindCheck)
	fields := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(supplied)) {
		value := supplied[name]
		attribute, known := attributes.Lookup(name)
		if !known || name == "serves" || attribute.Server {
			return nil, refuse(apicode.NodeOperationInput, "a check takes no field %q: its fields are %s", name, strings.Join(FieldNames(), ", "))
		}
		switch {
		case value == "":
		case attribute.Kind == "enum" && !slices.Contains(attribute.Choices, value):
			return nil, refuse(apicode.InvalidAttributeValue, "the check field %s takes %s, not %q", name, strings.Join(attribute.Choices, ", "), value)
		case attribute.Kind == "bool" && value != "true" && value != "false":
			return nil, refuse(apicode.InvalidAttributeValue, "the check field %s takes true or false, not %q", name, value)
		}
		fields[name] = lineending.ToLF(value)
	}
	value := func(name string) string {
		if set, given := fields[name]; given {
			return set
		}
		return held[name]
	}
	if create && fields["when"] == "" {
		fields["when"] = "before_merge"
	}
	if !create && value("when") == "" {
		return nil, refuse(apicode.NodeOperationInput, "a check keeps its when: set it to before_merge, after_merge or default_branch")
	}
	if value("when") == "before_merge" && strings.TrimSpace(value("negative_control")) == "" {
		return nil, refuse(apicode.NegativeControlRequired, "a before_merge check needs a negative_control: how its run is shown able to fail")
	}
	return fields, nil
}

// FieldNames is the fields a check takes, in the order the check block declares them: every
// attribute of the check block but serves, which a check states by its serves tuples.
func FieldNames() []string {
	attributes, _ := pmdoc.BlockTypeAttributes(graphstore.KindCheck)
	var names []string
	for _, attribute := range attributes {
		if attribute.Name != "serves" && !attribute.Server {
			names = append(names, attribute.Name)
		}
	}
	return names
}

// PrepareJSONSchema names, in the API's schema, the fields a check takes: the check block's own
// declaration (FieldNames), which is what checkFields holds a write to. A client reads there which
// names it may send, and no other name.
func (NodeOperation) PrepareJSONSchema(schema *jsonschema.Schema) error {
	fields := (&jsonschema.Schema{}).WithType(jsonschema.Object.Type())
	for _, name := range FieldNames() {
		field := (&jsonschema.Schema{}).WithType(jsonschema.String.Type())
		fields.WithPropertiesItem(name, field.ToSchemaOrBool())
	}
	none := false
	fields.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &none})
	schema.Properties["fields"] = fields.ToSchemaOrBool()
	return nil
}

func currentValues(ctx context.Context, q store.Queryer, key nodeKey) (map[string]string, error) {
	rows, err := q.Query(ctx, graphstore.CurrentValuesSQL, key.kind, key.id)
	if err != nil {
		return nil, fmt.Errorf("read the values of %s %s: %w", key.kind, key.id, err)
	}
	values := map[string]string{}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		values[name] = value
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the values of %s %s: %w", key.kind, key.id, err)
	}
	return values, nil
}

func (b *batch) treePlace(ctx context.Context, key, parent nodeKey, under, after string) (graphstore.TreePlace, error) {
	place := graphstore.TreePlace{ParentKind: parent.kind, ParentID: parent.id}
	if after != "" {
		if named, err := b.parseSource(key, after); err == nil && named == parent || parent.kind == graphstore.KindIssue && after == under {
			place.AfterKind, place.AfterID = parent.kind, parent.id
		} else {
			kind, id, ok, err := AfterNode(ctx, b.tx, b.issue, after)
			if err != nil {
				return graphstore.TreePlace{}, err
			}
			if !ok {
				return graphstore.TreePlace{}, afterRefused(key, under, after)
			}
			place.AfterKind, place.AfterID = kind, id
		}
	}
	return place, nil
}

// standsThere reports whether key, which stands under parent, already stands where a move with after
// puts it. An empty after leaves it where it stands.
func (b *batch) standsThere(ctx context.Context, key, parent nodeKey, under, after string) (bool, error) {
	if after == "" {
		return true, nil
	}
	place, err := b.treePlace(ctx, key, parent, under, after)
	if err != nil {
		return false, err
	}
	return graphstore.StandsAt(ctx, b.tx, place, key.kind, key.id)
}

func (b *batch) place(ctx context.Context, key, parent nodeKey, under, after string) (string, error) {
	place, err := b.treePlace(ctx, key, parent, under, after)
	if err != nil {
		return "", err
	}
	position, found, err := graphstore.PlaceRank(ctx, b.tx, place, key.kind, key.id, b.at)
	if err != nil {
		return "", err
	}
	if !found {
		return "", afterRefused(key, under, after)
	}
	return position, nil
}

func afterRefused(key nodeKey, under, after string) error {
	return refuse(apicode.UnderInput, "%s", AfterRefused(article(key.kind), under, after))
}

// AfterRefused is the refusal of an after that names no node standing right under the node under
// names, for a write of what ("an ask", "a requirement"). A malformed address, a missing node, a
// node of another issue or under another node, the node itself and a node the writer cannot read
// get the same words, so the refusal cannot show which.
func AfterRefused(what, under, after string) string {
	return fmt.Sprintf("after %s names no node that stands right under %s and that you can read: name %s itself, "+
		"which writes %s first under it, or by its dispatch:// address a node that stands right under it, "+
		"which writes %s right after that node", after, under, under, what, what)
}
