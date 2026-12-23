package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyAttribute is how the copy treats one attribute of a private node: one that holds prose a
// person or an agent wrote is replaced; any other holds a value its store holds to a form or a
// reader parses, which Why names, and is kept.
type copyAttribute struct {
	Prose bool
	Why   string
}

// copyProse is an attribute that holds prose.
var copyProse = copyAttribute{Prose: true}

// copyStoreAttributes classifies, for each node table that a store package of its own writes,
// each attribute that package names (its Attribute constants): workflowstore writes
// workflow_nodes and prioritystore priority_nodes, each node row's attributes the projection of
// its value tuples. The graph store's attributes are typed by the store's own attribute nodes
// instead (copyAttributeKinds). TestEveryAttributeOfAPrivateNodeIsClassified reads each writer's
// Attribute constants and fails naming each one this map does not classify.
var copyStoreAttributes = map[string]map[string]copyAttribute{
	"workflow_nodes": {
		"issue":             {Why: "the key of the issue the run or plan is part of"},
		"project":           {Why: "the key of the issue's project"},
		"generation":        {Why: "a whole number, the run of the issue it counts"},
		"task":              {Why: "a task id of the plan (contracts.StepTaskPattern)"},
		"step":              {Why: "a whole number, the step's place in the plan"},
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

// copyAttributeKinds classifies each kind of value a graph store attribute holds, as the store's
// attribute nodes declare it (pmdoc.BlockAttributeKind): a string kind may hold prose, and any
// other kind holds a value its writer parsed into the kind's form, which a reader parses again.
// TestEveryAttributeOfAPrivateNodeIsClassified fails naming each kind pmdoc declares that this map
// does not classify.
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

// privateText is value, prose of a private node, replaced whatever its shape: each string of it
// but one in a structural position (scrubJSONValue) where it is a JSON object or array, and the
// whole value otherwise (replacePrivateString).
func privateText(value string, seed uint64) string {
	if trimmed := strings.TrimSpace(value); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var decoded any
		if json.Unmarshal([]byte(value), &decoded) == nil {
			seq := seed
			if out, err := json.Marshal(scrubJSONValue(decoded, "", &seq)); err == nil {
				return string(out)
			}
		}
	}
	return replacePrivateString(value, seed)
}

// privateValue is value, the value attribute name of a private node holds, as the copy keeps it.
// An attribute its store classifies (classes) is replaced where it holds prose and kept otherwise;
// one the graph store's attribute nodes declare of a kind a reader parses is kept in that kind's
// form, an enum's choice and a bool among them. Any other value is prose (privateText): a string
// kind's, an undeclared attribute's, and an enum's or a bool's that is no form of its kind.
func privateValue(value string, classes map[string]copyAttribute, name string, kind pmdoc.BlockAttributeKind, choices []string, seed uint64) string {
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
	default:
		if class, ok := copyAttributeKinds[kind]; ok && !class.Prose {
			return value
		}
	}
	return privateText(value, seed)
}

// privateNodeWhere selects, over node n of a node table whose tuples tuples holds and with $1 the
// private projects, each private node: one whose visibility is 'author', one of a private project
// where the node table names projects (project_key), and one part of an issue of a private project
// or of an author-only issue (its part_of tuple, which is how workflowstore and the graph store
// tie a node to its issue; workflowstore writes every node with visibility 'project').
func privateNodeWhere(tuples string, hasProjectKey bool) string {
	clauses := []string{`n.visibility = 'author'`}
	if hasProjectKey {
		clauses = append(clauses, `n.project_key = any($1::text[])`)
	}
	clauses = append(clauses, fmt.Sprintf(`exists (
			select 1 from %s p join issues i on i.key = p.to_id
			where p.from_kind = n.kind and p.from_id = n.id and p.kind = '%s' and p.to_kind = 'issue'
			  and (i.project_key = any($1::text[])
			    or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = i.key and gi.visibility = 'author')))`,
		quoteIdent(tuples), graphstore.TuplePartOf))
	return "(" + strings.Join(clauses, " or ") + ")"
}

// declaredAttributeSQL reads, beside tuple t of node n, the kind and choices of the attribute the
// store's attribute nodes declare for n's supertag under t's kind (schemanodes: an attribute node
// carries its store name and is tied to its supertag by an attribute_of tuple).
var declaredAttributeSQL = fmt.Sprintf(`
	select d.attributes->>'kind' as kind, d.attributes->'choices' as choices
	from graph_nodes d
	where d.kind = '%[1]s' and d.attributes->>'store_name' = t.kind and d.state <> '%[4]s'
	  and exists (select 1 from graph_tuples tie
	    where tie.from_kind = d.kind and tie.from_id = d.id and tie.kind = '%[2]s'
	      and tie.to_kind = '%[3]s' and tie.to_id = n.supertag and tie.asserted)
	limit 1`, schemanodes.KindAttribute, schemanodes.TupleAttributeOf, schemanodes.KindSupertag, graphstore.StateGone)

// nodeTuples is the tuple table of each node table a rule names (ValueTuplesOf).
func nodeTuples() map[string]string {
	out := map[string]string{}
	for table, rule := range copyRules {
		if rule.ValueTuplesOf != "" {
			out[rule.ValueTuplesOf] = table
		}
	}
	return out
}

// scrubPrivateValueTuples replaces the prose in to_id of each value tuple (to_kind 'value') whose
// node is private (privateNodeWhere), in every tuple table a rule names the node table of
// (ValueTuplesOf): such a tuple holds an attribute's value itself. A value a reader parses stays
// (privateValue), so a private project's decisions read from the copy as from its source; a base
// attribute's tuple stays whole (graphstore.BaseAttributeValues): it states the node's own
// visibility, state, project or parties, which the node's columns keep as they are, and an as-of
// read takes them from it. Each private node of a table a store package writes then has the prose
// attributes of its row replaced too (scrubPrivateNodeAttributes), since the row projects them.
func scrubPrivateValueTuples(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, privateProjects []string, seedBase uint64) error {
	base := `select a.kind from (values ` + graphstore.BaseAttributeValues() + `) as a(bit, ordinal, kind)`
	tuplesOf := nodeTuples()
	for _, nodes := range slices.Sorted(maps.Keys(tuplesOf)) {
		table := tuplesOf[nodes]
		rule := copyRules[table]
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
			if kept := privateValue(value, copyStoreAttributes[nodes], name, pmdoc.BlockAttributeKind(kind), choices, hashScrubSeed(seedBase, table, "to_id", uint64(seq))); kept != value {
				changes = append(changes, change{seq, kept})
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
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return scrubPrivateNodeAttributes(ctx, pool, types, tuplesOf, privateProjects, seedBase)
}

// scrubPrivateNodeAttributes replaces, in the attributes of each private node of each table a
// store package writes (copyStoreAttributes), each attribute that holds prose, and reads any other
// attribute it does not classify by its content (privateText): the row's attributes project the
// node's value tuples, so they hold whatever prose the tuples held.
func scrubPrivateNodeAttributes(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, tuplesOf map[string]string, privateProjects []string, seedBase uint64) error {
	for _, nodes := range slices.Sorted(maps.Keys(copyStoreAttributes)) {
		tuples, ok := tuplesOf[nodes]
		if !ok {
			return fmt.Errorf("copyStoreAttributes classifies %s, and no rule names it as a tuple table's nodes (ValueTuplesOf)", nodes)
		}
		classes := copyStoreAttributes[nodes]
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
				return fmt.Errorf("decode the attributes of %s %s: %w", kind, id, err)
			}
			changed := false
			for _, name := range slices.Sorted(maps.Keys(held)) {
				seed := hashScrubSeed(seedBase, nodes, name, index)
				class, classified := classes[name]
				switch v := held[name].(type) {
				case string:
					next := v
					switch {
					case classified && class.Prose:
						next = replacePrivateString(v, seed)
					case !classified:
						next = privateText(v, seed)
					}
					if next != v {
						held[name], changed = next, true
					}
				case map[string]any, []any:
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
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// copyRepoForm is a whole repository name GitHub allows (refs.SplitGitHubRepo), and copyRepoURLForm
// a GitHub URL or remote of one, or of one of its pull requests or workflow runs: the values a
// repository column (RepoCols) holds.
const (
	copyRepoForm    = `^[A-Za-z0-9_-]+/[A-Za-z0-9_.-]{1,100}$`
	copyRepoURLForm = `^(?:https?://(?:www\.)?github\.com/|git@github\.com:)[A-Za-z0-9_-]+/[A-Za-z0-9_.-]{1,100}?(?:\.git)?(?:/(?:pull|actions/runs)/[0-9]+)?/?$`
)

// copyRepoNameSQL is, over a repository column's value col, the repository it names, lower-cased:
// the repository a GitHub URL or remote names, or the value itself.
func copyRepoNameSQL(col string) string {
	return fmt.Sprintf(`lower(coalesce(substring(%[1]s from '(?i)github\.com[/:](?:repos/)?([A-Za-z0-9_-]+/[A-Za-z0-9_.-]+?)(?:\.git)?(?:[/#?]|$)'), %[1]s))`, col)
}

// repoOwnerRow is, for a kept table whose rule names the project or the issue a row belongs to
// (ProjectKeyCol, IssueKeyCol), the selection of the rows that name an owner and of those whose
// owner is private, over row t with $1 the private projects; "" for a table whose rows name none.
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

// privateRepositoriesSQL answers each repository of a private project ($1), lower-cased: one that
// a private owner names and no public owner names, an owner being a row of a kept table whose rule
// names the row's project or issue (repoOwnerRow), and the names each of its repository columns
// (RepoCols) holds, a GitHub URL read as the repository it names; with the forks a private
// repository's pull requests come from (pull_request_texts, whose rows name their repository and
// its fork and no project). A repository a public owner names stays: production shows its name in
// that owner's rows, which the copy keeps as they are, so it is no text production marks private.
func privateRepositoriesSQL() string {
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
select repo from named where private
union
select f.repo from forks f where not exists (select 1 from named n where n.repo = f.repo and not n.private)
order by 1`
}

// scrubPrivateRepositories is the copy's one rule for every repository of a private project
// (privateRepositoriesSQL). It gives each a made-up name and writes that name, in every table the
// copy keeps, over each value that names the repository (renameWholeNames, copyRepoNameForm), in
// every column that can hold text (keptTextColumns): it reads each column's content rather than a
// list of repository columns, so a repository a rule calls an identifier is replaced as one it
// calls text is. One name in every column keeps the joins and foreign keys between them. In a
// private row, a repository column's value that names no repository (copyRepoForm,
// copyRepoURLForm) keeps its length and lines and loses its text, as a text column's does. Each
// document whose newest version's markdown the rule changed is reseeded from that markdown, as a
// private document is. It answers the made-up names.
func scrubPrivateRepositories(ctx context.Context, database *store.Store, privateProjects []string, seedBase uint64) ([]string, error) {
	pool := database.Pool
	rows, err := pool.Query(ctx, privateRepositoriesSQL(), privateProjects)
	if err != nil {
		return nil, fmt.Errorf("read the private repositories: %w", err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the private repositories: %w", err)
	}
	byTable, err := keptTextColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	renames := make([]copyRename, len(repos))
	names := make([]string, len(repos))
	for i, repo := range repos {
		sum := sha256.Sum256([]byte(strconv.FormatUint(seedBase, 10) + ":" + repo))
		names[i] = "private-" + hex.EncodeToString(sum[:4]) + "/repo-" + hex.EncodeToString(sum[4:9])
		renames[i] = copyRename{old: repo, new: names[i]}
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
	if err := blankUnnamedRepoValues(ctx, tx, privateProjects); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return names, reseedDocuments(ctx, database, reseed)
}

// blankUnnamedRepoValues replaces, in each private row of a kept table whose rule names its
// project or issue (repoOwnerRow), each repository column's value that names no repository
// (copyRepoForm, copyRepoURLForm) with as many x as it has characters, keeping its lines: a value
// that names one is a repository's name, which the rule renamed where it is private, and any other
// is text the row's project wrote.
func blankUnnamedRepoValues(ctx context.Context, tx pgx.Tx, privateProjects []string) error {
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
