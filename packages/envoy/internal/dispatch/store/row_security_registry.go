package store

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

var retainedDocumentRevisionTables = []string{
	"question_document_revisions",
	"question_version_revisions",
	"question_owner_revisions",
}

func documentRevisionRemovalSource() string {
	return "exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id)"
}

func documentRevisionSources(classes RowSecurityList) {
	for _, name := range retainedDocumentRevisionTables {
		table := classes[name]
		table.Parents = append([]RowSecurityParent(nil), table.Parents...)
		for index, parent := range table.Parents {
			if parent.Table == "artifacts" && parent.On == "p.id = t.artifact_id" {
				parent.Required = "t.artifact_id is not null and not (" + documentRevisionRemovalSource() + ")"
				table.Parents[index] = parent
			}
		}
		table.Owner = "case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and " + documentRevisionRemovalSource() + " then 'deployment' end"
		table.Unfound = "only the revisions of a removed document fall to the deployment, and they hold its id and no words"
		classes[name] = table
	}
}

const documentRoomState = "doc_room_state"

var itemTables = []string{"artifact_versions", "artifacts", "asks", "comments", "definitions", "events", "graph_nodes", "issues", "messages"}

const roleHolderRevisions = "issue_role_holder_revisions"

const keptDeliveryForwards = "kept_delivery_forwards"

const keyFillTable = "dispatch.key_fill"

const keysPassed = "dispatch.keys_passed_"

const keysStrayed = "dispatch.keys_strayed_"

var lookupHints = []struct {
	on   *regexp.Regexp
	hint string
}{
	{regexp.MustCompile(`p\.kind = case t\.(\w+) when 'lens_block' then 'block' else t\.\w+ end`),
		`t.${1} <> 'value' and t.${1} = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)`},
	{regexp.MustCompile(`p\.ref_key = split_part\(t\.(\w+), '#', 1\)`),
		`split_part(t.${1}, '#', 1) collate "C" = p.ref_key and t.${1} collate "C" >= p.ref_key and t.${1} collate "C" < p.ref_key || '$$'`},
	{regexp.MustCompile(`t\.(\w+) like '(\w+)/%' and p\.id::text = split_part\(split_part\(`),
		`split_part(t.${1}, '#', 1) collate "C" >= '${2}/' || p.id::text and split_part(t.${1}, '#', 1) collate "C" < '${2}/' || p.id::text || '0'` +
			` and t.${1} collate "C" >= '${2}/' || p.id::text and t.${1} collate "C" < '${2}/' || p.id::text || '0'`},
	{regexp.MustCompile(`\(p\.ref_key = t\.(\w+) or p\.id::text = t\.\w+\)`), `t.${1} = any(array[p.ref_key, p.id::text])`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.id,`), `split_part(t.id, '#', 1) = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.owner_key,`), `t.owner_key = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = 'document_block' and p\.id::text = split_part\(t\.owner_key,`), `t.owner_key = p.id::text`},
	{regexp.MustCompile(`^p\.kind = t\.from_kind and p\.id = t\.from_id$`), `(t.to_kind <> 'value' or t.to_kind = 'value')`},
	{regexp.MustCompile(`^p\.kind = t\.to_kind and p\.id = t\.to_id$`), `t.to_kind <> 'value'`},
}

func lookupCondition(edges []RowSecurityParent) string {
	conditions := make([]string, len(edges))
	for index, edge := range edges {
		var terms []string
		if edge.Lookup != "" {
			terms = append(terms, edge.Lookup)
		}
		for _, hint := range lookupHints {
			if found := hint.on.FindStringSubmatchIndex(edge.On); found != nil {
				terms = append(terms, string(hint.on.ExpandString(nil, hint.hint, edge.On, found)))
			}
		}
		conditions[index] = strings.Join(append(terms, edge.On), " and ")
	}
	if len(conditions) == 1 {
		return conditions[0]
	}
	return "(" + strings.Join(conditions, ") or (") + ")"
}

func conjuncts(on string) []string {
	unquoted := sqlString.ReplaceAllStringFunc(on, func(literal string) string { return strings.Repeat("_", len(literal)) })
	var terms []string
	start, depth := 0, 0
	for _, at := range conditionWord.FindAllStringIndex(unquoted, -1) {
		switch unquoted[at[0]:at[1]] {
		case "(", "case":
			depth++
		case ")", "end":
			depth--
		case "and":
			if depth == 0 {
				terms = append(terms, strings.TrimSpace(on[start:at[0]]))
				start = at[1]
			}
		default:
			if depth == 0 {
				return []string{on}
			}
		}
	}
	return append(terms, strings.TrimSpace(on[start:]))
}

func joinedColumns(on, row string) []string {
	var pairs []string
	for _, term := range conjuncts(on) {
		sides := columnsEqual.FindStringSubmatch(term)
		switch {
		case sides == nil || sides[1] == sides[3]:
			return nil
		case sides[1] == row:
			pairs = append(pairs, sides[2]+" "+sides[4])
		default:
			pairs = append(pairs, sides[4]+" "+sides[2])
		}
	}
	slices.Sort(pairs)
	return slices.Compact(pairs)
}

type propagationStep struct {
	table, on string
	edges     []RowSecurityParent
	above     bool
	inserted  string
}

func (l RowSecurityList) passesTo(parent, child string) []RowSecurityParent {
	current, found := l[child]
	if found && !slices.ContainsFunc(slices.Concat(current.Parents, current.Targets), func(edge RowSecurityParent) bool { return !edge.Copy }) {
		return nil
	}
	return l.liveEdges(parent, child)
}

func (l RowSecurityList) propagationSteps(parent string, installed []string) []propagationStep {
	var changes []RowSecurityParent
	if slices.Contains(installed, parent) {
		changes = slices.DeleteFunc(slices.Clone(l[parent].Changes), func(changed RowSecurityParent) bool { return !l[changed.Table].installed() })
	}
	var steps []propagationStep
	for _, child := range slices.Sorted(maps.Keys(l)) {
		if !slices.Contains(installed, child) {
			continue
		}
		edges := slices.DeleteFunc(l.passesTo(parent, child), func(edge RowSecurityParent) bool {
			joined := joinedColumns(edge.On, "t")
			return len(joined) != 0 && slices.ContainsFunc(changes, func(changed RowSecurityParent) bool {
				return changed.Table == child && slices.Equal(joined, joinedColumns(changed.On, "p"))
			})
		})
		if len(edges) == 0 {
			continue
		}
		step := propagationStep{table: child, on: lookupCondition(edges), edges: edges}
		if late := slices.DeleteFunc(slices.Clone(edges), func(edge RowSecurityParent) bool {
			return !edge.Late && parent != "agent_sessions"
		}); len(late) != 0 {
			for index, edge := range late {
				if edge.LateWhen != "" {
					late[index].On += " and " + edge.LateWhen
				}
			}
			step.inserted = lookupCondition(late)
		}
		steps = append(steps, step)
	}
	for _, changed := range changes {
		step := propagationStep{table: changed.Table, on: changed.On, edges: from{changed}, above: true}
		if l[parent].passesAtInsert(changed) {
			step.inserted = changed.On
		}
		steps = append(steps, step)
	}
	slices.SortStableFunc(steps, func(a, b propagationStep) int { return cmp.Compare(l[a.table].place(), l[b.table].place()) })
	return steps
}

func (t RowSecurityTable) passesAtInsert(changed RowSecurityParent) bool {
	return changed.Late || !t.NarrowInsert
}

func (t RowSecurityTable) place() int { return cmp.Or(t.LockOrder, math.MaxInt) }

var conditionWord = regexp.MustCompile(`[()]|\b(?:case|end|and|or|between)\b`)

var columnsEqual = regexp.MustCompile(`^([pt])\.(\w+) = ([pt])\.(\w+)$`)

func (t RowSecurityTable) passesKeys() bool {
	return t.Keyed() && (!t.Unkeyed || t.TargetOnly) && !t.View && t.PartitionOf == "" && len(t.CustomKeyColumns) == 0
}

func (l RowSecurityList) liveEdges(parent, child string) []RowSecurityParent {
	above, below := l[parent], l[child]
	if !above.passesKeys() || !below.Keyed() || below.View || below.PartitionOf != "" || len(below.CustomKeyColumns) != 0 {
		return nil
	}
	var edges []RowSecurityParent
	for _, edge := range below.edges() {
		if edge.Table != parent || edge.Copy || above.FixedKeys != "" && !edge.Late || above.TargetOnly && !edge.Second ||
			slices.ContainsFunc(edges, func(held RowSecurityParent) bool { return held.On == edge.On }) {
			continue
		}
		edges = append(edges, edge)
	}
	return edges
}

// RowSecurityColumn is one stored protection column and its PostgreSQL type.
type RowSecurityColumn struct {
	Name string
	Type string
}

// RowSecurityColumns describes the stored protection columns from the canonical inventory.
func RowSecurityColumns(classes RowSecurityList, name string) []RowSecurityColumn {
	table := classes[name]
	if len(table.CustomKeyColumns) != 0 {
		return slices.Clone(table.CustomKeyColumns)
	}
	columns := classes.KeyColumns(name)
	result := make([]RowSecurityColumn, len(columns))
	for i, name := range columns {
		kind := "text"
		if name == table.PartiesColumn() || name == "target_project_keys" || name == "target_parties" {
			kind = "text[]"
		}
		if name == "target_owner_required" || name == "source_rule_required" || name == "words_unread" {
			kind = "boolean"
		}
		result[i] = RowSecurityColumn{Name: name, Type: kind}
	}
	return result
}

func (l RowSecurityList) unfilledRow(name, row string) string {
	unfilled := l.unfilledKeys(name, row)
	switch table := l[name]; {
	case table.SourceRuleFor != "":
		unfilled = "(" + unfilled + ") or " + l.lacksSourceRule(name, func(column string) string { return row + "." + column })
	case table.SourceRule:
		unfilled = "(" + unfilled + ") or " + row + ".source_rule_required is null or " + row + ".words_unread is null"
	}
	return unfilled
}

func (l RowSecurityList) unfilledKeys(name, row string) string {
	table := l[name]
	if table.TargetOnly {
		return row + "." + table.TargetColumn() + " is null"
	}
	unfilled := row + "." + table.KeyColumn() + " is null"
	if l.HoldsOwner(name) {
		unfilled += " and " + row + "." + table.OwnerColumn() + " is null"
	}
	if table.HasTargets() {
		unfilled = "(" + unfilled + ") or " + row + "." + table.TargetColumn() + " is null"
	}
	return unfilled
}

var namedParentID = regexp.MustCompile(`\bp\.id = (\(t\.[a-z_]+ ->> '(?:[^']|'')+'\)|t\.[a-z_]+)(?:$|[[:space:]]+and\b|[[:space:]]+or\b)`)

func namedSession(edge RowSecurityParent) (named, session string, err error) {
	match := namedParentID.FindStringSubmatchIndex(edge.On)
	if match == nil {
		return "", "", fmt.Errorf("row security: the edge to %s on %q does not say which session it names", edge.Table, edge.On)
	}
	session = edge.On[match[2]:match[3]]
	named = edge.On[:match[0]] + session + " is not null" + edge.On[match[3]:]
	named = strings.ReplaceAll(named, "p.kind = ", "'session' = ")
	if left, err := columnsRead(named, "p"); err != nil || len(left) != 0 {
		return "", "", fmt.Errorf("row security: the edge to %s on %q names a session through %v (%v)", edge.Table, edge.On, left, err)
	}
	return named, session, nil
}

var markerVariables = map[string]string{NobodyTarget: "marked_nobody", EveryProjectTarget: "marked_every_project"}

type stampFactKind uint8

const (
	stampHome stampFactKind = iota
	stampProjects
	stampPeople
	stampParties
	stampExists
)

const viewerAbsent = "nullif(current_setting('dispatch.viewer_open', true), '') is null"

var writerColumns = []RowSecurityColumn{
	{"writer_project", "text"}, {"writer_person", "text"}, {"writer_recorded", "boolean"}, {"writer_decides", "boolean"},
	{"writer_project_known", "boolean"}, {"writer_origin", "text"}, {"recipient_project", "text"},
}

var recipientDecisionColumns = []RowSecurityColumn{{"recipient_person", "text"}, {"recipient_decided", "text"}}

// stampReader names what a stamp has read of a source once, where a statement without one reads the source in place.
type stampReader interface {
	home(edge RowSecurityParent, project, owner, parties, predicate string) (homeProject, homeOwner, homeParties, rows string)
	rows(edge RowSecurityParent, expression, column, predicate string, kind stampFactKind) string
	present(edge RowSecurityParent) string
	exists(edge RowSecurityParent, predicate string) string
	ownerValue(owner string) string
}

// RowSecurityPolicy describes one RLS policy installed for a relation using source SQL expressions.
type RowSecurityPolicy struct {
	Name       string
	Command    string
	Permissive bool
	Roles      []string
	Using      string
	WithCheck  string
}

// dispatch_request_role is false for OpenRole, since the functions that ask it hide nothing from that role. So the
// policies of a table that is closed to requests name OpenRole as well.
const neitherRequestRole = "not (select public.dispatch_request_role() or current_user = '" + OpenRole + "')"

// closedToRequestsPolicy keeps the rows of a closed table for every other login. Without it row security hides them from a
// dump too, which then ends without an error and without the rows.
var closedToRequestsPolicy = RowSecurityPolicy{Name: "dispatch_other_roles", Command: "ALL", Permissive: true,
	Roles: []string{"public"}, Using: neitherRequestRole}

// createSQL renders the policy for one relation, whose name is already quoted.
func (p RowSecurityPolicy) createSQL(relation string) string {
	sql := "create policy " + p.Name + " on " + relation
	if !p.Permissive {
		sql += " as restrictive"
	}
	if p.Command != "ALL" {
		sql += " for " + p.Command
	}
	if !slices.Equal(p.Roles, []string{"public"}) {
		sql += " to " + strings.Join(p.Roles, ", ")
	}
	if p.Using != "" {
		sql += " using (" + p.Using + ")"
	}
	if p.WithCheck != "" {
		sql += " with check (" + p.WithCheck + ")"
	}
	return sql + ";\n"
}

// CadenceRecordLineForms are the first lines of the comments that record a step of an agent's work and are no word to a
// person. PostgreSQL and Go read them alike.
//
// A database function writes them out and takes none from its caller: PostgreSQL can test a pattern before the policy, so
// the error of a wrong pattern would tell the words of a hidden comment.
var CadenceRecordLineForms = []string{
	`^Accepted for the merge train: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+ at ` + commitid.EitherCasePattern() + `$`,
}

func namesNoIssue(column string) string {
	return "nullif(t." + column + ", '') is not null and " + noneOf(from{rowOf("issues", "p.key = t."+column)})
}

// conversationParty starts the two parties that stand for the readers of an agent's conversation: the agent itself and
// each reader of its project. A graph node names those whom its reader has to be allowed to see as "session:<id>", so
// these have a name of their own.
const conversationParty = "conversation:"

func (t RowSecurityTable) decidedRecipient(column string) string {
	if !t.reachesUnseen {
		return column
	}
	return fmt.Sprintf("case when t.recipient_decided is distinct from '%s' then %s end", RecipientUnseen, column)
}

func (t RowSecurityTable) unseenRecipientReaders() string {
	if !t.reachesUnseen {
		return ""
	}
	return fmt.Sprintf(" union all select unnest(array['%[1]ssession:' || substring(%[2]s from 9), coalesce('%[1]sproject:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = '%[3]s'", conversationParty, t.Recipient, RecipientUnseen)
}

func (t RowSecurityTable) threadReader(party string) string {
	reader := party + " like 'person:%'"
	if t.reachesUnseen {
		reader = "(" + reader + " or " + party + " like '" + conversationParty + "%')"
	}
	return reader
}
