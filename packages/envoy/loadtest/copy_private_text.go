package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type copyAttribute struct {
	Prose bool
	Why   string
}

var copyProse = copyAttribute{Prose: true}

var copyStoreAttributes = map[string]map[string]copyAttribute{
	"workflow_nodes": {
		"issue":             {Why: "the key of the issue the run or plan is part of"},
		"project":           {Why: "the key of the issue's project"},
		"generation":        {Why: "a whole number, the run of the issue it counts"},
		"task":              {Why: "a task id of the plan (contracts.StepTaskPattern)"},
		"step":              {Why: "a whole number, the step's place in the plan"},
		"start_ordinal":     {Why: "a whole number of at least 1, the step's start, which a run launch's start_no names"},
		"kind":              {Why: "one of contracts' step kinds, which the reads of an issue's runs match"},
		"role":              {Why: "a role, a lower-case word of at most 32 letters, digits and hyphens"},
		"type":              {Why: "a type of work, a lower-case word of at most 32 letters, digits and hyphens"},
		"agent":             {Why: "an agent's text (contracts.StepAgentTextHolds)"},
		"session":           {Why: "a session's id, an agent's text (contracts.StepAgentTextHolds)"},
		"model":             {Why: "a model's name, an agent's text (contracts.StepAgentTextHolds)"},
		"set_model":         {Why: "a model's name, an agent's text (contracts.StepAgentTextHolds)"},
		"profile":           {Why: "a role profile's name, an agent's text (contracts.StepAgentTextHolds)"},
		"answers":           {Why: "JSON of models, each an agent's text, with their counts of calls, which the step's reader decodes"},
		"started_at":        {Why: "an RFC 3339 time"},
		"ended_at":          {Why: "an RFC 3339 time"},
		"result":            {Why: "one of contracts' step results, by which the read of a project's plans counts failed steps"},
		"returned_to":       {Why: "a whole number, a step's place"},
		"report":            {Why: "the UUID of the handoff the run reported"},
		"rating":            {Why: "a whole number from 1 to 5"},
		"rating_reason":     copyProse,
		"experiment":        {Why: "an experiment's name, at most 32 lower-case letters, digits and hyphens"},
		"variant":           {Why: "a variant's name, at most 32 lower-case letters, digits and hyphens"},
		"start_commit":      {Why: "a commit, 40 hex digits"},
		"end_commit":        {Why: "a commit, 40 hex digits"},
		"fix_check":         {Why: "the block id of a check of the issue's Verification document, an id the copy keeps wherever a block's id stands (document_blocks.block_id)"},
		"repo":              {Why: "an owner/name repository (refs.SplitGitHubRepo), which scrubPrivateRepositories renames where it is a private project's"},
		"pull_request":      {Why: "a whole number, a pull request's"},
		"source":            {Why: "a plan's source, default or owner"},
		"artifact_id":       {Why: "the UUID of the owner's plan document"},
		"version":           {Why: "a whole number, the plan document's version"},
		"tasks":             {Why: "JSON of the plan's task ids, each task's steps by role and the tasks it needs, which the plan's reader decodes"},
		"attester":          {Why: "a task id of the plan, the attesting task (contracts.StepTaskPattern)"},
		"task_block_id":     {Why: "the block id of the attested task in the issue's plan document, an id the copy keeps wherever a block's id stands (document_blocks.block_id)"},
		"attester_block_id": {Why: "the block id of the attesting task in the issue's plan document, an id the copy keeps wherever a block's id stands (document_blocks.block_id)"},
		"place":             {Why: "a whole number, the attesting step's place in its task"},
		"run":               {Why: "the UUID of the attesting run's step record"},
		"entry":             {Why: "a whole number, the attesting run's phase entry"},
		"attempt":           {Why: "a whole number, the attesting run's attempt"},
		"source_head":       {Why: "a commit, 40 hex digits, the attested task's head the step read"},
		"read_head":         {Why: "a commit, 40 hex digits, the head the step read it at"},
		"verdict":           {Why: "one of an attestation's verdicts, pass, fail or read (workflowstore.VerdictPass, VerdictFail, VerdictRead)"},
		"plan_group":        {Why: "a plan's experiment group, owner, default or owner-alone, any other of which workflowstore.PutPlan refuses"},

		"production_check_role": {Why: "the role that checks a plan's work in production, tester or empty, any other of which workflowstore.PutPlan refuses"},
		"text_edit_receipt":     {Why: "JSON of two whole numbers, the versions of the plan document before and after an edit of its text"},
	},
	"priority_nodes": {
		"title":       copyProse,
		"description": copyProse,
		"owner":       {Why: "the login of the person who owns the priority"},
		"rank":        {Why: "the priority's rank, by which the priorities read orders them"},
		"visibility":  {Why: "a base attribute every node carries (graphstore.BaseAttributeValues)"},
		"state":       {Why: "a base attribute every node carries (graphstore.BaseAttributeValues)"},
	},
}

var copyAttributeKinds = map[pmdoc.BlockAttributeKind]copyAttribute{
	pmdoc.BlockAttributeString:     copyProse,
	pmdoc.BlockAttributeStringList: copyProse,
	pmdoc.BlockAttributeEnum:       {Why: "one of its attribute's choices, which a reader matches: an uncertainty outside low, medium and high leaves its decision out of the decisions read"},
	pmdoc.BlockAttributeBool:       {Why: "true or false, which a reader parses: a replaced that is no bool leaves its decision out of the decisions read"},
	pmdoc.BlockAttributeTimestamp:  {Why: "an RFC 3339 time"},
	pmdoc.BlockAttributeActor:      {Why: "an actor, its kind and id, as JSON"},
	pmdoc.BlockAttributeAsk:        {Why: "a reference to an ask of the block's issue, dispatch://<ISSUE>/ask/<id>"},
	pmdoc.BlockAttributeMinutes:    {Why: "a whole number of minutes"},
	pmdoc.BlockAttributeIssue:      {Why: "a reference to one issue, dispatch://<KEY>"},
	pmdoc.BlockAttributeBlockList:  {Why: "canonical block references"},
}

func copyPlanTasksJSON(raw []byte, seed uint64) ([]byte, error) {
	return copyJSONList(copyPlanTask).rewrite(raw, privateJSONText(seed))
}

func copyPlanStepRoles(word string, seed uint64) string {
	kept := copyKept{fields: map[string]copyKeptField{"role": copyRoleKept}, seed: seed}
	steps := workflowstore.JoinedSteps(word)
	for k, step := range steps {
		role, key, keyed := strings.Cut(step, ":")
		steps[k], _ = kept.value("role", role)
		if keyed {
			steps[k] += ":" + key
		}
	}
	return strings.Join(steps, workflowstore.StepJoin)
}

func copyPlanTaskRoles(value any, seed uint64) (any, bool) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	out, err := copyPlanTasksJSON(raw, seed)
	if err != nil {
		return nil, false
	}
	var tasks any
	if err := json.Unmarshal(out, &tasks); err != nil {
		return nil, false
	}
	return tasks, true
}

func privateValue(value string, kept copyKept, classes map[string]copyAttribute, name string, kind pmdoc.BlockAttributeKind, choices []string, seed uint64) string {
	if out, ok := kept.value(name, value); ok {
		return out
	}
	if class, ok := classes[name]; ok {
		if class.Prose {
			return replacePrivateString(value, seed)
		}
		return value
	}
	switch kind {
	case pmdoc.BlockAttributeEnum:
		if slices.Contains(choices, value) {
			return value
		}
	case pmdoc.BlockAttributeBool:
		if value == "true" || value == "false" {
			return value
		}
	case pmdoc.BlockAttributeStringList:
		if out, err := replacePrivateJSON([]byte(value), seed, nil, copyKept{}); err == nil {
			return string(out)
		}
	default:
		if class, ok := copyAttributeKinds[kind]; ok && !class.Prose {
			return value
		}
	}
	return replacePrivateString(value, seed)
}

func scrubDirectiveStringList(raw, value string, rng *rand.Rand, fill func(int, *rand.Rand) string) (string, bool) {
	var items []string
	if err := json.Unmarshal([]byte(value), &items); err != nil {
		return "", false
	}
	if len(items) == 0 {
		return raw, true
	}
	scrubbed := make([]string, len(items))
	for i, item := range items {
		scrubbed[i] = fill(len(item), rng)
	}
	encoded, err := json.Marshal(scrubbed)
	if err != nil {
		return "", false
	}
	escaped := escapeDirectiveValue(string(encoded))
	if short := len(raw) - len(escaped); short > 0 {
		last := len(scrubbed) - 1
		scrubbed[last] = fill(len(scrubbed[last])+short, rng)
		if encoded, err = json.Marshal(scrubbed); err != nil {
			return "", false
		}
		escaped = escapeDirectiveValue(string(encoded))
	}
	return escaped, len(escaped) == len(raw)
}

var copyDirectiveValueEscapes = strings.NewReplacer("&", "&amp;", `"`, "&#x22;", "<", "&lt;", ">", "&gt;", "\n", "&#xA;", "\r", "&#xD;")

func escapeDirectiveValue(value string) string { return copyDirectiveValueEscapes.Replace(value) }

func directiveValueNamesIDs(attribute pmdoc.BlockAttributeSchema) bool {
	switch attribute.Kind {
	case pmdoc.BlockAttributeActor, pmdoc.BlockAttributeAsk, pmdoc.BlockAttributeIssue, pmdoc.BlockAttributeBlockList:
		return true
	}
	return false
}

func authorIssueWhere(key string) string {
	return "exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = " + key + " and gn.visibility = 'author')"
}

func hiddenPartiesWhere(parties string) string {
	return `(cardinality($1::text[]) > 0 and exists (
		with outsider as materialized (
			select jsonb_build_object('open', true, 'private', true, 'sees', coalesce(jsonb_agg(p.key), '[]')) as viewer
			from projects p where p.key <> all($1::text[]))
		select 1 from outsider where not ` + access.PartyClause(parties, "outsider.viewer") + ` offset 0))`
}

func hiddenFileWhere(alias string) string {
	return "(" + alias + ".session_id is not null and " + hiddenPartiesWhere("array['session:' || "+alias+".session_id]") + ")"
}

func hiddenMessageWhere(alias string) string {
	return "(" + alias + ".issue_key is null and " + hiddenPartiesWhere(access.MessagePartiesSQL(alias+".id::text")) + ")"
}

func hiddenNodeWhere(alias string) string {
	return "(" + alias + ".project_key is null and cardinality(" + alias + ".parties) > 0 and " + hiddenPartiesWhere(alias+".parties") + ")"
}

func privateEventWhere(alias string) string {
	return `(
		` + alias + `.project_key = any($1::text[])
		or exists (select 1 from issues i where i.key = ` + alias + `.issue_key and i.project_key = any($1::text[]))
		or exists (select 1 from artifacts a where a.id = ` + alias + `.artifact_id and (a.project_key = any($1::text[]) or ` + hiddenFileWhere("a") + `))
		or exists (select 1 from issues i where i.key = ` + alias + `.payload->>'issue' and (
			i.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))
		or (` + alias + `.issue_key is null and starts_with(` + alias + `.type, 'message.') and exists (select 1 from messages m where m.id::text = coalesce(` + alias + `.payload->>'message_id', ` + alias + `.payload->>'id') and ` + hiddenMessageWhere("m") + `))
		or (` + alias + `.type = 'user_agent_state.updated' and ` + hiddenPartiesWhere(`array['session:' || (`+alias+`.payload->>'session_id')]`) + `)
		or exists (select 1 from graph_nodes gn where gn.source_event = ` + alias + `.id and gn.visibility = 'author')
		or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = ` + alias + `.issue_key and gn.visibility = 'author')
	)`
}

func privateNodeWhere(tuples string, hasProjectKey bool) string {
	clauses := []string{`n.visibility = 'author'`}
	if hasProjectKey {
		clauses = append(clauses, `n.project_key = any($1::text[])`)
	}
	if tuples == "graph_tuples" {
		clauses = append(clauses, hiddenNodeWhere("n"))
	}
	clauses = append(clauses, fmt.Sprintf(`exists (
			select 1 from %s p join issues i on i.key = p.to_id
			where p.from_kind = n.kind and p.from_id = n.id and p.kind = '%s' and p.to_kind = 'issue'
			  and (i.project_key = any($1::text[])
			    or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = i.key and gi.visibility = 'author')))`,
		quoteIdent(tuples), graphstore.TuplePartOf))
	return "(" + strings.Join(clauses, " or ") + ")"
}

var declaredAttributeSQL = fmt.Sprintf(`
	select d.attributes->>'kind' as kind, d.attributes->'choices' as choices
	from graph_nodes d
	where d.kind = '%[1]s' and d.attributes->>'store_name' = t.kind and d.state <> '%[4]s'
	  and exists (select 1 from graph_tuples tie
	    where tie.from_kind = d.kind and tie.from_id = d.id and tie.kind = '%[2]s'
	      and tie.to_kind = '%[3]s' and tie.to_id = n.supertag and tie.asserted)
	limit 1`, schemanodes.KindAttribute, schemanodes.TupleAttributeOf, schemanodes.KindSupertag, graphstore.StateGone)

func nodeTuples() map[string]string {
	out := map[string]string{}
	for table, rule := range copyRules {
		if rule.ValueTuplesOf != "" {
			out[rule.ValueTuplesOf] = table
		}
	}
	return out
}

func scrubPrivateValueTuples(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	base := `select a.kind from (values ` + graphstore.BaseAttributeValues() + `) as a(bit, ordinal, kind)`
	tuplesOf := nodeTuples()
	for _, nodes := range slices.Sorted(maps.Keys(tuplesOf)) {
		table := tuplesOf[nodes]
		stage := "tuples:" + table
		if done, err := checkpoint.stage(ctx, stage, nil); err != nil {
			return err
		} else if done {
			continue
		}
		rule := copyRules[table]
		kept := copyKept{fields: copyRules[nodes].KeptJSONFields, seed: seedBase}
		if len(rule.PKCols) != 1 {
			return fmt.Errorf("the tuple table %s names %d key columns (PKCols), and the copy updates its values by one", table, len(rule.PKCols))
		}
		key := quoteIdent(rule.PKCols[0])
		_, hasProject := types[nodes]["project_key"]
		rows, err := pool.Query(ctx, fmt.Sprintf(`
			select t.%[1]s, t.kind, t.to_id, coalesce(a.kind, ''), coalesce(a.choices, '[]'::jsonb)
			from %[2]s t
			join %[3]s n on n.kind = t.from_kind and n.id = t.from_id
			left join lateral (%[4]s) a on true
			where t.to_kind = 'value' and t.kind not in (%[5]s) and %[6]s
			order by t.%[1]s`, key, quoteIdent(table), quoteIdent(nodes), declaredAttributeSQL, base, privateNodeWhere(table, hasProject)), privateProjects)
		if err != nil {
			return fmt.Errorf("read the private values of %s: %w", table, err)
		}
		type change struct {
			key   int64
			value string
		}
		var changes []change
		var seq int64
		var name, value, kind string
		var choices []string
		if _, err := pgx.ForEachRow(rows, []any{&seq, &name, &value, &kind, &choices}, func() error {
			if nodes == "graph_nodes" && name == graphstore.AttributeFrame {
				var frame map[string]json.RawMessage
				if err := json.Unmarshal([]byte(value), &frame); err != nil {
					return fmt.Errorf("decode interaction frame %d: %w", seq, err)
				}
				data, err := replacePrivateJSON(frame["data"], hashScrubSeed(seedBase, table, "to_id", uint64(seq)), nil,
					copyKept{fields: copyRules["going_events"].KeptJSONFields, seed: seedBase})
				if err != nil {
					return err
				}
				frame["data"] = data
				out, err := json.Marshal(frame)
				if err != nil {
					return err
				}
				changes = append(changes, change{seq, string(out)})
				return nil
			}
			if nodes == "graph_nodes" && name == graphstore.TupleResolution {
				out, err := replacePrivateJSON([]byte(value), hashScrubSeed(seedBase, table, "to_id", uint64(seq)), nil,
					copyKept{fields: copyRules["asks"].KeptJSONFields, seed: seedBase})
				if err != nil {
					return err
				}
				changes = append(changes, change{seq, string(out)})
				return nil
			}
			if nodes == "workflow_nodes" && name == workflowstore.AttributeTasks {
				out, err := copyPlanTasksJSON([]byte(value), seedBase)
				if err != nil {
					return err
				}
				changes = append(changes, change{seq, string(out)})
				return nil
			}
			if out := privateValue(value, kept, copyStoreAttributes[nodes], name, pmdoc.BlockAttributeKind(kind), choices, hashScrubSeed(seedBase, table, "to_id", uint64(seq))); out != value {
				changes = append(changes, change{seq, out})
			}
			return nil
		}); err != nil {
			return fmt.Errorf("read the private values of %s: %w", table, err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		for chunk := range slices.Chunk(changes, copyScrubBatchRows) {
			batch := &pgx.Batch{}
			for _, c := range chunk {
				batch.Queue(fmt.Sprintf(`update %s set to_id = $1 where %s = $2`, quoteIdent(table), key), c.value, c.key)
			}
			if err := sendCopyBatch(ctx, tx, batch); err != nil {
				return fmt.Errorf("replace the private values of %s: %w", table, err)
			}
		}
		if err := checkpoint.commitStage(ctx, tx, stage, nil); err != nil {
			return err
		}
	}
	return scrubPrivateNodeAttributes(ctx, pool, types, tuplesOf, privateProjects, seedBase, checkpoint)
}

func scrubPrivateNodeAttributes(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, tuplesOf map[string]string, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	for _, nodes := range slices.Sorted(maps.Keys(copyStoreAttributes)) {
		stage := "attributes:" + nodes
		if done, err := checkpoint.stage(ctx, stage, nil); err != nil {
			return err
		} else if done {
			continue
		}
		tuples, ok := tuplesOf[nodes]
		if !ok {
			return fmt.Errorf("copyStoreAttributes classifies %s, and no rule names it as a tuple table's nodes (ValueTuplesOf)", nodes)
		}
		classes := copyStoreAttributes[nodes]
		kept := copyKept{fields: copyRules[nodes].KeptJSONFields, seed: seedBase}
		_, hasProject := types[nodes]["project_key"]
		rows, err := pool.Query(ctx, fmt.Sprintf(`select n.kind, n.id, n.attributes from %s n where %s order by n.kind, n.id`,
			quoteIdent(nodes), privateNodeWhere(tuples, hasProject)), privateProjects)
		if err != nil {
			return fmt.Errorf("read the private nodes of %s: %w", nodes, err)
		}
		type change struct{ kind, id, attributes string }
		var changes []change
		var kind, id string
		var raw []byte
		var index uint64
		if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &raw}, func() error {
			index++
			var held map[string]any
			if err := json.Unmarshal(raw, &held); err != nil {
				return fmt.Errorf("decode the attributes of the %s %s of %s: %w", kind, rowTextHash(id), nodes, err)
			}
			changed := false
			for _, name := range slices.Sorted(maps.Keys(held)) {
				seed := hashScrubSeed(seedBase, nodes, name, index)
				class, classified := classes[name]
				switch v := held[name].(type) {
				case []any:
					if nodes == "workflow_nodes" && name == workflowstore.AttributeTasks {
						if tasks, ok := copyPlanTaskRoles(v, seedBase); ok {
							held[name], changed = tasks, true
							continue
						}
						return fmt.Errorf("decode the tasks of plan %s", id)
					}
					if !classified || class.Prose {
						seq := seed
						held[name], changed = scrubJSONValue(v, name, &seq), true
					}
				case string:
					next := v
					if out, ok := kept.value(name, v); ok {
						next = out
					} else if !classified || class.Prose {
						next = replacePrivateString(v, seed)
					}
					if next != v {
						held[name], changed = next, true
					}
				case map[string]any:
					if !classified || class.Prose {
						seq := seed
						held[name], changed = scrubJSONValue(v, name, &seq), true
					}
				}
			}
			if changed {
				out, err := json.Marshal(held)
				if err != nil {
					return err
				}
				changes = append(changes, change{kind, id, string(out)})
			}
			return nil
		}); err != nil {
			return fmt.Errorf("read the private nodes of %s: %w", nodes, err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		for chunk := range slices.Chunk(changes, copyScrubBatchRows) {
			batch := &pgx.Batch{}
			for _, c := range chunk {
				batch.Queue(fmt.Sprintf(`update %s set attributes = $3::jsonb where kind = $1 and id = $2`, quoteIdent(nodes)), c.kind, c.id, c.attributes)
			}
			if err := sendCopyBatch(ctx, tx, batch); err != nil {
				return fmt.Errorf("replace the private attributes of %s: %w", nodes, err)
			}
		}
		if err := checkpoint.commitStage(ctx, tx, stage, nil); err != nil {
			return err
		}
	}
	return nil
}

const (
	copyRepoForm    = `^[A-Za-z0-9_-]+/[A-Za-z0-9_.-]{1,100}$`
	copyRepoURLForm = `^(?:https?://(?:www\.)?github\.com/|git@github\.com:)[A-Za-z0-9_-]+/[A-Za-z0-9_.-]{1,100}?(?:\.git)?(?:/(?:pull|actions/runs)/[0-9]+)?/?$`
)

func copyRepoNameSQL(col string) string {
	return fmt.Sprintf(`lower(coalesce(substring(%[1]s from '(?i)github\.com[/:](?:repos/)?([A-Za-z0-9_-]+/[A-Za-z0-9_.-]+?)(?:\.git)?(?:[/#?]|$)'), %[1]s))`, col)
}

func repoOwnerRow(rule copyTableRule) (owned, private string) {
	privateIssue := func(col string) string {
		return fmt.Sprintf(`exists (select 1 from issues i where i.key = %s and (i.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))`, col)
	}
	var owners, privates []string
	if rule.ProjectKeyCol != "" {
		col := "t." + quoteIdent(rule.ProjectKeyCol)
		owners = append(owners, col+" is not null")
		privates = append(privates, col+" = any($1::text[])")
	}
	if rule.IssueKeyCol != "" {
		col := "t." + quoteIdent(rule.IssueKeyCol)
		owners = append(owners, col+" is not null")
		privates = append(privates, privateIssue(col))
	}
	if len(owners) == 0 {
		return "", ""
	}
	return "(" + strings.Join(owners, " or ") + ")", "(" + strings.Join(privates, " or ") + ")"
}

func repositoryOwnersSQL(byTable map[string][]copyRepoColumn, selection string) string {
	var owners []string
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || len(rule.RepoCols) == 0 {
			continue
		}
		owned, private := repoOwnerRow(rule)
		if owned == "" {
			continue
		}
		for _, col := range rule.RepoCols {
			if !copyHoldsColumn(byTable, table, col) {
				continue
			}
			c := "t." + quoteIdent(col)
			owners = append(owners, fmt.Sprintf("select %s, %s from %s t where %s and %s <> ''", copyRepoNameSQL(c), private, quoteIdent(table), owned, c))
		}
	}
	return `
with owners(repo, private) as (
	` + strings.Join(owners, "\n\tunion all ") + `
),
named as (
	select repo, bool_and(private) as private from owners group by 1
),
forks as (
	select lower(x.head_repo) as repo from pull_request_texts x join named n on n.repo = lower(x.repo) and n.private where x.head_repo <> ''
)
` + selection
}

func privateRepositoriesSQL(byTable map[string][]copyRepoColumn) string {
	return repositoryOwnersSQL(byTable, `select repo from named where private
union
select f.repo from forks f where not exists (select 1 from named n where n.repo = f.repo and not n.private)
order by 1`)
}

func publicRepositoriesSQL(byTable map[string][]copyRepoColumn) string {
	return repositoryOwnersSQL(byTable, `select repo from named where not private order by 1`)
}

func refuseMissingRepoColumns(ctx context.Context, pool *store.Pool) error {
	var tables, columns []string
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
			continue
		}
		for _, column := range rule.RepoCols {
			tables, columns = append(tables, table), append(columns, column)
		}
	}
	var missing []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(n.tab || '.' || n.col order by n.tab, n.col), '{}')
		from unnest($1::text[], $2::text[]) n (tab, col) join pg_class c on c.relname = n.tab and c.relnamespace = 'public'::regnamespace
		where not exists (select from pg_attribute a where a.attrelid = c.oid and a.attname = n.col and a.attnum > 0 and not a.attisdropped)`,
		tables, columns).Scan(&missing); err != nil {
		return fmt.Errorf("read the repository columns: %w", err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("the copy rules name the repository columns %v, which their tables do not hold: the copy would neither find a private repository in one nor rename it, so name each column as its table does", missing)
	}
	return nil
}

func readCopyRepositories(ctx context.Context, pool *store.Pool, byTable map[string][]copyRepoColumn, privateProjects []string) (private, public []string, documented map[string]bool, err error) {
	if err := refuseMissingRepoColumns(ctx, pool); err != nil {
		return nil, nil, nil, err
	}
	rows, err := pool.Query(ctx, privateRepositoriesSQL(byTable), privateProjects)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the private repositories: %w", err)
	}
	if private, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, nil, nil, fmt.Errorf("read the private repositories: %w", err)
	}
	if documented, err = privateDocumentRepositories(ctx, pool, privateProjects); err != nil {
		return nil, nil, nil, err
	}
	rows, err = pool.Query(ctx, publicRepositoriesSQL(byTable), privateProjects)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the repositories a public owner names: %w", err)
	}
	if public, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, nil, nil, fmt.Errorf("read the repositories a public owner names: %w", err)
	}
	stored, named, err := jsonRepositories(ctx, pool, privateProjects)
	if err != nil {
		return nil, nil, nil, err
	}
	maps.Copy(documented, stored)
	return private, append(public, named...), documented, nil
}

const copyRepositoryImageDraws = 64

func copyRepositoryImage(seed uint64, repo string, attempt int) string {
	key := strconv.FormatUint(seed, 10) + ":" + repo
	if attempt > 0 {
		key += ":" + strconv.Itoa(attempt)
	}
	sum := sha256.Sum256([]byte(key))
	return "private-" + hex.EncodeToString(sum[:4]) + "/repo-" + hex.EncodeToString(sum[4:9])
}

func nameCopyRepositories(seed uint64, private, public []string, documented map[string]bool) ([]copyRename, error) {
	renames, held := make([]copyRename, len(private)), map[string]bool{}
	for i, repo := range private {
		renames[i] = copyRename{old: repo, new: copyRepositoryImage(seed, repo, 0)}
		held[repo], held[renames[i].new] = true, true
	}
	for _, repo := range public {
		held[repo] = true
	}
	for _, repo := range slices.Sorted(maps.Keys(documented)) {
		if held[repo] {
			continue
		}
		attempt := 0
		for held[copyRepositoryImage(seed, repo, attempt)] {
			if attempt++; attempt == copyRepositoryImageDraws {
				return nil, fmt.Errorf("every made-up repository for %s, which only private documents name, is held after %d draws", rowTextHash(repo), copyRepositoryImageDraws)
			}
		}
		name := copyRepositoryImage(seed, repo, attempt)
		held[repo], held[name] = true, true
		renames = append(renames, copyRename{old: repo, new: name})
	}
	return renames, nil
}

func scrubPrivateRepositories(ctx context.Context, database *store.Store, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) ([]copyRename, error) {
	const stage = "repositories"
	var saved struct {
		Repos  []string `json:"repos"`
		Names  []string `json:"names"`
		Reseed []string `json:"reseed"`
	}
	if done, err := checkpoint.stage(ctx, stage, &saved); err != nil {
		return nil, err
	} else if done {
		if len(saved.Repos) != len(saved.Names) {
			return nil, fmt.Errorf("the saved repository stage names %d private repositories and %d made-up names", len(saved.Repos), len(saved.Names))
		}
		renames := make([]copyRename, len(saved.Repos))
		for i, repo := range saved.Repos {
			renames[i] = copyRename{old: repo, new: saved.Names[i]}
		}
		return renames, reseedDocuments(ctx, database, saved.Reseed)
	}
	pool := database.Pool
	byTable, err := keptTextColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	repos, public, documented, err := readCopyRepositories(ctx, pool, byTable, privateProjects)
	if err != nil {
		return nil, err
	}
	renames, err := nameCopyRepositories(seedBase, repos, public, documented)
	if err != nil {
		return nil, err
	}
	for _, repo := range renames {
		saved.Repos, saved.Names = append(saved.Repos, repo.old), append(saved.Names, repo.new)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	reseed, err := renameWholeNames(ctx, tx, byTable, renames, copyRepoNameForm)
	if err != nil {
		return nil, err
	}
	if err := blankUnnamedRepoValues(ctx, tx, byTable, privateProjects); err != nil {
		return nil, err
	}
	saved.Reseed = reseed
	if err := checkpoint.commitStage(ctx, tx, stage, saved); err != nil {
		return nil, err
	}
	return renames, reseedDocuments(ctx, database, reseed)
}

func blankUnnamedRepoValues(ctx context.Context, tx pgx.Tx, byTable map[string][]copyRepoColumn, privateProjects []string) error {
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || len(rule.RepoCols) == 0 {
			continue
		}
		_, private := repoOwnerRow(rule)
		if private == "" {
			continue
		}
		for _, col := range rule.RepoCols {
			if !copyHoldsColumn(byTable, table, col) {
				continue
			}
			c := quoteIdent(col)
			if _, err := tx.Exec(ctx, fmt.Sprintf(`update %[1]s t set %[2]s = regexp_replace(t.%[2]s, '[^\n]', 'x', 'g')
				where %[3]s and t.%[2]s <> '' and t.%[2]s !~ $2 and t.%[2]s !~* $3`, quoteIdent(table), c, private),
				privateProjects, copyRepoForm, copyRepoURLForm); err != nil {
				return fmt.Errorf("replace the private text of %s.%s: %w", table, col, err)
			}
		}
	}
	return nil
}
