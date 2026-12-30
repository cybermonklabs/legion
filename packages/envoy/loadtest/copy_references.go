package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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
	"pull_request_heads":             {"head_ref", "base_ref", "commit_keys_base", "base_sha_ref"},
	"pull_request_texts":             {"head_ref", "base_ref"},
	"pull_request_window_facts":      {"stack_base", "stack_base_ref", "conflicting_base_ref", "mergeable_base_ref"},
	"pull_request_window_files":      {"base_ref"},
	"spec_sources":                   {"branch"},

	"check_results":                     {"run_branch"},
	"repository_default_branches":       {"default_branch"},
	"workflow_task_carried_heads":       {"base_ref"},
	"workflow_task_pull_requests":       {"original_branch"},
	"workflow_task_readiness_base_tips": {"base_ref"},
}

var copyBranchPaths = map[string]map[string][]string{
	"merge_bot_groups":          {"verdicts": {"trunk", "default_branch"}},
	"pull_request_window_facts": {"github_readiness": {"base_ref", "rules.ref"}},
	"spec_check_results":        {"attestation": {"predicate.run.ref", "predicate.run.workflow_ref"}},

	"check_result_supersessions":          {"earlier_context": {"branch"}, "later_context": {"branch"}},
	"check_state_sets":                    {"pull_checks": {"pulls.branch"}},
	"workflow_task_carried_heads":         {"joined_approvals": {"verification_basis.branch"}},
	"workflow_task_github_readiness_owed": {"basis": {"0", "8", "13"}},
}

var copyEventBranches = []struct{ paths, types []string }{
	{[]string{"branch"}, []string{"architecture.synced", "architecture.sync_failed"}},
	{[]string{"lending.trunk"}, []string{"merge_window.stack_lending_changed"}},
	{[]string{"base"}, []string{"pull_request.finalized"}},
}

// copyBranchTriggers write the name that a branch had into another table when a row's branch changes.
// To them a new name is another branch, and in the copy it is the same one.
var copyBranchTriggers = []string{"owe_workflow_task_readiness_trunk"}

// copyMarkedBranches gives the paths in a column's JSON where the text rules, which run before the
// branch map exists, leave a mark for each branch.
func copyMarkedBranches(table, column, kind string) []string {
	if table != "events" {
		return copyBranchPaths[table][column]
	}
	for _, event := range copyEventBranches {
		if slices.Contains(event.types, kind) {
			return event.paths
		}
	}
	return nil
}

const copyIssueOwner = `exists (select 1 from issues o where o.key = t.issue_key)`

const copyProjectOwner = `exists (select 1 from projects o where o.key = t.project_key)`

// copyPullRequestOwner finds the issue of a row's pull request. No other owner makes the branches of
// a pull request public.
const copyPullRequestOwner = `exists (select 1 from pull_request_heads h join issues o on o.key = h.issue_key where h.repo = t.repo and h.number = t.number)`

// copyBranchOwners finds the owner of a table's row. Only a row whose owner is found, and which the
// table's private rule leaves out, is a row that production shows to everyone.
var copyBranchOwners = map[string]string{
	"architecture_sources": copyProjectOwner,
	"check_results":        copyIssueOwner,
	"check_state_sets":     copyIssueOwner,
	"events":               copyProjectOwner,
	"pull_request_heads":   copyPullRequestOwner,
	"pull_request_texts":   copyPullRequestOwner,
	"spec_check_results":   copyProjectOwner,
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
	name, rows string
	columns    []string
	json       map[string][]string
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
	b.stand(place, value)
	_, branch, _, _ := splitCopyBranch(value)
	b.public[branch] = b.public[branch] || public
}

func (b *copyBranches) stand(place, value string) {
	_, branch, _, _ := splitCopyBranch(value)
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
	seed            uint64
	images, sources map[string]string
	keyImages       map[string]copyRename
	loginImages     map[string]string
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
	b.seed = m.seed
	b.images, b.sources = map[string]string{}, map[string]string{}
	b.keyImages, b.loginImages = map[string]copyRename{}, map[string]string{}
	for key := range b.projects {
		b.keyImages[copyBranchDigest(m.seed, key)] = copyRename{old: key, new: key}
	}
	for _, key := range m.keys {
		b.keyImages[copyBranchDigest(m.seed, key.old)] = key
	}
	for login := range b.logins {
		b.loginImages[copyBranchDigest(m.seed, login)] = m.ids.text(login)
	}
	marks := map[string]copyBranchForm{}
	for value, public := range b.values {
		_, branch, _, _ := splitCopyBranch(value)
		if form, marked := readCopyBranchMark(m.seed, branch); marked {
			marks[branch] = form
		} else {
			b.public[branch] = b.public[branch] || public
		}
	}
	names, drawn := slices.Sorted(maps.Keys(b.public)), map[string]string{}
	for _, public := range []bool{true, false} {
		for _, branch := range names {
			if b.public[branch] != public {
				continue
			}
			form := copyBranchFormOf(m.seed, branch)
			image := m.names(branch)
			if !public && !copyStagingBranch.MatchString(branch) {
				image = b.madeUp(form)
			}
			if err := b.give(branch, form, image); err != nil {
				return err
			}
			drawn[form.Source] = image
		}
	}
	for _, mark := range slices.Sorted(maps.Keys(marks)) {
		if image, held := drawn[marks[mark].Source]; held {
			b.images[mark] = image
		} else if err := b.give(mark, marks[mark], b.madeUp(marks[mark])); err != nil {
			return err
		}
	}
	return nil
}

func (b *copyBranchMap) give(branch string, form copyBranchForm, image string) error {
	if _, held := b.public[image]; held && copyBranchDigest(b.seed, image) != form.Source {
		return fmt.Errorf("%s would be copied under the name of another branch, %s; %s", b.at(branch), b.at(image), copyBranchFind)
	}
	if source, held := b.sources[image]; held {
		return fmt.Errorf("%s and %s would both be copied as %q; %s", b.at(source), b.at(branch), image, copyBranchFind)
	}
	if form.Branch && !copyBranchName(image) {
		return fmt.Errorf("%s would be copied as %q, which names no branch; %s", b.at(branch), image, copyBranchFind)
	}
	b.images[branch], b.sources[image] = image, branch
	return nil
}

func (b *copyBranchMap) at(branch string) string {
	place := b.places[branch]
	return fmt.Sprintf("the branch in %s, digest %s,", place.name, copyBranchDigest(b.seed, place.value)[:12])
}

func (b *copyBranchMap) madeUp(form copyBranchForm) string {
	var image string
	for attempt := range copyBranchDraws {
		image = b.draw(form, attempt)
		_, held := b.public[image]
		_, drawn := b.sources[image]
		if (!held || copyBranchDigest(b.seed, image) == form.Source) && !drawn && (copyBranchName(image) || !form.Branch) {
			break
		}
	}
	return image
}

func (b *copyBranchMap) draw(form copyBranchForm, attempt int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d", form.Source, attempt))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	var out strings.Builder
	for at := 0; at < len(form.Parts); at++ {
		part := form.Parts[at]
		login, person := b.loginImages[part.Path]
		key, project := b.keyImages[part.Word]
		switch {
		case part.Length == 0:
			out.WriteString(part.Literal)
		case form.Branch && person:
			out.WriteString(login)
			for at+1 < len(form.Parts) && form.Parts[at+1].Literal != "/" {
				at++
			}
		case form.Branch && project && at+2 < len(form.Parts) && form.Parts[at+2].Number != "":
			out.WriteString(key.new + "-" + form.Parts[at+2].Number)
			at += 2
		case form.Branch && project && key.new != key.old:
			out.WriteString(key.new)
		default:
			made := syntheticLetters(part.Length, rng)
			for copyBranchDigest(b.seed, made) == part.Word {
				made = syntheticLetters(part.Length, rng)
			}
			out.WriteString(made)
		}
	}
	return out.String()
}

type copyBranchPart struct {
	Literal string `json:"l,omitempty"`
	Length  int    `json:"n,omitempty"`
	Word    string `json:"w,omitempty"`
	Path    string `json:"p,omitempty"`
	Number  string `json:"i,omitempty"`
}

// copyBranchForm is what a name is drawn from: the digest of the branch, and of each part whether it
// is an identity, told by its digest. It holds no word of the branch, so a private event can keep it
// in the branch's place until the made-up keys and logins exist.
type copyBranchForm struct {
	Source string           `json:"s"`
	Branch bool             `json:"b,omitempty"`
	Parts  []copyBranchPart `json:"t"`
}

func copyBranchFormOf(seed uint64, branch string) copyBranchForm {
	form := copyBranchForm{Source: copyBranchDigest(seed, branch), Branch: copyBranchName(branch)}
	before := ""
	for at := 0; at < len(branch); {
		if id := copyIDNoWord.FindStringIndex(branch[at:]); form.Branch && id != nil && id[0] == 0 {
			form.Parts = append(form.Parts, copyBranchPart{Literal: branch[at : at+id[1]]})
			at, before = at+id[1], ""
			continue
		}
		end := at
		for end < len(branch) && (copyAlnum(branch[end]) || branch[end] >= utf8.RuneSelf) {
			end++
		}
		if end == at {
			form.Parts = append(form.Parts, copyBranchPart{Literal: branch[at : at+1]})
			before += branch[at : at+1]
			at++
			continue
		}
		part := copyBranchPart{Length: end - at, Word: copyBranchDigest(seed, branch[at:end])}
		if at == 0 || branch[at-1] == '/' {
			path, _, _ := strings.Cut(branch[at:], "/")
			part.Path = copyBranchDigest(seed, path)
		}
		if text.IsIssueKey(before + branch[at:end]) {
			part.Number = branch[at:end]
		}
		form.Parts = append(form.Parts, part)
		before = branch[at:end]
		at = end
	}
	return form
}

// copyBranchMarkLead opens the mark that stands for a private event's branch. Git refuses a colon in
// a ref's name (git check-ref-format), and a mark ends in a digest of itself and the seed, so
// neither a branch nor a text that looks like a mark reads as one.
const copyBranchMarkLead = "branch:"

var copyBranchMarkRE = regexp.MustCompile(copyBranchMarkLead + `[0-9a-f]+:[0-9a-f]{64}`)

func copyBranchMark(seed uint64, value string) string {
	lead, branch, pull, sha := splitCopyBranch(value)
	if _, marked := readCopyBranchMark(seed, branch); marked || value == "" {
		return value
	}
	if file := copyWorkflowFile.FindStringSubmatch(lead); file != nil {
		made := func(name string) string { return copyUnreadableValue(seed, name, "") }
		lead = made(file[1]) + "/" + made(file[2]) + "/.github/workflows/" + made(file[3]) + "@" + lead[len(file[0]):]
	}
	form, _ := json.Marshal(copyBranchFormOf(seed, branch))
	mark := copyBranchMarkLead + hex.EncodeToString(form)
	return lead + mark + ":" + copyBranchDigest(seed, mark) + pull + sha
}

func readCopyBranchMark(seed uint64, mark string) (copyBranchForm, bool) {
	var form copyBranchForm
	at := strings.LastIndexByte(mark, ':')
	if at < len(copyBranchMarkLead) || !strings.HasPrefix(mark, copyBranchMarkLead) || mark[at+1:] != copyBranchDigest(seed, mark[:at]) {
		return form, false
	}
	raw, err := hex.DecodeString(mark[len(copyBranchMarkLead):at])
	return form, err == nil && json.Unmarshal(raw, &form) == nil
}

// copyWorkflowFile is what a run's workflow_ref puts before the ref that GitHub read the workflow at.
var copyWorkflowFile = regexp.MustCompile(`^([^@/]+)/([^@/]+)/\.github/workflows/([^@/]+)@`)

var (
	copyQueueBranch   = regexp.MustCompile(`^(gh-readonly-queue/)(.+)(/pr-[1-9][0-9]*-)([0-9a-f]{40})$`)
	copyStagingBranch = regexp.MustCompile(`^(?:` + regexp.QuoteMeta(conflicts.GitHubStagingRefs) + `|` + regexp.QuoteMeta(conflicts.BuildStagingRefs) + `|` +
		regexp.QuoteMeta(conflicts.ShadowStagingRefs) + `)[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/[1-9][0-9]*$`)
)

// splitCopyBranch takes a merge group's head_ref apart: GitHub names it by its base branch, a pull
// request of the group and a commit.
func splitCopyBranch(value string) (lead, branch, pull, sha string) {
	lead = copyWorkflowFile.FindString(value)
	branch = value[len(lead):]
	if name, ref := strings.CutPrefix(branch, "refs/heads/"); ref && name != "" {
		lead, branch = lead+"refs/heads/", name
	}
	if group := copyQueueBranch.FindStringSubmatch(branch); group != nil {
		lead, branch, pull, sha = lead+group[1], group[2], group[3], group[4]
	}
	return lead, branch, pull, sha
}

// copyBranchPathSQL selects the strings at a path. A step is the key of an object, read through an
// array too, or the place of an item in an array.
func copyBranchPathSQL(value, path string) string {
	steps := "$"
	for step := range strings.SplitSeq(path, ".") {
		if scrubNumberRE.MatchString(step) {
			steps += "[" + step + "]"
		} else {
			steps += "." + step
		}
	}
	return "select v #>> '{}' from jsonb_path_query(" + value + ", " + sqlLiteral(steps+"[*]") + ") v where jsonb_typeof(v) = 'string'"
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
	if jsonb_typeof(value) = 'array' and path[1] ~ '^[0-9]+$' then
		return coalesce(jsonb_set(value, path[1:1], pg_temp.loadtest_branch_at(value->path[1]::int, path[2:])), value);
	elsif jsonb_typeof(value) = 'array' then
		return coalesce((select jsonb_agg(pg_temp.loadtest_branch_at(e.item, path) order by e.n) from jsonb_array_elements(value) with ordinality as e(item, n)), value);
	elsif cardinality(path) = 0 and jsonb_typeof(value) = 'string' then
		return coalesce((select to_jsonb(b.image) from pg_temp.loadtest_branches b where b.branch = value #>> '{}'), value);
	elsif cardinality(path) > 0 and jsonb_typeof(value) = 'object' and value ? path[1] then
		return jsonb_set(value, path[1:1], pg_temp.loadtest_branch_at(value->path[1], path[2:]));
	end if;
	return value;
end
$f$`

func readPublicBranches(ctx context.Context, pool *store.Pool, tables []copyIDTable, byTable map[string][]copyRepoColumn, privateProjects []string) (*copyBranches, error) {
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
		rows, err := pool.Query(ctx, fmt.Sprintf(`select min(b.place), b.v, bool_or(%s) from %s t cross join lateral (%s) as b(place, v) where %s and b.v <> '' group by b.v`,
			public, quoteIdent(t.name), strings.Join(values, " union all "), place.rows), args...)
		if err != nil {
			return fmt.Errorf("read the branches that %s names: %w", t.name, err)
		}
		var first, value string
		var shown bool
		if _, err := pgx.ForEachRow(rows, []any{&first, &value, &shown}, func() error {
			held.values[value] = held.values[value] || shown
			held.stand(first, value)
			return nil
		}); err != nil {
			return fmt.Errorf("read the branches that %s names: %w", t.name, err)
		}
		return nil
	}
	for _, t := range tables {
		place := copyBranchTable{name: t.name, rows: "true", json: map[string][]string{}}
		for _, c := range byTable[t.name] {
			if copyBranchColumn(t.name, c.name) {
				place.columns = append(place.columns, c.name)
			}
			if paths := copyBranchPaths[t.name][c.name]; paths != nil {
				place.json[c.name] = paths
			}
		}
		for _, c := range t.columns {
			if c.name == "login" && !c.array {
				if err := name(t.name, "login", held.logins); err != nil {
					return nil, err
				}
			}
		}
		if err := carry(t, place); err != nil {
			return nil, err
		}
		if t.name != "events" {
			continue
		}
		for _, event := range copyEventBranches {
			types := make([]string, len(event.types))
			for i, eventType := range event.types {
				types[i] = sqlLiteral(eventType)
			}
			if err := carry(t, copyBranchTable{name: t.name, rows: "t.type in (" + strings.Join(types, ", ") + ")", json: map[string][]string{"payload": event.paths}}); err != nil {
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

func (m copyVersionMaps) checkBranchMarks(ctx context.Context, tx pgx.Tx) error {
	for _, place := range m.branches.tables {
		for _, column := range slices.Sorted(maps.Keys(place.json)) {
			if !slices.Contains(copyRules[place.name].TextCols, column) {
				continue
			}
			rows, err := tx.Query(ctx, fmt.Sprintf(`select t.%[1]s::text from %[2]s t where %[3]s and strpos(t.%[1]s::text, $1) > 0`,
				quoteIdent(column), quoteIdent(place.name), place.rows), copyBranchMarkLead)
			if err != nil {
				return fmt.Errorf("read the rows of %s that hold the mark of a branch: %w", place.name, err)
			}
			var held string
			left := 0
			if _, err := pgx.ForEachRow(rows, []any{&held}, func() error {
				if slices.ContainsFunc(copyBranchMarkRE.FindAllString(held, -1), func(mark string) bool {
					_, marked := readCopyBranchMark(m.seed, mark)
					return marked
				}) {
					left++
				}
				return nil
			}); err != nil {
				return fmt.Errorf("read the rows of %s that hold the mark of a branch: %w", place.name, err)
			}
			if left > 0 {
				return fmt.Errorf("%d rows still hold the mark of a branch in %s.%s, which the branch map gave no name", left, place.name, column)
			}
		}
	}
	return nil
}

func (m copyVersionMaps) nameBranches(ctx context.Context, tx pgx.Tx) error {
	changed := map[string]string{}
	for _, value := range slices.Sorted(maps.Keys(m.branches.values)) {
		image, err := m.branches.image(m, value)
		if err != nil {
			return fmt.Errorf("map the branches the rows name: %w", err)
		}
		if image != value {
			changed[value] = image
		}
	}
	resume, err := pauseTriggers(ctx, tx, copyBranchTriggers, nil)
	if err != nil {
		return err
	}
	if err := m.writeBranches(ctx, tx, m.branches.tables, changed); err != nil {
		return err
	}
	if err := resume(); err != nil {
		return err
	}
	return m.checkBranchMarks(ctx, tx)
}

// restoreBranchPaths names the branches in the JSON places again. The id rule reads those places as
// text, and it replaces a word there that no public id column holds, though a public event or
// document shows the whole branch.
func (m copyVersionMaps) restoreBranchPaths(ctx context.Context, tx pgx.Tx) error {
	changed, err := m.restoredBranches()
	if err != nil {
		return err
	}
	var places []copyBranchTable
	for _, place := range m.branches.tables {
		paths := maps.Clone(place.json)
		maps.DeleteFunc(paths, func(column string, _ []string) bool { return slices.Contains(copyRules[place.name].TextCols, column) })
		if len(paths) > 0 {
			places = append(places, copyBranchTable{name: place.name, rows: place.rows, json: paths})
		}
	}
	return m.writeBranches(ctx, tx, places, changed)
}

// restoredBranches gives the name of each text that the id rule can leave in a JSON place. The rule
// gives no two words one image, so two names read alike there only where a public branch already
// holds a word that the rule made up.
func (m copyVersionMaps) restoredBranches() (map[string]string, error) {
	names, sources := map[string]string{}, map[string]string{}
	for _, value := range slices.Sorted(maps.Keys(m.branches.values)) {
		name, err := m.branches.image(m, value)
		if err != nil {
			return nil, fmt.Errorf("map the branches the rows name: %w", err)
		}
		stands := m.ids.text(name)
		if first, held := names[stands]; held && first != name {
			_, branch, _, _ := splitCopyBranch(value)
			_, other, _, _ := splitCopyBranch(sources[stands])
			return nil, fmt.Errorf("%s and %s would read alike in a JSON place; %s", m.branches.at(other), m.branches.at(branch), copyBranchFind)
		}
		names[stands], sources[stands] = name, value
	}
	maps.DeleteFunc(names, func(stands, name string) bool { return stands == name })
	return names, nil
}

func (m copyVersionMaps) writeBranches(ctx context.Context, tx pgx.Tx, places []copyBranchTable, changed map[string]string) error {
	if len(changed) == 0 {
		return nil
	}
	var rows [][]any
	for _, branch := range slices.Sorted(maps.Keys(changed)) {
		rows = append(rows, []any{branch, changed[branch]})
	}
	if _, err := tx.Exec(ctx, `create temp table loadtest_branches (branch text not null, image text not null) on commit drop`); err != nil {
		return fmt.Errorf("make the table of the copied branches: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_branches"}, []string{"branch", "image"}, pgx.CopyFromRows(rows)); err != nil {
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
	for _, place := range places {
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
		if _, err := tx.Exec(ctx, fmt.Sprintf("update %s t set %s where %s and (%s)", quoteIdent(table), strings.Join(sets, ", "), place.rows, strings.Join(held, " or "))); err != nil {
			return fmt.Errorf("write the copied branches of %s: %w", table, err)
		}
	}
	if _, err := tx.Exec(ctx, `drop table pg_temp.loadtest_branches`); err != nil {
		return fmt.Errorf("drop the table of the copied branches: %w", err)
	}
	return nil
}
