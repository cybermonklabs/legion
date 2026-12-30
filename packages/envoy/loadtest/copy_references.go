package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var copyBranchColumns = map[string][]string{
	"architecture_sources":           {"branch"},
	"branch_commits":                 {"branch"},
	"delivery_runs":                  {"head_branch"},
	"merge_bot_staging_pushes":       {"ref"},
	"merge_bot_tree_checks":          {"head_ref"},
	"merge_window_base_force_pushes": {"base_ref"},
	"merge_window_base_moves_owed":   {"base_ref"},
	"merge_window_file_failures":     {"base_ref"},
	"merge_window_merge_groups":      {"head_ref"},
	"merge_window_repositories":      {"default_branch"},
	"merge_window_stack_lending":     {"stack_trunk"},
	"pull_request_heads":             {"head_ref", "base_ref", "commit_keys_base"},
	"pull_request_texts":             {"head_ref", "base_ref"},
	"pull_request_window_facts":      {"stack_base", "stack_base_ref", "conflicting_base_ref", "mergeable_base_ref"},
	"pull_request_window_files":      {"base_ref"},
	"spec_sources":                   {"branch"},
}

var copyBranchPaths = map[string]map[string][]string{
	"merge_bot_groups":          {"verdicts": {"trunk", "default_branch"}},
	"pull_request_window_facts": {"github_readiness": {"base_ref", "rules.ref"}},
}

const (
	copyIssueOwner   = `exists (select 1 from issues o where o.key = t.issue_key)`
	copyProjectOwner = `exists (select 1 from projects o where o.key = t.project_key)`
)

// copyBranchOwners finds the owner of a table's row. Only a row whose owner is found, and which the
// table's private rule leaves out, is a row that production shows to everyone.
var copyBranchOwners = map[string]string{
	"architecture_sources": copyProjectOwner,
	"pull_request_heads":   copyIssueOwner,
	"pull_request_texts":   `exists (select 1 from pull_request_heads h join issues o on o.key = h.issue_key where h.repo = t.repo and h.number = t.number)`,
	"spec_sources":         copyProjectOwner,
}

var copyBranchInputs = map[string][]string{
	"pull_request_heads": {"head_ref", "base_ref"},
	"pull_request_texts": {"head_ref"},
}

func copyBranchColumn(table, column string) bool {
	return slices.Contains(copyBranchColumns[table], column)
}

func copyBranchName(branch string) bool {
	return len(docs.CheckBranchScope([]string{"o/r:" + branch})) == 1
}

func copyBranchEntry(entry string) bool {
	return len(docs.CheckBranchScope([]string{entry})) == 1
}

func copyUnreadableValue(seed uint64, value, lead string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s", seed, value))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	return lead + syntheticLetters(len(value)-len(lead), rng)
}

func copyPullRequestRepo(value string) (string, bool) {
	repo, _, ok := refs.ParseExternalRef(value)
	if !ok {
		return "", false
	}
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		return "", false
	}
	return repo, true
}

func copyReferencedRepositories(blockType string, value pmdoc.VersionValueSpan) []string {
	switch {
	case blockType == "check" && value.Name == "ci_repo":
		if repo, valid := checkapply.RepoScope(value.Value); valid && repo != "" {
			return []string{repo}
		}
	case blockType == "check" && value.Name == "branches":
		var repos []string
		for _, entry := range strings.Fields(value.Value) {
			if repo, _, qualified := strings.Cut(entry, ":"); qualified {
				if owner, name, err := refs.SplitGitHubRepo(repo); err == nil {
					repos = append(repos, refs.ExternalRepo(owner, name))
				}
			}
		}
		return repos
	case blockType == "plan_task" && value.Name == "pull_request":
		if repo, ok := copyPullRequestRepo(value.Value); ok {
			return []string{repo}
		}
	}
	return nil
}

func eachPrivateDocumentText(ctx context.Context, pool *store.Pool, documents []string, read func(markdown string) error) error {
	for _, document := range documents {
		chain, err := versions.ReadChain(ctx, pool, document)
		if err != nil {
			return err
		}
		for _, version := range chain {
			if version.File || version.Err != nil {
				continue
			}
			if err := read(version.Text); err != nil {
				return fmt.Errorf("version %d of document %s: %w", version.Number, document, err)
			}
		}
		rows, err := pool.Query(ctx, `select text from document_block_texts where artifact_id = $1::uuid and text is not null`, document)
		if err != nil {
			return fmt.Errorf("read the block history of document %s: %w", document, err)
		}
		var recorded string
		if _, err := pgx.ForEachRow(rows, []any{&recorded}, func() error {
			_ = read(recorded)
			return nil
		}); err != nil {
			return fmt.Errorf("read the block history of document %s: %w", document, err)
		}
	}
	return nil
}

// privateDocumentSpans leaves out the parser's reason for a refusal: it can quote the line it
// refuses, and a Job's log keeps the error.
func privateDocumentSpans(markdown string) (pmdoc.VersionSpans, error) {
	spans, err := pmdoc.VersionSourceSpans(markdown)
	if err != nil {
		return spans, errors.New("its blocks do not read, for a reason that is left out here because it can quote the document")
	}
	return spans, nil
}

func privateDocumentRepositories(ctx context.Context, pool *store.Pool, privateProjects []string) (map[string]bool, error) {
	documents, err := privateVersionDocuments(ctx, pool, privateProjects)
	if err != nil {
		return nil, err
	}
	named := map[string]bool{}
	return named, eachPrivateDocumentText(ctx, pool, documents, func(markdown string) error {
		spans, err := privateDocumentSpans(markdown)
		if err != nil {
			return err
		}
		for _, typed := range spans.Typed {
			for _, value := range typed.Values {
				for _, repo := range copyReferencedRepositories(typed.Block.Type, value) {
					named[repo] = true
				}
			}
		}
		return nil
	})
}

const copyBranchDraws = 1024

type copyBranchTable struct {
	name    string
	columns []string
	json    map[string][]string
}

type copyBranches struct {
	public, values   map[string]bool
	projects, logins map[string]bool
	places           map[string]copyBranchPlace
	tables           []copyBranchTable
}

// copyBranchPlace is where a refusal says that a branch stands. A Job's log keeps the refusal, so it
// names a private branch by the place and the digest of the value there, never by the value.
type copyBranchPlace struct{ name, value string }

const copyBranchFind = "find a row by the digest of the value in that place, left(encode(sha256(convert_to('SEED:' || value, 'UTF8')), 'hex'), 12), where SEED is the copy's -scrub-seed"

func copyBranchDigest(seed uint64, value string) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d:%s", seed, value)))
}

func (b *copyBranches) add(place, value string, public bool) {
	_, branch, _, _ := splitCopyBranch(value)
	b.public[branch] = b.public[branch] || public
	first, held := b.places[branch]
	if !held || cmp.Or(strings.Compare(place, first.name), strings.Compare(value, first.value)) < 0 {
		b.places[branch] = copyBranchPlace{place, value}
	}
}

func (b *copyBranches) readDocuments(ctx context.Context, pool *store.Pool, documents []string, public bool) error {
	for _, document := range documents {
		if err := b.readDocument(ctx, pool, document, public); err != nil {
			return err
		}
	}
	return nil
}

func (b *copyBranches) readDocument(ctx context.Context, pool *store.Pool, document string, public bool) error {
	return eachPrivateDocumentText(ctx, pool, []string{document}, func(markdown string) error {
		if !strings.Contains(markdown, "branches") {
			return nil
		}
		spans, err := privateDocumentSpans(markdown)
		if err != nil {
			if public {
				return nil
			}
			return err
		}
		for _, typed := range spans.Typed {
			for _, value := range typed.Values {
				if typed.Block.Type != "check" || value.Name != "branches" {
					continue
				}
				for _, entry := range strings.Fields(value.Value) {
					if !copyBranchEntry(entry) {
						continue
					}
					if _, branch, qualified := strings.Cut(entry, ":"); qualified {
						entry = branch
					}
					b.add("a check of document "+document+" without its repository", entry, public)
				}
			}
		}
		return nil
	})
}

type copyBranchMap struct {
	*copyBranches
	images, sources map[string]string
}

func newCopyBranchMap(held *copyBranches) *copyBranchMap {
	return &copyBranchMap{copyBranches: held}
}

func (b *copyBranchMap) image(m copyVersionMaps, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if b.images == nil {
		if err := b.fill(m); err != nil {
			b.images = nil
			return "", err
		}
	}
	lead, branch, pull, sha := splitCopyBranch(value)
	image, held := b.images[branch]
	if !held {
		return "", fmt.Errorf("a branch, digest %s, is in no row and no document that the branch map was made from; %s", copyBranchDigest(m.seed, value)[:12], copyBranchFind)
	}
	if sha != "" {
		sha = m.ids.text(sha)
	}
	return lead + image + pull + sha, nil
}

func (b *copyBranchMap) fill(m copyVersionMaps) error {
	b.images, b.sources = map[string]string{}, map[string]string{}
	names := slices.Sorted(maps.Keys(b.public))
	for _, public := range []bool{true, false} {
		for _, branch := range names {
			if b.public[branch] != public {
				continue
			}
			image := m.names(branch)
			if !public && !copyStagingBranch.MatchString(branch) {
				image = b.madeUp(m, branch)
			}
			if err := b.give(m, branch, image); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *copyBranchMap) give(m copyVersionMaps, branch, image string) error {
	if _, held := b.public[image]; held && image != branch {
		return fmt.Errorf("%s would be copied under the name of another branch, %s; %s", b.at(m.seed, branch), b.at(m.seed, image), copyBranchFind)
	}
	if source, held := b.sources[image]; held {
		return fmt.Errorf("%s and %s would both be copied as %q; %s", b.at(m.seed, source), b.at(m.seed, branch), image, copyBranchFind)
	}
	if copyBranchName(branch) && !copyBranchName(image) {
		return fmt.Errorf("%s would be copied as %q, which names no branch; %s", b.at(m.seed, branch), image, copyBranchFind)
	}
	b.images[branch], b.sources[image] = image, branch
	return nil
}

func (b *copyBranchMap) at(seed uint64, branch string) string {
	place := b.places[branch]
	return fmt.Sprintf("the branch in %s, digest %s,", place.name, copyBranchDigest(seed, place.value)[:12])
}

func (b *copyBranchMap) madeUp(m copyVersionMaps, branch string) string {
	var image string
	for attempt := range copyBranchDraws {
		image = b.draw(m, branch, attempt)
		_, held := b.public[image]
		_, drawn := b.sources[image]
		if (!held || image == branch) && !drawn && (copyBranchName(image) || !copyBranchName(branch)) {
			break
		}
	}
	return image
}

func (b *copyBranchMap) draw(m copyVersionMaps, branch string, attempt int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d", copyBranchDigest(m.seed, branch), attempt))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	names := copyBranchName(branch)
	var out strings.Builder
	for at := 0; at < len(branch); {
		if end, image := b.identity(m, branch, at); names && end > at {
			out.WriteString(image)
			at = end
			continue
		}
		end := at
		for end < len(branch) && (copyAlnum(branch[end]) || branch[end] >= utf8.RuneSelf) {
			end++
		}
		if end == at {
			out.WriteByte(branch[at])
			at++
			continue
		}
		part := branch[at:end]
		made := part
		for made == part {
			made = syntheticLetters(len(part), rng)
		}
		out.WriteString(made)
		at = end
	}
	return out.String()
}

func (b *copyBranchMap) identity(m copyVersionMaps, branch string, at int) (int, string) {
	if id := copyIDNoWord.FindStringIndex(branch[at:]); id != nil && id[0] == 0 {
		return at + id[1], branch[at : at+id[1]]
	}
	if part, _, _ := strings.Cut(branch[at:], "/"); (at == 0 || branch[at-1] == '/') && b.logins[part] {
		return at + len(part), m.ids.text(part)
	}
	word := func(from int) int {
		for from < len(branch) && copyAlnum(branch[from]) {
			from++
		}
		return from
	}
	end := word(at)
	project, image := branch[at:end], ""
	for _, key := range m.keys {
		if key.old == project {
			image = key.new
		}
	}
	if tail := word(min(end+1, len(branch))); (image != "" || b.projects[project]) && text.IsIssueKey(branch[at:tail]) {
		return tail, cmp.Or(image, project) + branch[end:tail]
	}
	if image != "" {
		return end, image
	}
	return at, ""
}

var (
	copyQueueBranch   = regexp.MustCompile(`^(gh-readonly-queue/)(.+)(/pr-[1-9][0-9]*-)([0-9a-f]{40})$`)
	copyStagingBranch = regexp.MustCompile(`^(?:` + regexp.QuoteMeta(conflicts.GitHubStagingRefs) + `|` + regexp.QuoteMeta(conflicts.BuildStagingRefs) + `|` +
		regexp.QuoteMeta(conflicts.ShadowStagingRefs) + `)[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/[1-9][0-9]*$`)
)

// splitCopyBranch takes a merge group's head_ref apart: GitHub names it by its base branch, a pull
// request of the group and a commit.
func splitCopyBranch(value string) (lead, branch, pull, sha string) {
	branch = value
	if name, ref := strings.CutPrefix(value, "refs/heads/"); ref && name != "" {
		lead, branch = "refs/heads/", name
	}
	if group := copyQueueBranch.FindStringSubmatch(branch); group != nil {
		lead, branch, pull, sha = lead+group[1], group[2], group[3], group[4]
	}
	return lead, branch, pull, sha
}

// copyBranchPathSQL selects the strings at a path of object keys, and reads through an array at each
// step.
func copyBranchPathSQL(value, path string) string {
	return "select v #>> '{}' from jsonb_path_query(" + value + ", " + sqlLiteral("$."+path+"[*]") + ") v where jsonb_typeof(v) = 'string'"
}

func copyBranchValuesSQL(table, column string, paths ...string) []string {
	place, value := table+"."+column, "t."+quoteIdent(column)
	if len(paths) == 0 {
		return []string{"select " + sqlLiteral(place) + ", " + value}
	}
	var values []string
	for _, path := range paths {
		values = append(values, "select "+sqlLiteral(place+" at "+path)+", p.v from ("+copyBranchPathSQL(value, path)+") p(v)")
	}
	return values
}

const copyBranchAtSQL = `
create or replace function pg_temp.loadtest_branch_at(value jsonb, path text[]) returns jsonb
language plpgsql as $f$
begin
	if jsonb_typeof(value) = 'array' then
		return coalesce((select jsonb_agg(pg_temp.loadtest_branch_at(e.item, path) order by e.n) from jsonb_array_elements(value) with ordinality as e(item, n)), value);
	elsif cardinality(path) = 0 and jsonb_typeof(value) = 'string' then
		return coalesce((select to_jsonb(b.image) from pg_temp.loadtest_branches b where b.branch = value #>> '{}'), value);
	elsif cardinality(path) > 0 and jsonb_typeof(value) = 'object' and value ? path[1] then
		return jsonb_set(value, path[1:1], pg_temp.loadtest_branch_at(value->path[1], path[2:]));
	end if;
	return value;
end
$f$`

func readPublicBranches(ctx context.Context, pool *store.Pool, tables []copyIDTable, privateProjects []string) (*copyBranches, error) {
	held := &copyBranches{public: map[string]bool{}, values: map[string]bool{}, projects: map[string]bool{}, logins: map[string]bool{}, places: map[string]copyBranchPlace{}}
	name := func(table, column string, names map[string]bool) error {
		rows, err := pool.Query(ctx, fmt.Sprintf(`select distinct %[1]s from %[2]s where %[1]s <> ''`, quoteIdent(column), quoteIdent(table)))
		if err != nil {
			return fmt.Errorf("read the names in %s.%s: %w", table, column, err)
		}
		var value string
		if _, err := pgx.ForEachRow(rows, []any{&value}, func() error {
			names[value] = true
			return nil
		}); err != nil {
			return fmt.Errorf("read the names in %s.%s: %w", table, column, err)
		}
		return nil
	}
	read := func(table string, take func(place, value string, public bool), query string, args ...any) error {
		rows, err := pool.Query(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("read the branches that %s names: %w", table, err)
		}
		var place, value string
		var public bool
		if _, err := pgx.ForEachRow(rows, []any{&place, &value, &public}, func() error {
			take(place, value, public)
			return nil
		}); err != nil {
			return fmt.Errorf("read the branches that %s names: %w", table, err)
		}
		return nil
	}
	if err := name("projects", "key", held.projects); err != nil {
		return nil, err
	}
	carry := func(t copyIDTable, place copyBranchTable) error {
		var values []string
		for _, column := range place.columns {
			values = append(values, copyBranchValuesSQL(t.name, column)...)
		}
		for _, column := range slices.Sorted(maps.Keys(place.json)) {
			values = append(values, copyBranchValuesSQL(t.name, column, place.json[column]...)...)
		}
		if len(values) == 0 {
			return nil
		}
		held.tables = append(held.tables, place)
		public, args := "false", []any(nil)
		if owner := copyBranchOwners[t.name]; owner != "" {
			public, args = owner+" and "+t.public, []any{privateProjects}
		}
		return read(t.name, func(place, value string, public bool) {
			held.values[value] = true
			held.add(place, value, public)
		}, fmt.Sprintf(`select min(b.place), b.v, bool_or(%s) from %s t cross join lateral (%s) as b(place, v) where b.v <> '' group by b.v`,
			public, quoteIdent(t.name), strings.Join(values, " union all ")), args...)
	}
	for _, t := range tables {
		place := copyBranchTable{name: t.name, json: map[string][]string{}}
		for _, c := range t.columns {
			if copyBranchColumn(t.name, c.name) {
				place.columns = append(place.columns, c.name)
			}
			if paths := copyBranchPaths[t.name][c.name]; paths != nil {
				place.json[c.name] = paths
			}
			if c.name == "login" && !c.array {
				if err := name(t.name, "login", held.logins); err != nil {
					return nil, err
				}
			}
		}
		if err := carry(t, place); err != nil {
			return nil, err
		}
		if t.name == "events" {
			if err := read(t.name, held.add, `select min(b.place), b.v, true from events t
				cross join lateral (`+strings.Join(copyBranchValuesSQL("events", "payload", "branch", "lending.trunk"), " union all ")+`) as b(place, v)
				where t.type in ('architecture.synced', 'architecture.sync_failed', 'merge_window.stack_lending_changed') and b.v <> ''
				and `+copyProjectOwner+` and `+t.public+` group by b.v`, privateProjects); err != nil {
				return nil, err
			}
		}
	}
	private, err := privateVersionDocuments(ctx, pool, privateProjects)
	if err != nil {
		return nil, err
	}
	if err := held.readDocuments(ctx, pool, private, false); err != nil {
		return nil, err
	}
	public, err := publicBranchDocuments(ctx, pool, privateProjects)
	if err != nil {
		return nil, err
	}
	return held, held.readDocuments(ctx, pool, public, true)
}

func publicBranchDocuments(ctx context.Context, pool *store.Pool, privateProjects []string) ([]string, error) {
	private, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select t.artifact_id::text from (select id as artifact_id, project_key from artifacts where kind = 'doc') t
		where exists (select 1 from projects o where o.key = t.project_key) and not (`+private+`) and (
			exists (select 1 from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
				where v.artifact_id = t.artifact_id and (v.markdown like '%branches=%' or f.delta::text like '%branches=%'))
			or exists (select 1 from document_block_texts b where b.artifact_id = t.artifact_id and b.text like '%branches=%'))
		order by 1`, privateProjects)
	if err != nil {
		return nil, fmt.Errorf("list the public documents whose checks name branches: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the public documents whose checks name branches: %w", err)
	}
	return documents, nil
}

func (m copyVersionMaps) ciRepo(value string) string {
	repo, valid := checkapply.RepoScope(value)
	switch {
	case valid && repo == "":
		return value
	case valid:
		return m.names(value)
	}
	return copyUnreadableValue(m.seed, value, "")
}

func (m copyVersionMaps) branchEntries(value string) (string, error) {
	var out strings.Builder
	out.Grow(len(value))
	from := -1
	entry := func(to int) error {
		image, err := m.branchEntry(value[from:to])
		out.WriteString(image)
		from = -1
		return err
	}
	for at := 0; at < len(value); {
		r, size := utf8.DecodeRuneInString(value[at:])
		switch {
		case !unicode.IsSpace(r):
			if from < 0 {
				from = at
			}
		case from >= 0:
			if err := entry(at); err != nil {
				return "", err
			}
			fallthrough
		default:
			out.WriteString(value[at : at+size])
		}
		at += size
	}
	if from >= 0 {
		if err := entry(len(value)); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

func (m copyVersionMaps) branchEntry(entry string) (string, error) {
	if !copyBranchEntry(entry) {
		return copyUnreadableValue(m.seed, entry, "-"), nil
	}
	repo, branch, qualified := strings.Cut(entry, ":")
	if !qualified {
		branch = entry
	}
	image, err := m.branch(branch)
	if err != nil {
		return "", err
	}
	if qualified {
		image = m.names(repo) + ":" + image
	}
	if !copyBranchEntry(image) {
		return "", fmt.Errorf("an entry of a check's branches, digest %s, would be copied as one that names no branch; %s", copyBranchDigest(m.seed, entry)[:12], copyBranchFind)
	}
	return image, nil
}

func (m copyVersionMaps) branch(branch string) (string, error) {
	switch {
	case m.words != nil:
		m.words(m.names(branch))
		return branch, nil
	case m.branches != nil:
		return m.branches.image(m, branch)
	}
	return m.reference(branch), nil
}

func (m copyVersionMaps) writeBranches(ctx context.Context, tx pgx.Tx) error {
	var changed [][]any
	for _, value := range slices.Sorted(maps.Keys(m.branches.values)) {
		image, err := m.branches.image(m, value)
		if err != nil {
			return fmt.Errorf("map the branches the rows name: %w", err)
		}
		if image != value {
			changed = append(changed, []any{value, image})
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `create temp table loadtest_branches (branch text not null, image text not null) on commit drop`); err != nil {
		return fmt.Errorf("make the table of the copied branches: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_branches"}, []string{"branch", "image"}, pgx.CopyFromRows(changed)); err != nil {
		return fmt.Errorf("write the copied branches: %w", err)
	}
	for _, statement := range []string{`create index on pg_temp.loadtest_branches using hash (branch)`, `analyze pg_temp.loadtest_branches`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("prepare the table of the copied branches: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, copyBranchAtSQL); err != nil {
		return fmt.Errorf("make the write of a branch in a JSON value: %w", err)
	}
	for _, place := range m.branches.tables {
		table := place.name
		var sets, held, inputs []string
		for _, column := range place.columns {
			value := "t." + quoteIdent(column)
			moved := value + " in (select b.branch from pg_temp.loadtest_branches b)"
			sets = append(sets, fmt.Sprintf("%s = coalesce((select b.image from pg_temp.loadtest_branches b where b.branch = %s), %s)", quoteIdent(column), value, value))
			held = append(held, moved)
			if slices.Contains(copyBranchInputs[table], column) {
				inputs = append(inputs, moved)
			}
		}
		for _, column := range slices.Sorted(maps.Keys(place.json)) {
			value := "t." + quoteIdent(column)
			image := value
			for _, path := range place.json[column] {
				image = fmt.Sprintf("pg_temp.loadtest_branch_at(%s, string_to_array(%s, '.'))", image, sqlLiteral(path))
				held = append(held, fmt.Sprintf("exists (select 1 from (%s) p(v) join pg_temp.loadtest_branches b on b.branch = p.v)", copyBranchPathSQL(value, path)))
			}
			sets = append(sets, quoteIdent(column)+" = "+image)
		}
		switch table {
		case "pull_request_heads":
			sets = append(sets, "read_inputs_digest = case when t.read_inputs_digest is not null and ("+strings.Join(inputs, " or ")+") then '' else t.read_inputs_digest end")
		case "pull_request_texts":
			if _, err := tx.Exec(ctx, `update pull_request_heads h set read_inputs_digest = '' from pull_request_texts t
				where h.repo = t.repo and h.number = t.number and h.read_inputs_digest is not null and (`+strings.Join(inputs, " or ")+")"); err != nil {
				return fmt.Errorf("invalidate the read inputs of the heads whose texts' branches change: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("update %s t set %s where %s", quoteIdent(table), strings.Join(sets, ", "), strings.Join(held, " or "))); err != nil {
			return fmt.Errorf("write the copied branches of %s: %w", table, err)
		}
	}
	return nil
}
