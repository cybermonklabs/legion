package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	// Named so, since the closure text of StepWrite.attributes would hide the package.
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// The forms of a step's names. A task id is a plan's slug, `default` for an issue whose owner gave
// no plan (contracts.StepTaskPattern, the form the Legion daemon's plan read holds a `plan_task`
// block's id to as well, through github.com/sjawhar/envoy/steprecord); a role and a type are a
// word of lowercase letters, digits and hyphens (roleRule), and so is the role a plan's step names
// before its key. The agent, the session and the model are printable ASCII with no space, at most
// 128 characters (contracts.StepAgentTextPattern), since `dispatch steps` joins a record's fields
// with spaces. So are the set model and each model of the answers. An experiment and its variant
// are a name the daemon's settings declare, under the daemon's rule for those names. A commit is a
// whole commit id, as a check result's (commitRule).
var (
	taskForm = regexp.MustCompile(contracts.StepTaskPattern)
	roleForm = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	nameForm = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// taskRule, roleRule and commitRule are taskForm, roleForm and commitid.Valid as a refusal states
// them.
const (
	taskRule   = contracts.StepTaskRule
	roleRule   = "a lowercase letter, then lowercase letters, digits and hyphens, at most 32"
	commitRule = commitid.Words
)

var (
	stepKinds   = []string{StepKindStep, StepKindRetro, StepKindMerge}
	stepResults = []string{ResultPassed, ResultFailed, ResultStopped}
)

// RunsChannel is the Postgres notification channel a write of a run signals its issue on, with the
// number of the newest tuple the write appended as its payload. Every login that can connect to the
// database can listen here, so the payload names no issue: IssuesOfSignals reads which one a number
// stands for. The rows a run's write appends carry no source event (NoEvent), and the run's own
// event is the route's (`step.recorded`, api/issues/steps.go), so inside Dispatch a run write is heard
// here: the live hub listens on this channel to mark an open view of the issue's Legion state owed,
// whose body carries the count IssueRunsRevision reads. PutStep sends it inside the write's own
// transaction, so Postgres delivers it at the commit, to every Dispatch process that listens, and
// never for a write rolled back; and only where the write set a field, so a write sent again, which
// sets nothing, sends nothing, and each signal comes with a rise of that count. A plan's write
// (PutPlan) sends nothing on it, so this channel keeps its one meaning: a plan is no run.
const RunsChannel = "dispatch_workflow_runs"

// PutStep writes one run of one step inside the caller's transaction and answers its node as it
// stands after the write. It sets each field the write states that the node does not hold yet,
// appending one value tuple for each, and leaves each field the node holds as it is, appending
// nothing for it. So a start and an end merge in either order, a write that runs again changes
// nothing, and a later end never replaces an earlier one. The one field taken otherwise is
// returned_to: the result of a run and the step it returned to are one fact, the outcome one end
// reported, so only the write that sets the result sets it, and a node that holds a result keeps
// the destination its own end named, none included.
//
// The write that finds no node makes it, whichever of the two it is, and states the `part_of`
// relation to the issue; it must name the step's whole identity (task, kind, step, role and
// generation), or it is refused ErrStepInput and writes nothing. A write that names a type for a
// node of kind retro or merge is refused ErrStepInput too, since neither has one. The write that
// sets the report states the `reports` relation to that handoff. A type and a rating are judged
// against the kind the write names and against the kind the node holds (typeOfKind,
// ratingOfKind), so a run made as a step never takes a rating, whatever kind a later write calls
// it, and so is a fix_check (fixCheckOfKind), which a run made as a retro or a merge never takes.
// The commits and the fix_check are set once, as every other field is.
//
// A write that appends a tuple signals its issue on RunsChannel inside tx, so the signal goes at
// the commit and a write rolled back sends none; a write that sets nothing sends nothing. It
// answers the fields it set beside the run, each named as the store names it and in the order the
// store states them, so its caller can say what this write moved and append its event for it; a
// write that set none answers none.
func PutStep(ctx context.Context, tx pgx.Tx, write StepWrite, actor model.Actor, at time.Time) (Step, []string, error) {
	return putStep(ctx, tx, write, actor, at, nil)
}

// PutOwnAcceptance writes one run of role acceptance as PutStep writes a run, for a writer that may
// touch only a run it made itself: the issue's assignee, or a session acting with the assignee's
// person-scoped token, recording that it accepted a pull request. The route has held actor to that
// writer. A write of an id whose node another actor made, the daemon's run among them, is refused
// ErrStepOtherWriter and writes nothing, so such a writer never sets a field of another writer's
// run; actors are the same where model.Actor.SameAs says so (a person by the canonical login,
// whatever session it acted through). A write that names another role than RoleAcceptance or
// another kind than StepKindStep is refused ErrStepOtherWriter too: such a run is the daemon's
// record alone, and so is a write that states a field an acceptance does not have
// (ownAttributes), each field only the daemon's run of an agent has among them. It answers the
// fields it set beside the run, as PutStep does.
//
// Its id is a random (version 4) uuid, or the acceptance id of the record's own pull request and
// head (AcceptanceStepID), a version 5 uuid, so a client's retry of one acceptance is the same
// record. Any other id is refused ErrStepInput and writes nothing: the daemon derives each run's id
// as a version 5 uuid of public values in its own namespace, so a person who made a node at that id
// first would be the maker of the daemon's later run, which keeps the attributes its node holds. The
// acceptance id is judged against the pull request and the head the record holds after the write,
// each the node's where it holds it and else the write's, so the write that makes the run names
// both (ownAcceptanceID).
func PutOwnAcceptance(ctx context.Context, tx pgx.Tx, write StepWrite, actor model.Actor, at time.Time) (Step, []string, error) {
	if parsed, err := uuid.Parse(write.ID); err == nil && parsed.Version() != 4 && parsed.Version() != 5 {
		return Step{}, nil, refusal(ErrStepInput, "id %s is a version %d uuid: an acceptance a person records takes a random (version 4) uuid, or its acceptance id, a version 5 uuid (AcceptanceStepID)", parsed, parsed.Version())
	}
	if write.Role != nil && *write.Role != "" && *write.Role != RoleAcceptance {
		return Step{}, nil, fmt.Errorf("%w: role %q is not %s: this writer records an acceptance alone, and a run of any other role is the daemon's record", ErrStepOtherWriter, *write.Role, RoleAcceptance)
	}
	if write.Kind != nil && *write.Kind != "" && *write.Kind != StepKindStep {
		return Step{}, nil, fmt.Errorf("%w: kind %q is not %s: an acceptance is a run of a step a plan names, and a run of any other kind is the daemon's record", ErrStepOtherWriter, *write.Kind, StepKindStep)
	}
	return putStep(ctx, tx, write, actor, at, func(id string, stated []attribute, held map[string]json.RawMessage) error {
		if others := outsideOwnAttributes(stated); len(others) > 0 {
			return fmt.Errorf("%w: this writer states no %s: an acceptance a person records states only %s",
				ErrStepOtherWriter, strings.Join(others, ", "), strings.Join(ownAttributes, ", "))
		}
		if parsed, err := uuid.Parse(id); err == nil && parsed.Version() == 5 {
			return ownAcceptanceID(id, write, held)
		}
		return nil
	})
}

// ownAttributes are the only attributes an acceptance a person records states: its issue and
// project, its identity, its moments and result, its pull request and its commits. Every other
// attribute, each one only the daemon's run of an agent has among them, is another writer's, so a
// field a later release adds to a run is refused a person until it is named here.
var ownAttributes = []string{
	AttributeIssue, AttributeProject, AttributeTask, AttributeKind, AttributeStep, AttributeRole, AttributeGeneration,
	AttributeStartedAt, AttributeEndedAt, AttributeResult, AttributeRepo, AttributePullRequest,
	AttributeStartCommit, AttributeEndCommit,
}

// outsideOwnAttributes names each attribute of stated that is not one of ownAttributes, in the
// order stated holds them.
func outsideOwnAttributes(stated []attribute) []string {
	var others []string
	for _, attribute := range stated {
		if !slices.Contains(ownAttributes, attribute.name) {
			others = append(others, attribute.name)
		}
	}
	return others
}

// ownAcceptanceID refuses ErrStepInput a person's write of id, a version 5 uuid, unless id is the
// acceptance id (AcceptanceStepID) of the write's issue and the pull request and head the record
// holds after the write: each the node's where held holds it, since a write sets neither once the
// node holds it, and else the write's. A write that leaves either unknown is refused too, so the
// node of such an id is never made before its id is judged.
func ownAcceptanceID(id string, write StepWrite, held map[string]json.RawMessage) error {
	repo, err := heldString(held, AttributeRepo)
	if err != nil {
		return fmt.Errorf("decode the repo of step %s: %w", id, err)
	}
	number, _, err := heldNumber(held, AttributePullRequest)
	if err != nil {
		return fmt.Errorf("decode the pull request of step %s: %w", id, err)
	}
	head, err := heldString(held, AttributeEndCommit)
	if err != nil {
		return fmt.Errorf("decode the end commit of step %s: %w", id, err)
	}
	if repo == "" && write.PullRequest != nil {
		repo, number = write.PullRequest.Repo, int64(write.PullRequest.Number)
	}
	if head == "" && write.EndCommit != nil {
		head = *write.EndCommit
	}
	var unknown []string
	if repo == "" || number == 0 {
		unknown = append(unknown, "repo and pull_request")
	}
	if head == "" {
		unknown = append(unknown, AttributeEndCommit)
	}
	if len(unknown) > 0 {
		return refusal(ErrStepInput, "id %s is a version 5 uuid, which a person's acceptance takes only as the acceptance id of its own pull request and head, and this write leaves its %s unknown: the write that makes it names both", id, strings.Join(unknown, " and "))
	}
	if want := AcceptanceStepID(write.Issue, repo, int(number), head); want != id {
		return refusal(ErrStepInput, "id %s is not the acceptance id of %s's pull request %s#%d at %s, which is %s (AcceptanceStepID): a person's acceptance takes a random (version 4) uuid or that id", id, write.Issue, repo, number, head, want)
	}
	return nil
}

// putStep is the write PutStep and PutOwnAcceptance make. own, nil for the daemon's write, holds
// the write to a node actor made, and judges what it states and the node it reaches, the
// attributes that node holds before it ({} for the node this write makes), first in the check.
func putStep(ctx context.Context, tx pgx.Tx, write StepWrite, actor model.Actor, at time.Time, own func(id string, stated []attribute, held map[string]json.RawMessage) error) (Step, []string, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Step{}, nil, err
	}
	missing := write.missingIdentity()
	written, newest, set, err := putNode(ctx, tx, nodeWrite{
		node: graphstore.TypeStep, id: id, issue: write.Issue, stated: stated, makes: len(missing) == 0,
		actor: actor, at: at, ownOnly: own != nil,
		check: func(held map[string]json.RawMessage) error {
			if own != nil {
				if err := own(id, stated, held); err != nil {
					return err
				}
			}
			fixes := write.FixCheck != nil && *write.FixCheck != ""
			if write.Type == nil && write.Rating == nil && !fixes {
				return nil
			}
			kind, err := heldString(held, AttributeKind)
			if err != nil {
				return fmt.Errorf("decode the kind of step %s: %w", id, err)
			}
			if write.Type != nil {
				if err := typeOfKind(kind, *write.Type); err != nil {
					return err
				}
			}
			if write.Rating != nil {
				if err := ratingOfKind(id, kind); err != nil {
					return err
				}
			}
			if fixes {
				if err := fixCheckOfKind(id, kind); err != nil {
					return err
				}
			}
			return nil
		},
		// A run's result and the step it returned to are one fact, so the write takes returned_to
		// only where the node holds no result. attributes() admits returned_to only beside a
		// failed or stopped result, so the write that states it states a result too.
		sets: func(held map[string]json.RawMessage, name string) bool {
			if name != AttributeReturnedTo {
				return true
			}
			_, ended := held[AttributeResult]
			return !ended
		},
	})
	var other *nodeOfAnotherIssue
	switch {
	case errors.Is(err, errNoNode):
		return Step{}, nil, unmadeError{refusal(ErrStepInput, "step %s holds no node yet, and this write, which would make it, does not name its %s: the first write of a step names its task, kind, step, role and generation",
			id, strings.Join(missing, ", "))}
	case errors.As(err, &other):
		return Step{}, nil, &OtherIssueError{refusal: ErrStepOtherIssue, record: "step " + id, Issue: other.issue, named: write.Issue}
	case errors.Is(err, errOtherMaker):
		return Step{}, nil, fmt.Errorf("%w: step %s was made by another writer, and this writer writes only an acceptance it made itself", ErrStepOtherWriter, id)
	case err != nil:
		return Step{}, nil, err
	}
	if len(set) > 0 {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, RunsChannel, strconv.FormatInt(newest, 10)); err != nil {
			return Step{}, nil, fmt.Errorf("signal the runs of %s: %w", write.Issue, err)
		}
	}
	step, err := stepMadeBy(id, written.Attributes, written.MadeBy, written.MadeAt)
	if err != nil {
		return Step{}, nil, err
	}
	return step, set, nil
}

// nodeWrite is one write of one node of the store: its type, its id and the issue it is part of,
// the attributes it states, whether it names the node's whole identity and so may make it, who
// writes it when, and whether it may touch only a node its own writer made.
type nodeWrite struct {
	node      graphstore.NodeType
	id, issue string
	stated    []attribute
	makes     bool
	actor     model.Actor
	at        time.Time
	// ownOnly refuses the write, errOtherMaker, where the node holds a maker that is not actor
	// (model.Actor.SameAs: a person who acted through another session is the same person).
	ownOnly bool
	// check judges the write against the attributes the node holds before it ({} for the node
	// this write makes); a refusal is answered as it is. Nil takes every write.
	check func(held map[string]json.RawMessage) error
	// replaces judges the write against the attributes the node holds before it and answers the
	// attributes of its own it sets whether the node holds them or not, one fact the write
	// replaces whole; an error is answered as it is. Nil, or an answer of none, replaces nothing.
	replaces func(held map[string]json.RawMessage) ([]string, error)
	// sets says whether the write sets the attribute called name, which the node does not hold
	// yet or the write replaces, given the attributes the node holds before it. Nil sets each.
	sets func(held map[string]json.RawMessage, name string) bool
}

// errNoNode is a write that finds no node and does not name the identity that would make one; the
// caller refuses it in its own words.
var errNoNode = errors.New("no node, and the write does not name its identity")

// errOtherMaker is a write that may touch only a node its own writer made (nodeWrite.ownOnly), of
// a node another writer made; the caller refuses it in its own words.
var errOtherMaker = errors.New("the node was made by another writer")

// nodeOfAnotherIssue is a write of an id whose node is part of issue, not of the write's issue;
// the caller refuses it in its own words.
type nodeOfAnotherIssue struct{ issue string }

func (other *nodeOfAnotherIssue) Error() string { return "the node is part of " + other.issue }

// OtherIssueError refuses a write of a record that is part of Issue under the name of another issue.
type OtherIssueError struct {
	refusal       error
	record, named string
	Issue         string
}

func (e *OtherIssueError) Error() string { return e.Naming(e.Issue) }

func (e *OtherIssueError) Unwrap() error { return e.refusal }

// Naming is the text of the refusal with holder in the place of Issue.
func (e *OtherIssueError) Naming(holder string) string {
	return fmt.Sprintf("%v: %s is part of %s, and this write names %s", e.refusal, e.record, holder, e.named)
}

// putNode is the one write of a node, a run's, a plan's, a milestone's or an attestation's, inside the
// caller's transaction, through graphstore.ChangeNode. It answers the node as it stands after the
// write, the number of its newest fact, and the attributes it set, in the order the write states them,
// which a write that sets nothing answers none of. It sets each attribute the write states that the
// node does not hold yet or that the write replaces (nodeWrite.replaces), where the write sets it
// (nodeWrite.sets), stating one fact for each, and leaves every other the node holds, stating nothing
// for it. The write that makes the node states its `part_of` link to the issue, whose project is the
// node's. A refusal comes before anything is changed, but the node a refused write made is the
// caller's to roll back with its transaction.
//
// Two writes of one id at one time take turns (ChangeNode), so the second one reads everything the
// first wrote, its maker included.
func putNode(ctx context.Context, tx pgx.Tx, write nodeWrite) (graphstore.HeldNode, int64, []string, error) {
	target := graphstore.NodeTarget{Type: write.node, ID: write.id}
	if write.makes {
		project, _, _ := strings.Cut(write.issue, "-")
		target.Make = &graphstore.NewNode{Project: project, At: write.at, By: write.actor}
	}
	var set []string
	node, newest, err := graphstore.ChangeNode(ctx, tx, target, func(held graphstore.HeldNode) (change graphstore.NodeChange, err error) {
		change, set, err = write.judge(held)
		return change, err
	})
	if errors.Is(err, graphstore.ErrNoNode) {
		err = errNoNode
	}
	if err != nil {
		return graphstore.HeldNode{}, 0, nil, err
	}
	return node, newest, set, nil
}

// judge is what the write changes of the node that holds held, and the attributes it sets.
func (write nodeWrite) judge(node graphstore.HeldNode) (graphstore.NodeChange, []string, error) {
	named := write.node.Kind() + " " + write.id
	var held map[string]json.RawMessage
	if err := json.Unmarshal(node.Attributes, &held); err != nil {
		return graphstore.NodeChange{}, nil, fmt.Errorf("decode the attributes of %s: %w", named, err)
	}
	if !node.Made {
		issue, err := heldString(held, AttributeIssue)
		if err != nil {
			return graphstore.NodeChange{}, nil, fmt.Errorf("decode the issue of %s: %w", named, err)
		}
		if issue != write.issue {
			return graphstore.NodeChange{}, nil, &nodeOfAnotherIssue{issue: issue}
		}
		if write.ownOnly && !node.MadeBy.SameAs(write.actor) {
			return graphstore.NodeChange{}, nil, errOtherMaker
		}
	}
	if write.check != nil {
		if err := write.check(held); err != nil {
			return graphstore.NodeChange{}, nil, err
		}
	}
	var replaced []string
	if write.replaces != nil {
		var err error
		if replaced, err = write.replaces(held); err != nil {
			return graphstore.NodeChange{}, nil, err
		}
	}

	setting := map[string]json.RawMessage{}
	var set []string
	var facts []graphstore.Tuple
	for _, attribute := range write.stated {
		if _, holds := held[attribute.name]; holds && !slices.Contains(replaced, attribute.name) {
			continue
		}
		if write.sets != nil && !write.sets(held, attribute.name) {
			continue
		}
		setting[attribute.name] = attribute.value
		set = append(set, attribute.name)
		facts = append(facts, write.fact(graphstore.Tuple{Attribute: attribute.name, ToKind: KindValue, ToID: attribute.text}))
	}
	if len(set) == 0 {
		return graphstore.NodeChange{}, nil, nil
	}
	if node.Made {
		facts = append(facts, write.fact(graphstore.Tuple{Kind: graphstore.LinkPartOf, ToKind: KindIssue, ToID: write.issue}))
	}
	if report, err := heldString(setting, AttributeReport); err != nil {
		return graphstore.NodeChange{}, nil, fmt.Errorf("decode the report of %s: %w", named, err)
	} else if report != "" && write.node == graphstore.TypeStep {
		facts = append(facts, write.fact(graphstore.Tuple{Kind: graphstore.LinkReports, ToKind: KindHandoff, ToID: report}))
	}
	attributes, err := json.Marshal(setting)
	if err != nil {
		return graphstore.NodeChange{}, nil, fmt.Errorf("encode the attributes of %s: %w", named, err)
	}
	return graphstore.NodeChange{Attributes: attributes, Tuples: facts}, set, nil
}

// fact is stated as a fact of the write's node: every one of a write has one writer, one moment and no event.
func (write nodeWrite) fact(stated graphstore.Tuple) graphstore.Tuple {
	stated.FromKind, stated.FromID = write.node.Kind(), write.id
	stated.At, stated.Who, stated.SourceEvent, stated.Asserted = write.at, write.actor, NoEvent, true
	return stated
}

// attribute is one field a write states: its name, the value the node row holds, and the text its
// value tuple holds.
type attribute struct {
	name  string
	value json.RawMessage
	text  string
}

func textAttribute(name, text string) attribute {
	value, _ := json.Marshal(text)
	return attribute{name, value, text}
}

func numberAttribute(name string, number int64) attribute {
	text := strconv.FormatInt(number, 10)
	return attribute{name, json.RawMessage(text), text}
}

func encodedAttribute(name string, encoded []byte) attribute {
	return attribute{name, encoded, string(encoded)}
}

// attributes checks every field the write states against its form and answers the write's id in
// its canonical spelling with the fields it states, in one order whatever order they were given
// in. A text field that is empty states nothing; a ReturnedTo of 0 is place 0 and states it; a
// rating and its reason are stated together, of a retro, or neither is; an experiment and its
// variant are stated together, or neither is, and so are a pull request's repository and number.
// An empty list of answers states a run whose agent made no call.
func (write StepWrite) attributes() (string, []attribute, error) {
	parsed, err := uuid.Parse(write.ID)
	if err != nil {
		return "", nil, refusal(ErrStepInput, "id %q is not a uuid: a step record's id is the uuid the daemon derives for the run", write.ID)
	}
	id := parsed.String()
	if strings.TrimSpace(write.Issue) == "" {
		return "", nil, refusal(ErrStepInput, "issue is required: the key of the issue step %s is part of", id)
	}
	stated := []attribute{textAttribute(AttributeIssue, write.Issue)}
	text := func(name string, value *string) string {
		if value == nil || *value == "" {
			return ""
		}
		stated = append(stated, textAttribute(name, *value))
		return *value
	}
	number := func(name string, value int64) {
		stated = append(stated, numberAttribute(name, value))
	}
	moment := func(name string, value *time.Time) error {
		if value == nil {
			return nil
		}
		utc := value.UTC()
		if year := utc.Year(); year < 0 || year > 9999 {
			return refusal(ErrStepInput, "%s cannot be represented in UTC: its year must be between 0 and 9999", name)
		}
		formatted := utc.Format(time.RFC3339Nano)
		stated = append(stated, textAttribute(name, formatted))
		return nil
	}

	text(AttributeProject, write.Project)
	if write.Generation != nil {
		if *write.Generation < 1 {
			return "", nil, refusal(ErrStepInput, "generation %d is no run of an issue: an issue's generation counts from 1", *write.Generation)
		}
		number(AttributeGeneration, *write.Generation)
	}
	if task := text(AttributeTask, write.Task); task != "" && !taskForm.MatchString(task) {
		return "", nil, refusal(ErrStepInput, "task %q is not a task id: %s", task, taskRule)
	}
	kind := text(AttributeKind, write.Kind)
	if kind != "" && !slices.Contains(stepKinds, kind) {
		return "", nil, refusal(ErrStepInput, "kind %q is not a kind of step: one of %s", kind, strings.Join(stepKinds, ", "))
	}
	if write.Place != nil {
		place := *write.Place
		switch {
		case place < 0:
			return "", nil, refusal(ErrStepInput, "step %d is no place: a step's place is 0 or more", place)
		case kind != "" && !contracts.StepPlaceHolds(kind, place):
			if kind == StepKindStep {
				return "", nil, refusal(ErrStepInput, "step %d is no place of a step of kind step: a plan's steps count from 1", place)
			}
			return "", nil, refusal(ErrStepInput, "step %d is no place of a %s: no plan names it, so its step is 0", place, kind)
		}
		number(AttributeStep, int64(place))
	}
	if role := text(AttributeRole, write.Role); role != "" && !roleForm.MatchString(role) {
		return "", nil, refusal(ErrStepInput, "role %q is not a role: %s", role, roleRule)
	}
	typ := text(AttributeType, write.Type)
	if typ != "" && !roleForm.MatchString(typ) {
		return "", nil, refusal(ErrStepInput, "type %q is not a type of work: %s, or empty", typ, roleRule)
	}
	if err := typeOfKind(kind, typ); err != nil {
		return "", nil, err
	}
	for _, field := range []struct {
		name  string
		value *string
	}{{AttributeAgent, write.Agent}, {AttributeSession, write.Session}, {AttributeModel, write.Model}, {AttributeSetModel, write.SetModel}, {AttributeProfile, write.Profile}} {
		if value := text(field.name, field.value); value != "" && !contracts.StepAgentTextHolds(value) {
			return "", nil, refusal(ErrStepInput, "%s %q is not an agent's text: %s", field.name, value, contracts.StepAgentTextRule)
		}
	}
	if write.Answers != nil {
		answers, err := answersAttribute(*write.Answers)
		if err != nil {
			return "", nil, err
		}
		stated = append(stated, answers)
	}
	if write.StartOrdinal != nil {
		if *write.StartOrdinal < 1 {
			return "", nil, refusal(ErrStepInput, "start_ordinal counts from 1")
		}
		number(AttributeStartOrdinal, *write.StartOrdinal)
	}
	if err := moment(AttributeStartedAt, write.StartedAt); err != nil {
		return "", nil, err
	}

	result := text(AttributeResult, write.Result)
	if result != "" && !slices.Contains(stepResults, result) {
		return "", nil, refusal(ErrStepInput, "result %q is not a result: one of %s", result, strings.Join(stepResults, ", "))
	}
	if (result != "") != (write.EndedAt != nil) {
		if result == "" {
			return "", nil, refusal(ErrStepInput, "ended_at is written with the result of the run it ends, and this write names none")
		}
		return "", nil, refusal(ErrStepInput, "result %s is written with ended_at, the moment the run ended, and this write names none", result)
	}
	if err := moment(AttributeEndedAt, write.EndedAt); err != nil {
		return "", nil, err
	}
	if write.ReturnedTo != nil {
		returned := *write.ReturnedTo
		if returned < 0 {
			return "", nil, refusal(ErrStepInput, "returned_to %d is no place of a step", returned)
		}
		if result != ResultFailed && result != ResultStopped {
			return "", nil, refusal(ErrStepInput, "returned_to names the step a run returned its task to, which only a run that ended %s or %s does, and this write's result is %q", ResultFailed, ResultStopped, result)
		}
		number(AttributeReturnedTo, int64(returned))
	}
	if write.Report != nil && *write.Report != "" {
		report, err := uuid.Parse(*write.Report)
		if err != nil {
			return "", nil, refusal(ErrStepInput, "report %q is not a uuid: it is the id of the handoff the ending role's completion named", *write.Report)
		}
		canonical := report.String()
		stated = append(stated, textAttribute(AttributeReport, canonical))
	}
	for _, field := range []struct {
		name  string
		value *string
	}{{AttributeStartCommit, write.StartCommit}, {AttributeEndCommit, write.EndCommit}} {
		if commit := text(field.name, field.value); commit != "" && !commitid.Valid(commit) {
			return "", nil, refusal(ErrStepInput, "%s %q is not a commit: %s", field.name, commit, commitRule)
		}
	}
	if check := text(AttributeFixCheck, write.FixCheck); check != "" {
		if err := fixCheckForm(check); err != nil {
			return "", nil, err
		}
		if err := fixCheckOfKind(id, kind); err != nil {
			return "", nil, err
		}
	}
	rated, err := write.rating(id, kind)
	if err != nil {
		return "", nil, err
	}
	drawn, err := write.experiment()
	if err != nil {
		return "", nil, err
	}
	if err := write.PullRequest.validate(ErrStepInput); err != nil {
		return "", nil, err
	}
	return id, slices.Concat(stated, rated, drawn, write.PullRequest.attributes()), nil
}

// answersAttribute checks the models that answered a run's agent against the rules of a step
// record's answers (contracts.CheckStepAnswers), and answers the attribute that holds them, in the
// order the write gives them. A record names at most contracts.StepAnswersMax models, each in the
// form of an agent's text, each once and with 1 call or more. Its value tuple holds the list as
// JSON text, an empty list as [], which is a run whose agent made no call. A fault
// contracts.CheckStepAnswers names that this Dispatch does not know is refused by its number.
func answersAttribute(answers []StepAnswer) (attribute, error) {
	fault, at := contracts.CheckStepAnswers(answers, func(answer StepAnswer) (string, int64) { return answer.Model, answer.Calls })
	switch fault {
	case contracts.StepAnswersHold:
		// The answers keep every rule; their attribute follows the switch.
	case contracts.StepAnswersTooMany:
		return attribute{}, refusal(ErrStepInput, "%s holds %d entries, more than the %d a step record holds",
			AttributeAnswers, len(answers), contracts.StepAnswersMax)
	case contracts.StepAnswerModelForm:
		return attribute{}, refusal(ErrStepInput, "%s entry %d names %q, which is not an agent's text: %s",
			AttributeAnswers, at+1, answers[at].Model, contracts.StepAgentTextRule)
	case contracts.StepAnswerNoCall:
		return attribute{}, refusal(ErrStepInput, "%s entry %d (%s) has %d calls: a model that answered has 1 or more",
			AttributeAnswers, at+1, answers[at].Model, answers[at].Calls)
	case contracts.StepAnswerModelTwice:
		return attribute{}, refusal(ErrStepInput, "%s names %s twice: each model is listed once with all its calls",
			AttributeAnswers, answers[at].Model)
	default:
		return attribute{}, refusal(ErrStepInput, "%s breaks rule %d of a step record's answers, which this Dispatch does not know",
			AttributeAnswers, fault)
	}
	// A pointer to a nil list states the empty list, as a pointer to an empty one does, and JSON
	// writes a nil list as null.
	if answers == nil {
		answers = []StepAnswer{}
	}
	text, err := json.Marshal(answers)
	if err != nil {
		return attribute{}, fmt.Errorf("encode the answers: %w", err)
	}
	return encodedAttribute(AttributeAnswers, text), nil
}

// rating checks the rating a write states with its reason, the rating the agent that did a retro
// gave the plan, and answers their two attributes, or none where the write states no rating. The
// rating and its reason are held to the one rule of a rating (contracts.CheckPlanRating), which
// the daemon's completion route holds a retro's completion to as well, through steprecord, so
// every rating the daemon takes is one Dispatch takes, and kind, where the write names one, is a
// retro (ratingOfKind).
func (write StepWrite) rating(id, kind string) ([]attribute, error) {
	if write.Rating == nil {
		return nil, nil
	}
	rating, reason := write.Rating.Rating, write.Rating.Reason
	switch contracts.CheckPlanRating(rating, reason) {
	case contracts.PlanRatingOffScale:
		return nil, refusal(ErrStepInput, "rating %d is no rating: a plan is rated from %d (the plan cost the work) to %d (the plan fit the work)", rating, contracts.PlanRatingLeast, contracts.PlanRatingMost)
	case contracts.PlanReasonBlank:
		return nil, refusal(ErrStepInput, "rating_reason is left out or blank: a rating carries one sentence of why")
	case contracts.PlanReasonLong:
		return nil, refusal(ErrStepInput, "rating_reason holds %d characters, more than the %d a reason holds", utf8.RuneCountInString(reason), contracts.PlanReasonMax)
	}
	if err := ratingOfKind(id, kind); err != nil {
		return nil, err
	}
	return []attribute{
		numberAttribute(AttributeRating, int64(rating)),
		textAttribute(AttributeRatingReason, reason),
	}, nil
}

// experiment checks the experiment and the variant a write states, and answers their two
// attributes, or none where the write states no experiment. Both are stated, and each is a name of
// the daemon's rule (nameForm).
func (write StepWrite) experiment() ([]attribute, error) {
	if write.Experiment == nil {
		return nil, nil
	}
	experiment, variant := write.Experiment.Experiment, write.Experiment.Variant
	if experiment == "" || variant == "" {
		return nil, refusal(ErrStepInput, "experiment and variant are stated together or not at all: a run names the experiment its issue was drawn into with the variant drawn")
	}
	if !nameForm.MatchString(experiment) {
		return nil, refusal(ErrStepInput, "experiment %q must match %s", experiment, nameForm)
	}
	if !nameForm.MatchString(variant) {
		return nil, refusal(ErrStepInput, "variant %q must match %s", variant, nameForm)
	}
	return []attribute{
		textAttribute(AttributeExperiment, experiment),
		textAttribute(AttributeVariant, variant),
	}, nil
}

func (pull *StepPullRequest) validate(sentinel error) error {
	if pull == nil {
		return nil
	}
	if pull.Number < 0 {
		return refusal(sentinel, "pull_request %d is no pull request: a pull request's number counts from 1", pull.Number)
	}
	if pull.Repo == "" || pull.Number == 0 {
		return refusal(sentinel, "repo and pull_request are stated together or not at all: a pull request is named by its repository with its number")
	}
	if _, _, err := refs.SplitGitHubRepo(pull.Repo); err != nil {
		return refusal(sentinel, "repo %q is no repository of the pull request: %v", pull.Repo, err)
	}
	return nil
}

func (pull *StepPullRequest) attributes() []attribute {
	if pull == nil {
		return nil
	}
	return []attribute{
		textAttribute(AttributeRepo, pull.Repo),
		numberAttribute(AttributePullRequest, int64(pull.Number)),
	}
}

// missingIdentity names each field of a step's identity the write does not state, in the order the
// refusal names them: a write that states them all can make the node.
func (write StepWrite) missingIdentity() []string {
	var missing []string
	if write.Task == nil || *write.Task == "" {
		missing = append(missing, AttributeTask)
	}
	if write.Kind == nil || *write.Kind == "" {
		missing = append(missing, AttributeKind)
	}
	if write.Place == nil {
		missing = append(missing, AttributeStep)
	}
	if write.Role == nil || *write.Role == "" {
		missing = append(missing, AttributeRole)
	}
	if write.Generation == nil {
		missing = append(missing, AttributeGeneration)
	}
	return missing
}

// typeOfKind refuses a type for a run of kind retro or merge: no plan names either, so neither
// has a type, as neither has a place but 0.
func typeOfKind(kind, typ string) error {
	if typ != "" && kind != "" && kind != StepKindStep {
		return refusal(ErrStepInput, "type %q is no type of a %s: no plan names it, so it has none", typ, kind)
	}
	return nil
}

// ratingOfKind refuses a rating for run id of kind step or merge: a rating is the rating a retro
// gives its plan.
func ratingOfKind(id, kind string) error {
	if kind != "" && kind != StepKindRetro {
		return refusal(ErrStepInput, "rating is the rating a retro gives its plan, and step %s is a run of kind %s", id, kind)
	}
	return nil
}

// fixCheckOfKind refuses a fix_check for run id of kind retro or merge: a fix is a run of a step
// of the plan that fixes a CI check failed at its task's head.
func fixCheckOfKind(id, kind string) error {
	if kind != "" && kind != StepKindStep {
		return refusal(ErrStepInput, "fix_check names the CI check a fix fixes, and a fix is a run of kind %s, where step %s is a run of kind %s", StepKindStep, id, kind)
	}
	return nil
}

// fixCheckForm refuses a fix_check that is no block id: the check is a block of the issue's
// Verification document, and a block id is any text a row can store (pmdoc's storedBlockID), so
// any but one holding U+0000, which PostgreSQL's text cannot hold (dispatchtext.Storable).
func fixCheckForm(check string) error {
	if !dispatchtext.Storable(check) {
		return refusal(ErrStepInput, "fix_check %q is not a block id: a block id holds no U+0000 and is UTF-8", check)
	}
	return nil
}

// refusal is a write refused as sentinel, its text the rule format and args state.
func refusal(sentinel error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, args...))
}

// unmadeError is the refusal of a write that finds no node of its id and names no identity to
// make one: the input error it holds, whose text it answers, and ErrStepUnmade besides.
type unmadeError struct{ error }

func (e unmadeError) Unwrap() []error { return []error{e.error, ErrStepUnmade} }

// heldString is the text attribute name of a node's held attributes, "" where the node holds none.
func heldString(held map[string]json.RawMessage, name string) (string, error) {
	var text string
	if raw, holds := held[name]; holds {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
	}
	return text, nil
}

// stepFrom reads one node row's attributes as the step they hold, and madeBy, the row's made_by,
// as the actor that made it.
func stepFrom(id string, attributes, madeBy []byte, madeAt time.Time) (Step, error) {
	var maker model.Actor
	if err := json.Unmarshal(madeBy, &maker); err != nil {
		return Step{}, fmt.Errorf("decode the maker of step %s: %w", id, err)
	}
	return stepMadeBy(id, attributes, maker, madeAt)
}

// stepMadeBy reads one node row's attributes as the step they hold, which maker made. A rating of 0 is a run that holds none, since a write sets a rating
// and its reason together or neither, an experiment of "" is a run that holds none, since a write
// sets an experiment and its variant together or neither, and a repo of "" is a run that holds no
// pull request, for the same reason.
func stepMadeBy(id string, attributes []byte, maker model.Actor, madeAt time.Time) (Step, error) {
	var held graphstore.StepAttributes
	if err := json.Unmarshal(attributes, &held); err != nil {
		return Step{}, fmt.Errorf("decode the attributes of step %s: %w", id, err)
	}
	step := Step{
		ID: id, Issue: held.Issue, Project: held.Project, Task: held.Task, Kind: held.Kind,
		Role: held.Role, Type: held.Type, Agent: held.Agent, Session: held.Session, Model: held.Model,
		SetModel: held.SetModel, Profile: held.Profile, Answers: held.Answers, Result: held.Result, Report: held.Report,
		Generation: held.Generation, Place: held.Step, ReturnedTo: held.ReturnedTo,
		StartedAt: held.StartedAt, StartOrdinal: held.StartOrdinal, EndedAt: held.EndedAt, MadeAt: madeAt,
		StartCommit: held.StartCommit, EndCommit: held.EndCommit, FixCheck: held.FixCheck, MadeBy: maker,
	}
	if held.Rating != 0 {
		step.Rating = &StepRating{Rating: held.Rating, Reason: held.RatingReason}
	}
	if held.Experiment != "" {
		step.Experiment = &StepExperiment{Experiment: held.Experiment, Variant: held.Variant}
	}
	if held.Repo != "" {
		step.PullRequest = &StepPullRequest{Repo: held.Repo, Number: held.PullRequest}
	}
	return step, nil
}
