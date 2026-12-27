package conversationnodes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	InputInvalid       = "NODE_OPERATION_INPUT"
	KindNotServed      = "NODE_KIND_NOT_SERVED"
	SourceMissing      = "NODE_NEEDS_SOURCE"
	ControlRequired    = "NEGATIVE_CONTROL_REQUIRED"
	NotFound           = "NOT_FOUND"
	Changed            = "NODE_CHANGED"
	Gone               = "NODE_GONE"
	DeleteNotPermitted = "DELETE_NOT_PERMITTED"
	IssueClosed        = "ISSUE_CLOSED"
	IssueNotFound      = "ISSUE_NOT_FOUND"
)

const maxOperations = 100

type Operation struct {
	Op        string         `json:"op" required:"true" enum:"create,text,set,move,delete"`
	Kind      string         `json:"kind,omitempty"`
	Node      string         `json:"node,omitempty"`
	Under     string         `json:"under,omitempty"`
	Text      *string        `json:"text,omitempty"`
	Fields    map[string]any `json:"fields,omitempty"`
	Serves    []string       `json:"serves,omitempty"`
	Revision  *string        `json:"revision,omitempty"`
	Selection *Selection     `json:"selection,omitempty"`
}

type Selection struct {
	Quote      string    `json:"quote" required:"true"`
	Occurrence *int      `json:"occurrence" required:"true" nullable:"false"`
	AnswerAt   time.Time `json:"answer_at" required:"true"`
	Choice     *int      `json:"choice,omitempty"`
}

type Written struct {
	Nodes   []WrittenNode `json:"nodes" nullable:"false"`
	Changed bool          `json:"-"`
}

type WrittenNode struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type Refusal struct {
	Code, Detail, CurrentRevision string
}

func (e *Refusal) Error() string { return e.Detail }

func refuse(code, format string, args ...any) error {
	return &Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

type prepared struct {
	Operation
	node, parent graphstore.NodeKey
	serves       []graphstore.NodeKey
}

func Apply(ctx context.Context, tx pgx.Tx, actor model.Actor, issue string, ops []Operation) (Written, error) {
	if len(ops) == 0 || len(ops) > maxOperations {
		return Written{}, refuse(InputInvalid, "ops must hold between 1 and %d operations", maxOperations)
	}
	preparedOps, err := prepare(ops)
	if err != nil {
		return Written{}, err
	}
	for index := range preparedOps {
		if preparedOps[index].Op == "create" && preparedOps[index].node.Kind == "block" {
			preparedOps[index].node.ID = issue + "/tree#" + preparedOps[index].node.ID
		}
	}
	var project, status string
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue),
		`select project_key,status from issues where key=$1`,
		[]any{issue}, &project, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Written{}, refuse(IssueNotFound, "issue not found")
		}
		return Written{}, err
	}
	if err := store.LockOwnersShared(ctx, tx, store.ProjectOwner(project)); err != nil {
		return Written{}, err
	}
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		return Written{}, err
	}
	if !viewer.All && !slices.Contains(viewer.Sees, project) {
		return Written{}, refuse(IssueNotFound, "issue not found")
	}
	if status == "done" {
		return Written{}, refuse(IssueClosed, "issue %s is done", issue)
	}
	if err := lockSelectedAnswers(ctx, tx, viewer, issue, project, preparedOps); err != nil {
		return Written{}, err
	}
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(actor)); err != nil {
		return Written{}, err
	}
	if err := lockPlan(ctx, tx, actor, preparedOps); err != nil {
		return Written{}, err
	}
	viewer, err = access.Resolve(ctx, tx, actor)
	if err != nil {
		return Written{}, err
	}
	if !viewer.All && !slices.Contains(viewer.Sees, project) {
		return Written{}, refuse(IssueNotFound, "issue not found")
	}
	result := Written{Nodes: make([]WrittenNode, 0, len(ops))}
	changed := make(map[graphstore.NodeKey]bool)
	for _, operation := range preparedOps {
		state, mutated, err := write(ctx, tx, actor, issue, project, operation)
		if err != nil {
			return Written{}, err
		}
		changed[operation.node] = changed[operation.node] || mutated
		result.Nodes = append(result.Nodes, WrittenNode{Address: address(operation.node), State: state})
	}
	// The request-key hook can defer graph-head publication to COMMIT. The transaction
	// identity is already known and is the revision of every node changed by this write.
	var transaction string
	if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction')`).Scan(&transaction); err != nil {
		return Written{}, err
	}
	for index, operation := range preparedOps {
		if changed[operation.node] {
			result.Changed = true
			result.Nodes[index].Revision = transaction
			continue
		}
		revision, err := graphstore.NodeRevision(ctx, tx, operation.node.Kind, operation.node.ID)
		if err != nil {
			return Written{}, err
		}
		result.Nodes[index].Revision = revision
	}
	return result, nil
}

func prepare(ops []Operation) ([]prepared, error) {
	out := make([]prepared, 0, len(ops))
	for _, operation := range ops {
		p := prepared{Operation: operation}
		switch operation.Op {
		case "create":
			p.node = graphstore.NodeKey{Kind: operation.Kind, ID: uuid.NewString()}
			if operation.Kind == graphstore.CriterionSupertag {
				p.node.Kind = "block"
			}
		case "text", "set", "move", "delete":
			p.node = keyOf(operation.Node)
			if p.node.ID == "" {
				return nil, refuse(InputInvalid, "%s needs a node address", operation.Op)
			}
		default:
			return nil, refuse(InputInvalid, "unknown node operation %q", operation.Op)
		}
		if !graphstore.IsConversationNode(p.node.Kind) &&
			(p.node.Kind != "block" || p.Op == "create" && p.Kind != graphstore.CriterionSupertag) {
			return nil, refuse(KindNotServed, "node kind %q takes no conversation operation", p.node.Kind)
		}
		if p.node.Kind == "block" && (p.Op == "set" || p.Serves != nil || p.Fields != nil || p.Selection != nil) {
			return nil, refuse(InputInvalid, "a criterion takes only its text, parent and revision")
		}
		if (p.Op == "create" || p.Op == "text") && (p.Text == nil || strings.TrimSpace(*p.Text) == "") {
			return nil, refuse(InputInvalid, "%s needs nonempty text", p.Op)
		}
		if p.Op == "text" && (p.Fields != nil || p.Serves != nil || p.Under != "") ||
			p.Op == "move" && (p.Text != nil || p.Fields != nil) ||
			p.Op == "delete" && (p.Text != nil || p.Fields != nil || p.Serves != nil || p.Under != "") ||
			p.Op == "set" && (p.Text != nil || p.Under != "") {
			return nil, refuse(InputInvalid, "fields do not match the %s operation", p.Op)
		}
		if len(operation.Serves) > 100 {
			return nil, refuse(InputInvalid, "serves may name at most 100 nodes")
		}
		for _, ref := range operation.Serves {
			key := keyOf(ref)
			if key.ID == "" || slices.Contains(p.serves, key) {
				return nil, refuse(InputInvalid, "serves needs distinct requirement addresses")
			}
			p.serves = append(p.serves, key)
		}
		if p.Under != "" {
			p.parent = keyOf(p.Under)
			if p.parent.ID == "" {
				return nil, graphstore.ConversationNeedsSource(p.node.Kind)
			}
		} else if p.Op == "create" && p.node.Kind == graphstore.KindCheck && len(p.serves) > 0 {
			p.parent = p.serves[0]
		}
		if picked := p.Selection; picked != nil {
			if p.Op != "create" || p.parent.Kind != graphstore.KindAsk || strings.TrimSpace(picked.Quote) == "" ||
				len(picked.Quote) > 4096 || picked.Occurrence == nil || *picked.Occurrence < 0 || picked.AnswerAt.IsZero() ||
				(picked.Choice != nil && *picked.Choice < 0) {
				return nil, refuse(InputInvalid, "a selection must name nonempty words and a nonnegative occurrence under the source answer")
			}
		}
		if p.Text != nil && len(*p.Text) > 40000 {
			return nil, refuse(InputInvalid, "conversation node text exceeds 40000 bytes")
		}
		if (p.Op == "move" || p.Op == "create") && p.parent.ID == "" {
			return nil, graphstore.ConversationNeedsSource(p.node.Kind)
		}
		out = append(out, p)
	}
	return out, nil
}

func lockPlan(ctx context.Context, tx pgx.Tx, actor model.Actor, ops []prepared) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, operation := range ops {
			b.RegisterGraphNode(operation.node.Kind, operation.node.ID)
			if operation.Op == "create" {
				authors, facts, _ := graphstore.AuthorFacts(operation.node.Kind, operation.node.ID, actor, time.Time{}, graphstore.NoEvent)
				graphstore.RegisterFacts(b, authors, facts)
			}
			if operation.parent.ID != "" {
				b.RegisterGraphNode(operation.parent.Kind, operation.parent.ID)
			}
			for _, served := range operation.serves {
				b.RegisterGraphNode(served.Kind, served.ID)
			}
		}
		b.Queue("hold the planned nodes for the conversation write", `select 1`)
		return nil
	})
}

func write(ctx context.Context, tx pgx.Tx, actor model.Actor, issue, project string, op prepared) (string, bool, error) {
	targets := slices.Clone(op.serves)
	if op.parent.ID != "" {
		targets = append(targets, op.parent)
	}
	if len(targets) != 0 {
		sourceKind := op.node.Kind
		if sourceKind == "block" {
			sourceKind = graphstore.CriterionSupertag
		}
		if err := graphstore.CheckConversationTargetVisibility(ctx, tx, actor, sourceKind, targets); err != nil {
			return "", false, err
		}
	}
	if parsed, ok := text.ParseRef(op.Under, text.Origins{}); ok && parsed.IssueKey != "" &&
		(op.parent.Kind == graphstore.KindAsk || op.parent.Kind == graphstore.KindComment || op.parent.Kind == graphstore.KindMessage) {
		var owner string
		table := map[string]string{graphstore.KindAsk: "asks", graphstore.KindComment: "comments", graphstore.KindMessage: "messages"}[op.parent.Kind]
		err := tx.QueryRow(ctx, `select issue_key from `+table+` where id=$1 and issue_key is not null`, op.parent.ID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && owner != parsed.IssueKey {
			return "", false, graphstore.ConversationNeedsSource(op.node.Kind)
		}
		if err != nil {
			return "", false, err
		}
	}
	at, err := graphstore.StatementTime(ctx, tx, op.node.Kind, op.node.ID)
	if err != nil {
		return "", false, err
	}
	if op.Op == "create" {
		if op.node.Kind == "block" && (!actor.Credential.IsPerson() || !graphstore.PersonOwnsCriterion(actor)) {
			return "", false, refuse(InputInvalid, "only a person's own act writes a criterion")
		}
		state, err := create(ctx, tx, actor, at, issue, project, op)
		return state, err == nil, err
	}
	stored, held, err := graphstore.ReadAnyNode(ctx, tx, op.node.Kind, op.node.ID)
	if err != nil {
		return "", false, err
	}
	if !held || stored.Project != project || stored.Visibility != graphstore.VisibilityProject {
		return "", false, refuse(NotFound, "no conversation node %s on %s", address(op.node), issue)
	}
	facts, err := currentFacts(ctx, tx, op.node)
	if err != nil {
		return "", false, err
	}
	if valueOf(facts, graphstore.TupleOfIssue) != issue || op.node.Kind == "block" && stored.Supertag != graphstore.CriterionSupertag {
		return "", false, refuse(NotFound, "no conversation node %s on %s", address(op.node), issue)
	}
	if op.node.Kind == "block" && (!actor.Credential.IsPerson() || !graphstore.PersonOwnsCriterion(actor)) {
		return "", false, refuse(InputInvalid, "only a person's own act writes a criterion")
	}
	if stored.State == graphstore.StateGone {
		return "", false, refuse(Gone, "%s is gone", address(op.node))
	}
	if op.Revision != nil {
		revision, err := graphstore.NodeRevision(ctx, tx, op.node.Kind, op.node.ID)
		if err != nil {
			return "", false, err
		}
		if *op.Revision != revision {
			return "", false, &Refusal{Code: Changed, Detail: address(op.node) + " changed since that revision", CurrentRevision: revision}
		}
	}
	return update(ctx, tx, actor, at, stored, facts, op)
}

func create(ctx context.Context, tx pgx.Tx, actor model.Actor, at time.Time, issue, project string, op prepared) (string, error) {
	state := graphstore.StartState(actor)
	storedActor := actor.Recorded()
	node := graphstore.Node{Kind: op.node.Kind, ID: op.node.ID, Supertag: op.node.Kind, State: state,
		Visibility: graphstore.VisibilityProject, Project: project, MadeAt: at, MadeBy: actor, Changed: true}
	if op.node.Kind == "block" {
		state, node.State, node.Supertag = graphstore.StateLive, graphstore.StateLive, graphstore.CriterionSupertag
	}
	nodes, tuples, _ := graphstore.AuthorFacts(node.Kind, node.ID, storedActor, at, graphstore.NoEvent)
	nodes = append(nodes, node)
	tuple := tupleFor(op.node, actor, at)
	position, err := nextRank(ctx, tx, op.parent)
	if err != nil {
		return "", err
	}
	tuples = append(tuples, tuple(graphstore.TupleOfIssue, graphstore.KindIssue, issue, true),
		tuple(graphstore.TuplePartOf, op.parent.Kind, op.parent.ID, true),
		tuple(graphstore.AttributeText, graphstore.KindValue, *op.Text, true),
		tuple(graphstore.AttributeRank, graphstore.KindValue, position, true))
	if picked := op.Selection; picked != nil {
		placement := graphstore.SourcePlacement{
			Issue: issue, Kind: op.node.Kind, ParentKind: op.parent.Kind, ParentID: op.parent.ID, Serves: op.serves,
		}
		if err := graphstore.CheckSource(ctx, tx, placement); err != nil {
			return "", err
		}
		span, err := selectedRange(ctx, tx, actor, project, placement, *picked)
		if err != nil {
			return "", err
		}
		tuples = append(tuples, tuple("source_quote", graphstore.KindValue, picked.Quote, true),
			tuple("source_occurrence", graphstore.KindValue, fmt.Sprint(*picked.Occurrence), true),
			tuple("source_answer_at", graphstore.KindValue, picked.AnswerAt.Format(time.RFC3339Nano), true),
			tuple("source_from", graphstore.KindValue, fmt.Sprint(span.From), true),
			tuple("source_to", graphstore.KindValue, fmt.Sprint(span.To), true))
		if picked.Choice != nil {
			tuples = append(tuples, tuple("source_choice", graphstore.KindValue, fmt.Sprint(*picked.Choice), true))
		}
	}
	fields, err := fieldsOf(ctx, tx, op.node, op.Fields, true, nil)
	if err != nil {
		return "", err
	}
	if err := checkNegativeControl(op.node.Kind, fields, nil); err != nil {
		return "", err
	}
	tuples = append(tuples, fieldChanges(tuple, nil, fields)...)
	tuples = append(tuples, servesChanges(tuple, nil, op.serves)...)
	return state, graphstore.Write(ctx, tx, nodes, tuples)
}

func update(ctx context.Context, tx pgx.Tx, actor model.Actor, at time.Time, stored graphstore.Node, facts []graphstore.Tuple, op prepared) (string, bool, error) {
	state := stored.State
	tuple := tupleFor(op.node, actor, at)
	var changes []graphstore.Tuple
	switch op.Op {
	case "delete":
		if !graphstore.MayDeleteConversationNode(actor, stored.MadeBy, stored.State) {
			return "", false, refuse(DeleteNotPermitted, "only a person or the proposal's author can delete it")
		}
		state = graphstore.StateGone
	case "text":
		if valueOf(facts, graphstore.AttributeText) != *op.Text {
			changes = append(changes, tuple(graphstore.AttributeText, graphstore.KindValue, *op.Text, true))
		}
	case "move":
		for _, held := range facts {
			if held.Kind != graphstore.TuplePartOf {
				continue
			}
			if held.ToKind == op.parent.Kind && held.ToID == op.parent.ID {
				if op.Serves != nil {
					op.Op = "set"
					return update(ctx, tx, actor, at, stored, facts, op)
				}
				return state, false, nil
			}
			changes = append(changes, tuple(held.Kind, held.ToKind, held.ToID, false))
		}
		position, err := nextRank(ctx, tx, op.parent)
		if err != nil {
			return "", false, err
		}
		changes = append(changes, tuple(graphstore.TuplePartOf, op.parent.Kind, op.parent.ID, true),
			tuple(graphstore.AttributeRank, graphstore.KindValue, position, true))
		for _, field := range []string{"source_quote", "source_occurrence", "source_answer_at", "source_from", "source_to", "source_choice"} {
			if value := valueOf(facts, field); value != "" {
				changes = append(changes, tuple(field, graphstore.KindValue, value, false))
			}
		}
		if op.Serves != nil {
			changes = append(changes, servesChanges(tuple, facts, op.serves)...)
		}
	case "set":
		fields, err := fieldsOf(ctx, tx, op.node, op.Fields, false, facts)
		if err != nil {
			return "", false, err
		}
		if err := checkNegativeControl(op.node.Kind, fields, facts); err != nil {
			return "", false, err
		}
		changes = append(changes, fieldChanges(tuple, facts, fields)...)
		if op.Serves != nil {
			changes = append(changes, servesChanges(tuple, facts, op.serves)...)
		}
	}
	if len(changes) == 0 && state == stored.State {
		return state, false, nil
	}
	if state == graphstore.StateSettled && !graphstore.MaySettleConversationNode(actor) {
		state = graphstore.StateProposed
	}
	var nodes []graphstore.Node
	if stored.Kind == "block" && state != graphstore.StateGone {
		state = graphstore.StateLive
	}
	if state != stored.State || stored.Kind == "block" {
		stored.State, stored.Restates, stored.KeepsCause, stored.Changed = state, false, true, true
		stored.MadeBy, stored.MadeAt, stored.SourceEvent = actor, at, graphstore.NoEvent
		nodes = []graphstore.Node{stored}
	}
	err := graphstore.Write(ctx, tx, nodes, changes)
	return state, err == nil, err
}

type newTuple func(kind, toKind, toID string, asserted bool) graphstore.Tuple

func tupleFor(from graphstore.NodeKey, actor model.Actor, at time.Time) newTuple {
	return func(kind, toKind, toID string, asserted bool) graphstore.Tuple {
		return graphstore.Tuple{FromKind: from.Kind, FromID: from.ID, Kind: kind, ToKind: toKind, ToID: toID,
			At: at, Who: actor, Asserted: asserted}
	}
}

func valueOf(facts []graphstore.Tuple, kind string) string {
	for _, fact := range facts {
		if fact.Kind == kind {
			return fact.ToID
		}
	}
	return ""
}

func fieldsOf(ctx context.Context, tx pgx.Tx, node graphstore.NodeKey, supplied map[string]any, create bool, held []graphstore.Tuple) (map[string]*string, error) {
	kind := node.Kind
	if len(supplied) != 0 && kind != graphstore.KindCheck {
		return nil, refuse(InputInvalid, "only a check operation takes check fields")
	}
	fields := make(map[string]*string, len(supplied))
	if kind != graphstore.KindCheck {
		return fields, nil
	}
	definitions, _ := pmdoc.BlockTypeAttributes(kind)
	if create {
		for _, definition := range definitions {
			if definition.Default != nil && definition.Name != "serves" && !definition.Server {
				encoded, err := pmdoc.EncodeAuthoredBlockField(kind, definition.Name, definition.Default, "")
				if err != nil {
					return nil, err
				}
				fields[definition.Name] = &encoded
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(supplied)) {
		value := supplied[name]
		definition, known := definitions.Lookup(name)
		if !known || name == "serves" || definition.Server {
			return nil, refuse(InputInvalid, "check field %q is not writable here", name)
		}
		if value == nil {
			fields[name] = nil
			continue
		}
		encoded, err := pmdoc.EncodeAuthoredBlockField(kind, name, value, valueOf(held, name))
		if err != nil {
			return nil, refuse(InputInvalid, "check field %s: %v", name, err)
		}
		if name == "ci_check" {
			encoded = strings.TrimSpace(encoded)
			if encoded == "" {
				return nil, refuse(InputInvalid, "ci_check must name a job. To remove it, set it to null.")
			}
		}
		fields[name] = &encoded
	}
	bytes := 0
	for _, definition := range definitions {
		encoded, supplied := fields[definition.Name]
		if supplied && encoded != nil {
			bytes += len(*encoded)
		} else if !supplied {
			bytes += len(valueOf(held, definition.Name))
		}
	}
	// JSON can expand a control byte to six bytes. Leave room for text, links and node metadata.
	if bytes > 250_000 {
		return nil, refuse(InputInvalid, "check fields exceed 250000 bytes combined")
	}
	if branches := fields["branches"]; branches != nil {
		if err := docs.ValidateCheckBranches(node.ID, *branches); err != nil {
			return nil, refuse(InputInvalid, "%v", err)
		}
	}
	current := func(name string) string {
		if value, changed := fields[name]; changed {
			if value == nil {
				return ""
			}
			return *value
		}
		return valueOf(held, name)
	}
	attrs := docs.CheckAttributes{
		When: current("when"), Run: current("run"), NegativeControl: current("negative_control"),
		CICheck: current("ci_check"), CIRepo: current("ci_repo"), Subject: current("subject"), Program: current("program"),
	}
	if err := docs.ValidateNodeCheck(ctx, tx, node.ID, valueOf(held, "ci_check"), attrs); err != nil {
		var invalid *docs.ErrInvalidCICheck
		if errors.As(err, &invalid) {
			return nil, refuse(InputInvalid, "%v", err)
		}
		return nil, err
	}
	return fields, nil
}

func fieldChanges(tuple newTuple, facts []graphstore.Tuple, fields map[string]*string) []graphstore.Tuple {
	var changes []graphstore.Tuple
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		value, held := fields[name], valueOf(facts, name)
		if value == nil {
			if held != "" {
				changes = append(changes, tuple(name, graphstore.KindValue, held, false))
			}
		} else if held != *value {
			changes = append(changes, tuple(name, graphstore.KindValue, *value, true))
		}
	}
	return changes
}

func checkNegativeControl(kind string, fields map[string]*string, facts []graphstore.Tuple) error {
	if kind != graphstore.KindCheck {
		return nil
	}
	value := func(name string) string {
		if pending, present := fields[name]; present {
			if pending != nil {
				return *pending
			}
			return ""
		}
		return valueOf(facts, name)
	}
	if when := value("when"); (when == "" || when == "before_merge") && strings.TrimSpace(value("negative_control")) == "" {
		return refuse(ControlRequired, "a before_merge check needs negative_control")
	}
	return nil
}

func servesChanges(tuple newTuple, facts []graphstore.Tuple, wants []graphstore.NodeKey) []graphstore.Tuple {
	var changes []graphstore.Tuple
	var kept []graphstore.NodeKey
	for _, fact := range facts {
		if fact.Kind != graphstore.TupleServes {
			continue
		}
		key := graphstore.NodeKey{Kind: fact.ToKind, ID: fact.ToID}
		if slices.Contains(wants, key) {
			kept = append(kept, key)
		} else {
			changes = append(changes, tuple(graphstore.TupleServes, key.Kind, key.ID, false))
		}
	}
	for _, want := range wants {
		if !slices.Contains(kept, want) {
			changes = append(changes, tuple(graphstore.TupleServes, want.Kind, want.ID, true))
		}
	}
	return changes
}

func currentFacts(ctx context.Context, tx pgx.Tx, node graphstore.NodeKey) ([]graphstore.Tuple, error) {
	facts, err := graphstore.CurrentOut(ctx, tx, node.Kind, node.ID, nil)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select value.kind,value.to_id from (
		`+graphstore.CurrentTupleRead(`t.kind`, `t.kind,t.to_id,t.asserted`,
		`t.from_kind=$1 and t.from_id=$2 and t.to_kind='value'`)+`
	) value where value.asserted`, node.Kind, node.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		value := graphstore.Tuple{ToKind: graphstore.KindValue, Asserted: true}
		if err := rows.Scan(&value.Kind, &value.ToID); err != nil {
			return nil, err
		}
		facts = append(facts, value)
	}
	return facts, rows.Err()
}

func nextRank(ctx context.Context, q store.Queryer, parent graphstore.NodeKey) (string, error) {
	var last string
	err := q.QueryRow(ctx, `select coalesce(max(ord.to_id collate "C"),'') from (
		`+graphstore.CurrentTupleRead(`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
		`t.kind='part_of' and t.to_kind=$1 and t.to_id=$2 and t.from_kind in ('requirement','check','block')`)+`
	) child cross join lateral (
		select latest.to_id from (`+graphstore.CurrentTupleRead(`t.kind`, `t.to_id,t.asserted`,
		`t.from_kind=child.from_kind and t.from_id=child.from_id and t.kind='rank' and t.to_kind='value'`)+`
		) latest where latest.asserted
	) ord where child.asserted`, parent.Kind, parent.ID).Scan(&last)
	if err != nil {
		return "", err
	}
	return rank.Between(last, ""), nil
}

func address(node graphstore.NodeKey) string {
	if node.Kind == "block" {
		document, id, _ := strings.Cut(node.ID, "#")
		issue, slug, _ := strings.Cut(document, "/")
		return "dispatch://" + issue + "/artifact/" + slug + "#b-" + text.EncodeBlockID(id)
	}
	return "dispatch://" + node.Kind + "/" + node.ID
}

func keyOf(address string) graphstore.NodeKey {
	if ref, ok := text.ParseRef(address, text.Origins{}); ok {
		return graphstore.NodeKey{Kind: ref.Kind, ID: text.TargetID(ref)}
	}
	value := strings.TrimPrefix(address, "dispatch://")
	kind, id, found := strings.Cut(value, "/")
	if found && uuid.Validate(id) == nil {
		return graphstore.NodeKey{Kind: kind, ID: id}
	}
	if found && kind == "block" && strings.Contains(id, "#") {
		return graphstore.NodeKey{Kind: kind, ID: id}
	}
	return graphstore.NodeKey{}
}
