package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var copyBranchColumns = map[string][]string{
	"pull_request_heads":          {"head_ref", "base_ref", "base_sha_ref", "commit_keys_base"},
	"pull_request_texts":          {"head_ref", "base_ref"},
	"workflow_task_pull_requests": {"original_branch"},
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

func privateDocumentRepositories(ctx context.Context, pool *store.Pool, privateProjects []string) (map[string]bool, error) {
	documents, err := privateVersionDocuments(ctx, pool, privateProjects)
	if err != nil {
		return nil, err
	}
	named := map[string]bool{}
	return named, eachPrivateDocumentText(ctx, pool, documents, func(markdown string) error {
		spans, err := pmdoc.VersionSourceSpans(markdown)
		if err != nil {
			return fmt.Errorf("read its blocks: %w", err)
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

type copyBranchMap struct {
	public          map[string]bool
	images, sources map[string]string
}

func newCopyBranchMap(public map[string]bool) *copyBranchMap {
	return &copyBranchMap{public: public, images: map[string]string{}, sources: map[string]string{}}
}

func (b *copyBranchMap) image(m copyVersionMaps, branch string) (string, error) {
	if branch == "" {
		return "", nil
	}
	if image, held := b.images[branch]; held {
		return image, nil
	}
	image := m.names(branch)
	if !b.public[branch] {
		image = m.ids.text(image)
	}
	if source, held := b.sources[image]; held {
		return "", fmt.Errorf("the branches %q and %q would both be copied as %q", source, branch, image)
	}
	if copyBranchName(branch) && !copyBranchName(image) {
		return "", fmt.Errorf("the branch %q would be copied as %q, which names no branch", branch, image)
	}
	b.images[branch], b.sources[image] = image, branch
	return image, nil
}

func readPublicBranches(ctx context.Context, pool *store.Pool, tables []copyIDTable, privateProjects []string) (map[string]bool, error) {
	public := map[string]bool{}
	for _, t := range tables {
		columns := copyBranchColumns[t.name]
		if len(columns) == 0 {
			continue
		}
		values := make([]string, len(columns))
		for i, column := range columns {
			values[i] = "t." + quoteIdent(column)
		}
		where, args := "true", []any(nil)
		if t.holds {
			where, args = t.public, []any{privateProjects}
		}
		rows, err := pool.Query(ctx, fmt.Sprintf(`select distinct v from %s t cross join lateral unnest(array[%s]) as b(v) where v <> '' and %s`,
			quoteIdent(t.name), strings.Join(values, ", "), where), args...)
		if err != nil {
			return nil, fmt.Errorf("read the branches public rows of %s name: %w", t.name, err)
		}
		var branch string
		if _, err := pgx.ForEachRow(rows, []any{&branch}, func() error {
			public[branch] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the branches public rows of %s name: %w", t.name, err)
		}
	}
	return public, nil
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
		return "", fmt.Errorf("the branches entry %q would be copied as %q, which names no branch", entry, image)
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
	for _, table := range slices.Sorted(maps.Keys(copyBranchColumns)) {
		columns := copyBranchColumns[table]
		quoted := make([]string, len(columns))
		for i, column := range columns {
			quoted[i] = quoteIdent(column)
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`select repo, number, %s from %s`, strings.Join(quoted, ", "), quoteIdent(table)))
		if err != nil {
			return fmt.Errorf("read the branches of %s: %w", table, err)
		}
		var changes [][]any
		var repo string
		var number int
		held := make([]*string, len(columns))
		dest := []any{&repo, &number}
		for i := range held {
			dest = append(dest, &held[i])
		}
		if _, err := pgx.ForEachRow(rows, dest, func() error {
			row := []any{repo, number}
			changed := false
			for i, branch := range held {
				if branch == nil {
					row = append(row, nil)
					continue
				}
				image, err := m.branches.image(m, *branch)
				if err != nil {
					return fmt.Errorf("%s.%s of %s#%d: %w", table, columns[i], repo, number, err)
				}
				changed = changed || image != *branch
				row = append(row, image)
			}
			if changed {
				changes = append(changes, row)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("map the branches of %s: %w", table, err)
		}
		if len(changes) == 0 {
			continue
		}
		temp := "loadtest_branches_" + table
		defs := []string{"repo text", "number integer"}
		names := []string{"repo", "number"}
		var sets, inputs []string
		for _, column := range columns {
			defs = append(defs, quoteIdent(column)+" text")
			names = append(names, column)
			sets = append(sets, fmt.Sprintf("%[1]s = x.%[1]s", quoteIdent(column)))
			if slices.Contains(copyBranchInputs[table], column) {
				inputs = append(inputs, fmt.Sprintf("t.%[1]s is distinct from x.%[1]s", quoteIdent(column)))
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("create temp table %s (%s) on commit drop", quoteIdent(temp), strings.Join(defs, ", "))); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{temp}, names, pgx.CopyFromRows(changes)); err != nil {
			return fmt.Errorf("write the copied branches of %s: %w", table, err)
		}
		changed := strings.Join(inputs, " or ")
		switch table {
		case "pull_request_heads":
			sets = append(sets, "read_inputs_digest = case when t.read_inputs_digest is not null and ("+changed+") then '' else t.read_inputs_digest end")
		case "pull_request_texts":
			if _, err := tx.Exec(ctx, fmt.Sprintf(`update pull_request_heads h set read_inputs_digest = ''
				from pg_temp.%s x join pull_request_texts t on t.repo = x.repo and t.number = x.number
				where h.repo = x.repo and h.number = x.number and h.read_inputs_digest is not null and (%s)`, quoteIdent(temp), changed)); err != nil {
				return fmt.Errorf("invalidate the read inputs of the heads whose texts' branches change: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`update %s t set %s from pg_temp.%s x where t.repo = x.repo and t.number = x.number`,
			quoteIdent(table), strings.Join(sets, ", "), quoteIdent(temp))); err != nil {
			return fmt.Errorf("write the copied branches of %s: %w", table, err)
		}
	}
	return nil
}
