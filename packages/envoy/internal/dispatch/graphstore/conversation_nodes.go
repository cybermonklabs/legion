package graphstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	KindRequirement   = "requirement"
	KindCheck         = "check"
	CriterionSupertag = "criterion"
	TupleOfIssue      = "of_issue"
	TupleServes       = "serves"
	AttributeRank     = "rank"
)

type NodeKey struct{ Kind, ID string }

type SourcePlacement struct {
	Issue, Kind, ParentKind, ParentID string
	Serves                            []NodeKey
}

type NeedsSourceError struct {
	Accepted  []string
	criterion bool
}

func (e *NeedsSourceError) Error() string {
	if e.criterion {
		return "a criterion needs a source on its own issue: " + strings.Join(e.Accepted, "; ")
	}
	return "a requirement or check needs a source from its issue or an ancestor: " + strings.Join(e.Accepted, "; ")
}

func ConversationNeedsSource(kind string) *NeedsSourceError {
	accepted := []string{
		"an ask answered by a person", "a person's comment or message", "an agent's comment or message with a person's reply",
	}
	if kind == CriterionSupertag {
		return &NeedsSourceError{Accepted: accepted, criterion: true}
	}
	accepted = append(accepted, "a constraint visible to every reader")
	if kind == KindCheck {
		accepted = append(accepted, "a requirement this check serves")
	}
	if kind == KindRequirement {
		accepted = append(accepted, "a criterion under a qualifying exchange on this issue",
			"an ancestor issue's requirement or plan task this requirement serves")
	}
	return &NeedsSourceError{Accepted: accepted}
}

func IsConversationNode(kind string) bool { return kind == KindRequirement || kind == KindCheck }

func isConversationWrite(node Node) bool {
	return IsConversationNode(node.Kind) || node.Kind == blockKind && node.Supertag == CriterionSupertag
}

func criterionAddress(kind, id string) bool {
	if kind != blockKind {
		return false
	}
	issue, block, found := strings.Cut(id, "/tree#")
	return found && issue != "" && len(block) == 36 && uuid.Validate(block) == nil
}

func MaySettleConversationNode(proving model.Actor) bool {
	return proving.Credential.Holds(model.ScopeApprove)
}

func PersonOwnsCriterion(actor model.Actor) bool {
	return actor.Kind == "user" && actor.ID != "" &&
		(actor.Act == nil || actor.Act.Session == "" && actor.Act.Agent == "")
}

var ErrConversationState = errors.New("a requirement or check must keep its proposal until a credential with approve settles it")
var ErrConversationFields = errors.New("a new conversation node needs nonempty text and rank")
var ErrConversationControl = errors.New("a before_merge check needs negative_control")

func MayDeleteConversationNode(actor model.Actor, author model.Actor, state string) bool {
	if actor.Credential.IsPerson() {
		return true
	}
	if state != StateProposed {
		return false
	}
	if credential := actor.Credential; credential != nil && credential.TokenID != "" && credential.Session == "" {
		return author.Act != nil && author.Act.TokenID == credential.TokenID
	}
	if !actor.Proven || !author.SameCredential(actor) {
		return false
	}
	if actor.Kind == "user" {
		// A person's pod records the person and the broker-verified session separately.
		return actor.Act != nil && author.Act != nil && actor.Act.SessionProven &&
			author.Act.SessionProven && actor.Act.Session != "" && actor.Act.Session == author.Act.Session
	}
	return actor.Kind == KindSession
}

func StartState(proving model.Actor) string {
	if MaySettleConversationNode(proving) {
		return StateSettled
	}
	return StateProposed
}

func CheckSource(ctx context.Context, q store.Queryer, placement SourcePlacement) error {
	statement, args, err := sourceCheck(placement)
	if err != nil {
		return err
	}
	return readSourceCheck(q.QueryRow(ctx, statement, args...), placement.Kind)
}

func readSourceCheck(row pgx.Row, kind string) error {
	var allowed bool
	if err := row.Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ConversationNeedsSource(kind)
	}
	return nil
}

// CheckConversationTargetVisibility refuses before an operation may use a source the caller cannot read.
// The common writer separately checks whether the source is eligible for the issue.
func CheckConversationTargetVisibility(ctx context.Context, q store.Queryer, actor model.Actor, kind string, targets []NodeKey) error {
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		return err
	}
	kinds, ids := make([]string, len(targets)), make([]string, len(targets))
	for index, target := range targets {
		kinds[index], ids[index] = target.Kind, target.ID
	}
	statement := `with viewer as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
	select not exists (
		select 1 from unnest($1::text[], $2::text[]) as target(kind,id)
		where not exists (
			select 1 from issues source_issue where source_issue.key=case when target.kind='block'
				then coalesce((` + criterionSourceOwner(`target.id`) + `), (` + planTaskSourceOwner(`target.id`) + `))
				else ` + sourceOwnerSQL(`target.kind`, `target.id`) + ` end
			and ` + access.ProjectClause("source_issue.project_key", "(select arg from viewer)") + `
		)
	)`
	return readSourceCheck(q.QueryRow(ctx, statement, kinds, ids, credential), kind)
}

func sourceCheck(p SourcePlacement) (string, []any, error) {
	kinds := make([]string, len(p.Serves))
	ids := make([]string, len(p.Serves))
	for i, served := range p.Serves {
		kinds[i], ids[i] = served.Kind, served.ID
	}
	return `with recursive proposed(kind, issue, parent_kind, parent_id, valid, changed, project_key) as (
		values ($1::text, $2::text, $3::text, $4::text, true, true, ''::text)
	), serving as (select * from unnest($5::text[], $6::text[]) as held(kind,id)),` +
		sourceValidationSQL(), []any{p.Kind, p.Issue, p.ParentKind, p.ParentID, kinds, ids}, nil
}

func sourceValidationSQL() string {
	return `lineage as (
		select own.key, own.parent_key, own.project_key, true as self from issues own
		join proposed on own.key=proposed.issue
		union
		select ancestor.key, ancestor.parent_key, ancestor.project_key, false from issues ancestor
		join lineage child on ancestor.key=child.parent_key
	), readable as (
		select lineage.key,lineage.self,lineage.project_key from lineage join projects on projects.key=lineage.project_key
		where projects.visibility='public' or lineage.project_key=(select project_key from lineage where self)
	)
	select coalesce(proposed.valid
		and (proposed.project_key='' or proposed.project_key=(select project_key from lineage where self))
		and (not proposed.changed or (
		(proposed.kind <> 'check' or exists(select 1 from serving))
		and case when proposed.kind='criterion' then
			proposed.issue=(case proposed.parent_kind ` + exchangeSourceCasesSQL(`proposed.parent_id`) + ` end)
		else (
			(proposed.kind='requirement' and proposed.parent_kind='block'
			 and proposed.issue=(` + criterionSourceOwner(`proposed.parent_id`) + `))
			or (
				exists(select 1 from readable where readable.key=` + sourceOwnerSQL(`proposed.parent_kind`, `proposed.parent_id`) + `
					and (proposed.parent_kind<>'constraint' or readable.project_key=(select project_key from lineage where self))
					and not (proposed.kind='requirement' and proposed.parent_kind in ('requirement','block') and readable.self))
				and (proposed.parent_kind not in ('requirement','block')
					or exists(select 1 from serving where kind=proposed.parent_kind and id=proposed.parent_id))
			)
		) end
		and not exists (
			select 1 from serving where (kind <> 'requirement' and (proposed.kind <> 'requirement' or kind <> 'block'))
				or not exists(select 1 from readable where readable.key=` + servedOwnerSQL(`serving.kind`, `serving.id`) + `)
		)
	)), false) from proposed`
}

func servedOwnerSQL(kind, id string) string {
	return `(case ` + kind + ` when 'requirement' then (` + requirementSourceOwner(id) + `)
		when 'block' then (` + planTaskSourceOwner(id) + `) end)`
}

func sourceOwnerSQL(kind, id string) string {
	return `(case ` + kind + exchangeSourceCasesSQL(id) + `
		when 'constraint' then (select parent.to_id from graph_nodes source cross join lateral (
			` + currentRelationshipSQL(`source.kind`, `source.id`, TuplePartOf, KindIssue) + `
		) parent where source.kind='constraint' and source.id=` + id + ` and source.state<>'gone'
			and source.visibility='project' and cardinality(coalesce(source.parties,'{}'))=0)
		when 'requirement' then (` + requirementSourceOwner(id) + `)
		when 'block' then (` + planTaskSourceOwner(id) + `)
	end)`
}

func exchangeSourceCasesSQL(id string) string {
	uuidID := `(case when pg_input_is_valid(` + id + `, 'uuid') then (` + id + `)::uuid end)`
	return `
		when 'ask' then (select issue_key from asks where id=` + uuidID + ` and state<>'retracted'
			and nullif(answer->>'user','') is not null
			and answer->'act'->>'session' is null and answer->'act'->>'agent' is null)
		when 'comment' then (` + postSourceOwner(`comments`, KindComment, `coalesce(reply.answers,reply.reply_to)`, uuidID) + `)
		when 'message' then (` + postSourceOwner(`messages`, KindMessage, `reply.in_reply_to`, uuidID) + `)`
}

func ExchangeOnIssue(ctx context.Context, q store.Queryer, issue, kind, id string) (bool, error) {
	var eligible bool
	err := q.QueryRow(ctx, `select coalesce($1::text = (case $2::text `+
		exchangeSourceCasesSQL(`$3::text`)+` end),false)`, issue, kind, id).Scan(&eligible)
	return eligible, err
}

func criterionSourceOwner(id string) string {
	return `select i.key from graph_nodes c
		cross join lateral (
			select max(held.to_id) as to_id from (` + currentRelationshipSQL(`c.kind`, `c.id`, TupleOfIssue, KindIssue) + `) held
			having count(*)=1
		) owner
		join issues i on i.key=owner.to_id and i.project_key=c.project_key
		cross join lateral (
			select max(held.to_kind) as kind,max(held.to_id) as id from (` + CurrentTupleRead(`t.to_kind,t.to_id`,
		`t.to_kind,t.to_id,t.asserted`, `t.from_kind=c.kind and t.from_id=c.id and t.kind='part_of'`) + `) held
			where held.asserted having count(*)=1
		) exchange
		where c.kind='block' and c.id=` + id + ` and c.supertag='` + CriterionSupertag + `'
			and split_part(c.id,'#',1)=i.key||'/tree'
			and c.state='live' and c.visibility='project' and cardinality(coalesce(c.parties,'{}'))=0
			and c.made_by->>'kind'='user' and nullif(c.made_by->>'id','') is not null
			and c.made_by->'act'->>'session' is null and c.made_by->'act'->>'agent' is null
			and i.key=(case exchange.kind ` + exchangeSourceCasesSQL(`exchange.id`) + ` end)`
}

func requirementSourceOwner(id string) string {
	return `select owner.to_id from graph_nodes held cross join lateral (
		` + currentRelationshipSQL(`held.kind`, `held.id`, TupleOfIssue, KindIssue) + `
	) owner where held.kind='requirement' and held.id=` + id + ` and held.state<>'gone' and held.visibility='project'`
}

func planTaskSourceOwner(id string) string {
	return `select artifact.issue_key from document_blocks block join artifacts artifact on artifact.id=block.artifact_id
		where block.node_id=` + id + ` and block.type='plan_task' and block.position is not null
		and not exists (select 1 from artifact_retirements retired where retired.artifact_id=artifact.id)`
}

func postSourceOwner(table, kind, reply, id string) string {
	return `select parent.issue_key from ` + table + ` parent
		where parent.id=` + id + ` and parent.deleted_at is null and (
			` + personAuthoredSQL(kind, `parent.id::text`) + ` or exists (
				select 1 from ` + table + ` reply where ` + reply + `=parent.id
				and reply.issue_key=parent.issue_key and reply.deleted_at is null and ` + personAuthoredSQL(kind, `reply.id::text`) + `
			)
		)`
}

func personAuthoredSQL(kind, id string) string {
	if kind == KindMessage {
		return `exists (select 1 from graph_nodes message_author
			where message_author.kind='message' and message_author.id=` + id + `
			  and message_author.made_by->>'kind'='user' and nullif(message_author.made_by->>'id','') is not null
			  and message_author.made_by->'act'->>'session' is null
			  and message_author.made_by->'act'->>'agent' is null)`
	}
	return `exists (select 1 from (` + CurrentTupleRead(`t.to_id`, `t.asserted, t.who`,
		`t.from_kind='`+kind+`' and t.from_id=`+id+` and t.kind='authored_by' and t.to_kind='person'`) + `) author
		where author.asserted and author.who->'act'->>'session' is null and author.who->'act'->>'agent' is null)`
}

func currentRelationshipSQL(kind, id, relation, toKind string) string {
	return `select held.to_id from (` + CurrentTupleRead(`t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind=`+kind+` and t.from_id=`+id+` and t.kind='`+relation+`' and t.to_kind='`+toKind+`'`) + `) held where held.asserted`
}

func ConversationSourcePresent(ctx context.Context, q store.Queryer, kind, id string) (bool, error) {
	parent := NodeKey{Kind: kind, ID: id}
	present, err := ConversationSourcesPresent(ctx, q, []NodeKey{parent})
	return present[parent], err
}

func ConversationSourcesPresent(ctx context.Context, q store.Queryer, parents []NodeKey) (map[NodeKey]bool, error) {
	present := make(map[NodeKey]bool, len(parents))
	if len(parents) == 0 {
		return present, nil
	}
	kinds, ids := make([]string, len(parents)), make([]string, len(parents))
	for index, parent := range parents {
		kinds[index], ids[index] = parent.Kind, parent.ID
	}
	rows, err := q.Query(ctx, `
		select parent.kind,parent.id from unnest($1::text[],$2::text[]) parent(kind,id)
		cross join lateral (select case when pg_input_is_valid(parent.id, 'uuid') then parent.id::uuid end as id) as parsed
		where case parent.kind
			when 'comment' then exists(select 1 from comments where id=parsed.id and deleted_at is null)
			when 'message' then exists(select 1 from messages where id=parsed.id and deleted_at is null)
			when 'ask' then exists(select 1 from asks where id=parsed.id and state<>'retracted')
			when 'block' then exists(`+planTaskSourceOwner(`parent.id`)+`) or exists(
				select 1 from graph_nodes where kind='block' and id=parent.id and supertag='criterion' and state<>'gone'
			)
			else exists(select 1 from graph_nodes where id=parent.id and kind=parent.kind and state<>'gone')
		end`, kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var parent NodeKey
		if err := rows.Scan(&parent.Kind, &parent.ID); err != nil {
			return nil, err
		}
		present[parent] = true
	}
	return present, rows.Err()
}

type conversationChange struct {
	node            NodeKey
	sourceKind      string
	owner           string
	parent, removed NodeKey
	serves          []Tuple
	state           string
	restates        bool
	project         string
	writer          model.Actor
	needsReopening  bool
	fields          map[string]string
	invalid         bool
}

func queueConversationSources(b *store.WriteBatch, nodes []Node, tuples []Tuple) {
	changes := make(map[NodeKey]*conversationChange)
	subject := func(kind, id string) *conversationChange {
		key := NodeKey{Kind: kind, ID: id}
		if changes[key] == nil {
			changes[key] = &conversationChange{node: key, sourceKind: kind}
		}
		return changes[key]
	}
	for _, node := range nodes {
		if isConversationWrite(node) {
			change := subject(node.Kind, node.ID)
			if node.Kind == blockKind {
				if !criterionAddress(node.Kind, node.ID) {
					change.invalid = true
				}
				change.sourceKind = CriterionSupertag
			}
			change.state, change.writer = node.State, node.MadeBy
			change.restates = node.Restates
			change.project = node.Project
			if node.Project == "" {
				change.invalid = true
			}
		}
	}
	for _, tuple := range tuples {
		change := changes[NodeKey{Kind: tuple.FromKind, ID: tuple.FromID}]
		if change == nil {
			if criterionAddress(tuple.FromKind, tuple.FromID) {
				queueRefusal(b, ErrConversationState)
				return
			}
			if !IsConversationNode(tuple.FromKind) {
				continue
			}
			change = subject(tuple.FromKind, tuple.FromID)
		}
		if tuple.Kind == AttributeState {
			queueRefusal(b, ErrConversationState)
			return
		}
		if (tuple.Kind == TuplePartOf || tuple.Kind == TupleServes || tuple.ToKind == KindValue) &&
			!MaySettleConversationNode(tuple.Who) {
			change.needsReopening = true
		}
		if tuple.ToKind == KindValue {
			if change.fields == nil {
				change.fields = make(map[string]string)
			}
			value := ""
			if tuple.Asserted {
				value = tuple.ToID
			}
			change.fields[tuple.Kind] = value
		}
		target := NodeKey{Kind: tuple.ToKind, ID: tuple.ToID}
		switch tuple.Kind {
		case TupleOfIssue:
			if !tuple.Asserted || tuple.ToKind != KindIssue || change.owner != "" && change.owner != tuple.ToID {
				change.invalid = true
			}
			if change.sourceKind == CriterionSupertag && !strings.HasPrefix(tuple.FromID, tuple.ToID+"/tree#") {
				change.invalid = true
			}
			change.owner = tuple.ToID
		case TuplePartOf:
			if tuple.Asserted {
				if change.parent.ID != "" && change.parent != target {
					change.invalid = true
				}
				change.parent = target
				b.RegisterGraphNode(target.Kind, target.ID)
			} else {
				change.removed = target
				if change.parent == target {
					change.invalid = true
				}
			}
		case TupleServes:
			for _, old := range change.serves {
				if old.ToKind == tuple.ToKind && old.ToID == tuple.ToID {
					change.invalid = true
				}
			}
			change.serves = append(change.serves, tuple)
			if tuple.Asserted {
				b.RegisterGraphNode(target.Kind, target.ID)
			}
		}
	}
	keys := make([]NodeKey, 0, len(changes))
	for key := range changes {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b NodeKey) int {
		if order := cmp.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	for _, key := range keys {
		queueConversationSource(b, *changes[key])
	}
	queueSpecHeadLocks(b, keys, changes)
	var sources []NodeKey
	// A text edit can consist entirely of tuples. Checks in other issues
	// display the served requirement's words in their saved answers.
	for _, key := range keys {
		if key.Kind == KindRequirement {
			sources = append(sources, key)
		}
	}
	for _, node := range nodes {
		if node.Kind == blockKind || node.Kind == KindAsk {
			sources = append(sources, NodeKey{Kind: node.Kind, ID: node.ID})
		}
	}
	var shaped []string
	for _, tuple := range tuples {
		if tuple.Kind == "shaped" && tuple.ToKind == KindRequirement {
			shaped = append(shaped, tuple.ToID)
		}
	}
	QueueSpecSources(b, sources, shaped)
}

func queueConversationSource(b *store.WriteBatch, change conversationChange) {
	var kinds, ids []string
	var assertions []bool
	for _, tuple := range change.serves {
		kinds, ids, assertions = append(kinds, tuple.ToKind), append(ids, tuple.ToID), append(assertions, tuple.Asserted)
	}
	b.Queue("check the conversation node's source and state", `select placement.allowed, coalesce(held.state,''), held.made_by,
			`+conversationValueSQL("when")+`, `+conversationValueSQL("negative_control")+`
		from (`+conversationPlacementSQL+`) placement(allowed)
		left join graph_nodes held on held.kind=$1 and held.id=$2`,
		change.node.Kind, change.node.ID, change.owner, change.parent.Kind, change.parent.ID,
		change.removed.Kind, change.removed.ID, kinds, ids, assertions, change.invalid, change.project, change.sourceKind).QueryRow(func(row pgx.Row) error {
		var allowed bool
		var previous, when, control string
		var authorJSON []byte
		if err := row.Scan(&allowed, &previous, &authorJSON, &when, &control); err != nil {
			return err
		}
		if !allowed {
			return ConversationNeedsSource(change.sourceKind)
		}
		return change.checkValues(previous, authorJSON, when, control)
	})
	if change.node.Kind == KindCheck {
		b.Queue("schedule graph check publication", `select check_states_owe(coalesce(nullif($1,''),
			(select to_id from (`+currentRelationshipSQL(`'check'`, `$2`, TupleOfIssue, KindIssue)+`) owner)))`,
			change.owner, change.node.ID).Exec(nil)
	}
}

func conversationValueSQL(kind string) string {
	return `coalesce((select held.to_id from (` + CurrentTupleRead(`t.kind`, `t.to_id,t.asserted`,
		`t.from_kind=$1 and t.from_id=$2 and t.to_kind='value' and t.kind='`+kind+`'`) +
		`) held where held.asserted),'')`
}

func (c conversationChange) checkValues(previous string, authorJSON []byte, when, control string) error {
	if c.sourceKind == CriterionSupertag {
		if !PersonOwnsCriterion(c.writer) || len(c.serves) != 0 ||
			previous == StateGone || (c.state != StateLive && (c.state != StateGone || previous == "")) {
			return ErrConversationState
		}
		if previous == "" && (strings.TrimSpace(c.fields[AttributeText]) == "" || c.fields[AttributeRank] == "") {
			return ErrConversationFields
		}
		return nil
	}
	if (c.state != "" && c.state != StateProposed && c.state != StateSettled && c.state != StateGone) ||
		(c.state == StateSettled && !MaySettleConversationNode(c.writer)) ||
		(previous == StateSettled && c.needsReopening && (c.state != StateProposed || c.restates)) ||
		(previous == "" && c.state != StateProposed && c.state != StateSettled) ||
		(previous == StateGone && c.state != StateGone) {
		return ErrConversationState
	}
	if c.state == StateGone && previous != StateGone {
		var author model.Actor
		if err := json.Unmarshal(authorJSON, &author); err != nil {
			return err
		}
		if !MayDeleteConversationNode(c.writer, author, previous) {
			return ErrConversationState
		}
	}
	if previous == "" && (strings.TrimSpace(c.fields[AttributeText]) == "" || c.fields[AttributeRank] == "") {
		return ErrConversationFields
	}
	writeWhen, setsWhen := c.fields["when"]
	writeControl, setsControl := c.fields["negative_control"]
	if c.node.Kind == KindCheck && (previous == "" || setsWhen || setsControl) {
		if setsWhen {
			when = writeWhen
		}
		if setsControl {
			control = writeControl
		}
		if when != "" && when != "before_merge" && when != "after_merge" && when != "default_branch" {
			return ErrConversationFields
		}
		if (when == "" || when == "before_merge") && strings.TrimSpace(control) == "" {
			return ErrConversationControl
		}
	}
	return nil
}

var conversationPlacementSQL = `with recursive current as (
	` + CurrentTupleRead(`t.kind,t.to_kind,t.to_id`, `t.kind,t.to_kind,t.to_id,t.asserted`,
	`t.from_kind=$1 and t.from_id=$2 and t.kind in ('part_of','of_issue','serves')`) + `
), held_parent as (select to_kind,to_id from current where kind='part_of' and asserted),
held_issue as (select to_id from current where kind='of_issue' and to_kind='issue' and asserted),
incoming as (select * from unnest($8::text[], $9::text[], $10::boolean[]) as change(kind,id,asserted)),
serving as (
	select kind,id from incoming where asserted
	union
	select to_kind,to_id from current where kind='serves' and asserted
		and not exists(select 1 from incoming where incoming.kind=current.to_kind and incoming.id=current.to_id)
), proposed(kind,issue,parent_kind,parent_id,valid,changed,project_key) as (
	select $13::text, coalesce(nullif($3::text,''), (select max(to_id) from held_issue)),
		coalesce(nullif($4::text,''), (select max(to_kind) from held_parent)),
		coalesce(nullif($5::text,''), (select max(to_id) from held_parent)),
		not $11::boolean and
			coalesce(nullif($3::text,''), (select max(to_id) from held_issue)) is not null and
			coalesce(nullif($5::text,''), (select max(to_id) from held_parent)) is not null and
			not exists(select 1 from held_issue where $3<>'' and to_id<>$3) and
			not ($6<>'' and $4='') and not exists (
				select 1 from held_parent where $5<>'' and (to_kind,to_id)<>($4,$5) and (to_kind,to_id)<>($6,$7)
			),
		$5<>'' or exists(select 1 from incoming) or not exists(select 1 from held_issue), $12::text
),` + sourceValidationSQL()
