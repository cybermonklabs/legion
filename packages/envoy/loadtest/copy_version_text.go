package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var copyVersionTextColumns = map[string]string{
	"artifact_versions":      "markdown",
	"artifact_version_forms": "delta",
	"document_block_texts":   "text",
}

func scrubbedTextCols(table string, rule copyTableRule) []string {
	return slices.DeleteFunc(slices.Clone(rule.TextCols), func(col string) bool {
		return copyVersionTextColumns[table] == col || copyBranchColumn(table, col)
	})
}

const copyImageDraws = 64

type copyVersionMaps struct {
	ids         *copyPrivateIDs
	repos, keys []copyRename
	seed        uint64
	words       func(string)
	roles       func(string)
	branches    *copyBranchMap
}

func (m copyVersionMaps) names(s string) string {
	return copyKeyNameForm.renameIn(copyRepoNameForm.renameIn(s, m.repos), m.keys)
}

func (m copyVersionMaps) reference(s string) string {
	s = m.names(s)
	switch {
	case m.words != nil:
		m.words(s)
	case m.ids != nil:
		s = m.ids.text(s)
	}
	return s
}

func (m copyVersionMaps) actor(s string) string {
	s = m.names(s)
	switch {
	case m.words != nil:
		m.words(s)
	case m.ids != nil:
		if out, _, err := m.ids.json(s); err == nil {
			return out
		}
		return m.ids.text(s)
	}
	return s
}

func (m copyVersionMaps) role(id string) string {
	if image, _ := (copyKept{fields: map[string]copyKeptField{"role": copyRoleKept}, seed: m.seed}).value("role", id); image != id && m.roles != nil {
		m.roles(id)
	}
	return m.reference(id)
}

func (m copyVersionMaps) steps(value string) string {
	words := strings.Split(value, " ")
	for index, word := range words {
		if word != "" {
			words[index] = copyPlanStepRoles(word, m.seed)
		}
	}
	return m.reference(strings.Join(words, " "))
}

func (m copyVersionMaps) blockReferences(value string) string {
	written := strings.Split(value, " ")
	for index, reference := range written {
		if reference != "" {
			written[index] = m.blockReference(reference)
		}
	}
	return strings.Join(written, " ")
}

func (m copyVersionMaps) blockReference(reference string) string {
	head, fragment, cut := strings.Cut(reference, "#")
	head = m.reference(head)
	if !cut {
		return head
	}
	encoded, block := strings.CutPrefix(fragment, "b-")
	pin := ""
	if at := strings.IndexByte(encoded, '@'); block && at >= 0 {
		encoded, pin = encoded[:at], encoded[at:]
	}
	id, err := url.PathUnescape(encoded)
	if !block || err != nil {
		return head + "#" + m.reference(fragment)
	}
	if mapped := m.reference(id); mapped != id {
		encoded = text.EncodeBlockID(mapped)
	}
	return head + "#b-" + encoded + pin
}

func (m copyVersionMaps) value(blockType string, value pmdoc.VersionValueSpan, attribute pmdoc.BlockAttributeSchema, declared bool) (string, bool, error) {
	switch {
	case value.Name == pmdoc.BlockIDAttr && blockType == "plan_role":
		return m.role(value.Value), true, nil
	case value.Name == pmdoc.BlockIDAttr:
		return m.reference(value.Value), true, nil
	case blockType == "plan_role" && (value.Name == "type" || value.Name == "model"):
		return m.reference(value.Value), true, nil
	case blockType == "plan_task" && value.Name == "steps":
		return m.steps(value.Value), true, nil
	case blockType == "check" && value.Name == "ci_repo":
		return m.ciRepo(value.Value), true, nil
	case blockType == "check" && value.Name == "branches":
		branches, err := m.branchEntries(value.Value)
		return branches, true, err
	case blockType == "plan_task" && value.Name == "pull_request":
		if _, ok := copyPullRequestRepo(value.Value); ok {
			return m.names(value.Value), true, nil
		}
		return "", false, nil
	case !declared:
		return "", false, nil
	case attribute.Kind == pmdoc.BlockAttributeActor:
		return m.actor(value.Value), true, nil
	case attribute.Kind == pmdoc.BlockAttributeBlockList:
		return m.blockReferences(value.Value), true, nil
	case directiveValueNamesIDs(attribute):
		return m.reference(value.Value), true, nil
	}
	return "", false, nil
}

func (m copyVersionMaps) collect(markdown string) error {
	spans, err := pmdoc.VersionSourceSpans(markdown)
	if err != nil {
		return errDocumentUnread
	}
	for _, typed := range spans.Typed {
		attributes, _ := pmdoc.BlockTypeAttributes(typed.Block.Type)
		for _, value := range typed.Values {
			attribute, declared := attributes.Lookup(value.Name)
			if _, _, err := m.value(typed.Block.Type, value, attribute, declared); err != nil {
				return err
			}
		}
	}
	for _, mark := range spans.Marks {
		for _, value := range mark.Values {
			if copyMarkIdentities[value.Name] {
				m.reference(value.Value)
			}
		}
	}
	return nil
}

// errDocumentUnread leaves out the parser's reason: it can quote the document, and a Job's log keeps
// the error.
var errDocumentUnread = errors.New("its blocks do not read; the parser's reason can quote the document, so it is left out")

var (
	copyMarkIdentities = map[string]bool{"data-id": true, "data-by": true}
	copyMarkWords      = map[string][]string{
		"data-proof":    {"comment", "suggestion"},
		"data-dispatch": {"ask"},
		"data-kind":     {"insert", "delete", "replace"},
	}
)

func (m copyVersionMaps) versionWords(ctx context.Context, pool *store.Pool, documents []string) error {
	return eachPrivateDocumentText(ctx, pool, documents, m.collect)
}

func (x *copyPrivateIDs) keepRoles(roles map[string]bool) {
	kept := copyKept{fields: map[string]copyKeptField{"role": copyRoleKept}, seed: x.seed}
	images := make(map[string]string, len(roles))
	for role := range roles {
		image, _ := kept.value("role", role)
		images[role] = x.text(image)
	}
	x.roles = images
	x.roleOrder = slices.SortedFunc(maps.Keys(images), func(a, b string) int { return len(b) - len(a) })
}

func privateVersionDocuments(ctx context.Context, pool *store.Pool, privateProjects []string) ([]string, error) {
	where, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select t.artifact_id::text from (select id as artifact_id from artifacts) t where `+where+` order by t.artifact_id`, privateProjects)
	if err != nil {
		return nil, fmt.Errorf("list the private documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the private documents: %w", err)
	}
	return documents, nil
}

var copyVersionNamesSQL = `
create or replace function pg_temp.loadtest_version_names(p_id uuid, keys text[], repos text[]) returns boolean
language plpgsql as $f$
declare
	held text;
begin
	select ` + versions.TextOf("v") + ` into held from public.artifact_versions v where v.id = p_id;
	return coalesce(held like any(keys) or held ilike any(repos), false);
exception when data_corrupted or character_not_in_repertoire then
	return false;
end
$f$`

func (m copyVersionMaps) publicDocuments(ctx context.Context, tx pgx.Tx, privateProjects []string) ([]string, error) {
	var keys, repos []string
	for _, rename := range m.keys {
		keys = append(keys, "%"+rename.old+"%")
	}
	for _, rename := range m.repos {
		repos = append(repos, "%"+rename.old+"%")
	}
	if len(keys)+len(repos) == 0 {
		return nil, nil
	}
	where, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, copyVersionNamesSQL); err != nil {
		return nil, fmt.Errorf("make the read of the versions that name a private key or repository: %w", err)
	}
	rows, err := tx.Query(ctx, `select t.artifact_id::text from (select id as artifact_id from artifacts) t
		where not (`+where+`) and (exists (
			select 1 from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = t.artifact_id
			   and (f.delta::text like any($2::text[]) or f.delta::text ilike any($3::text[])
			        or pg_temp.loadtest_version_names(v.id, $2::text[], $3::text[])))
		  or exists (select 1 from document_block_texts b where b.artifact_id = t.artifact_id
			   and (b.text like any($2::text[]) or b.text ilike any($3::text[]))))
		order by 1`, privateProjects, keys, repos)
	if err != nil {
		return nil, fmt.Errorf("list the public documents that name a private key or repository: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the public documents that name a private key or repository: %w", err)
	}
	return documents, nil
}

func (m copyVersionMaps) rewrite(ctx context.Context, pool *store.Pool, tx pgx.Tx, private, privateProjects []string) ([]string, error) {
	var reviews []copyReviewSum
	for _, document := range private {
		_, held, err := m.rewriteDocument(ctx, pool, tx, document, true)
		if err != nil {
			return nil, err
		}
		reviews = append(reviews, held...)
	}
	public, err := m.publicDocuments(ctx, tx, privateProjects)
	if err != nil {
		return nil, err
	}
	var moved []string
	for _, document := range public {
		changed, held, err := m.rewriteDocument(ctx, pool, tx, document, false)
		if err != nil {
			return nil, err
		}
		reviews = append(reviews, held...)
		if changed {
			moved = append(moved, document)
		}
	}
	if err := writeReviewSums(ctx, tx, reviews); err != nil {
		return nil, err
	}
	if len(moved) == 0 {
		return nil, nil
	}
	if err := rebuildDeltaSearch(ctx, tx, "t.artifact_id = any($1::uuid[])", moved); err != nil {
		return nil, fmt.Errorf("public documents: %w", err)
	}
	rows, err := tx.Query(ctx, `select id::text from artifacts where kind = 'doc' and id = any($1::uuid[]) order by 1`, moved)
	if err != nil {
		return nil, fmt.Errorf("read the kinds of the rewritten public documents: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (m copyVersionMaps) rewriteDocument(ctx context.Context, pool *store.Pool, tx pgx.Tx, document string, private bool) (bool, []copyReviewSum, error) {
	chain, err := versions.ReadChain(ctx, pool, document)
	if err != nil {
		return false, nil, err
	}
	d := newCopyDocumentText(m, document, private)
	history := copyHistory{document: document, text: d, before: map[int]versions.Stored{}, after: map[int]versions.Stored{}, blocks: map[copyHistoryVersion]map[string]string{}}
	texts := map[int]string{}
	moved := false
	for _, version := range chain {
		if version.File || version.Err != nil {
			continue
		}
		copied, err := d.version(version.Text)
		if err != nil {
			return false, nil, fmt.Errorf("version %d of document %s: %w", version.Number, document, err)
		}
		texts[version.Number] = copied
		moved = moved || copied != version.Text
		history.before[version.Number] = version.Stored
		after := version.Stored
		after.Text = copied
		history.after[version.Number] = after
	}
	if err := versions.WriteChain(ctx, tx, document, chain, texts, d.insert); err != nil {
		return false, nil, fmt.Errorf("rewrite the versions of document %s: %w", document, err)
	}
	if private {
		if err := m.writeUnreadSums(ctx, tx, chain); err != nil {
			return false, nil, fmt.Errorf("replace the digests of the unread texts of document %s: %w", document, err)
		}
	}
	changed, reviews, err := history.rewrite(ctx, tx)
	return moved || changed, reviews, err
}

// writeUnreadSums replaces each digest that versions.WriteChain keeps: that of a version no read
// builds, and that beside a whole version. It is the digest of a private text, so it would confirm a
// guess of that text.
func (m copyVersionMaps) writeUnreadSums(ctx context.Context, tx pgx.Tx, chain []versions.ChainVersion) error {
	var ids []string
	var sums [][]byte
	for _, version := range chain {
		if version.File || version.Err != nil || !version.Delta {
			ids, sums = append(ids, version.ID), append(sums, m.unreadSum(version.ID))
		}
	}
	_, err := tx.Exec(ctx, `update public.artifact_version_forms f set text_sha256 = written.sum
		from unnest($1::uuid[], $2::bytea[]) as written(id, sum) where f.version_id = written.id and f.text_sha256 is not null`, ids, sums)
	return err
}

func (m copyVersionMaps) unreadSum(version string) []byte {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s", m.seed, version))
	return sum[:]
}

type copyPart struct {
	block, attribute, text string
}

type copyDocumentText struct {
	maps    copyVersionMaps
	private bool
	rng     *rand.Rand
	images  map[copyPart]string
	used    map[copyPart]map[string]bool
}

func newCopyDocumentText(maps copyVersionMaps, document string, private bool) *copyDocumentText {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s", maps.seed, document))
	return &copyDocumentText{
		maps:    maps,
		private: private,
		rng:     rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16]))),
		images:  map[copyPart]string{},
		used:    map[copyPart]map[string]bool{},
	}
}

func (d *copyDocumentText) insert(s string) string {
	if d.private {
		return replacePrivateString(s, d.rng.Uint64())
	}
	return d.maps.names(s)
}

func (d *copyDocumentText) image(block, attribute, raw string, draw func(fill func(int, *rand.Rand) string) string) (string, error) {
	part := copyPart{block: block, attribute: attribute, text: raw}
	if image, held := d.images[part]; held {
		return image, nil
	}
	if block == "" {
		image := draw(syntheticProseBytes)
		d.images[part] = image
		return image, nil
	}
	domain := copyPart{block: block, attribute: attribute}
	used := d.used[domain]
	if used == nil {
		used = map[string]bool{}
		d.used[domain] = used
	}
	for attempt := range copyImageDraws {
		fill := syntheticProseBytes
		if attempt >= copyImageDraws/2 {
			fill = syntheticLetters
		}
		if image := draw(fill); !used[image] {
			used[image] = true
			d.images[part] = image
			return image, nil
		}
	}
	return "", fmt.Errorf("block %s holds more texts of %d bytes than the copy makes up others for", rowTextHash(block), len(raw))
}

type copyEdit struct {
	from, to int
	text     string
}

func (d *copyDocumentText) version(markdown string) (string, error) {
	if !d.private {
		return d.maps.names(markdown), nil
	}
	spans, err := pmdoc.VersionSourceSpans(markdown)
	if err != nil {
		return "", errDocumentUnread
	}
	var edits []copyEdit
	for _, span := range spans.Text {
		from, to := span.From, span.To
		for from < to && (markdown[from] == ' ' || markdown[from] == '\t') {
			from++
		}
		for to > from && (markdown[to-1] == ' ' || markdown[to-1] == '\t') {
			to--
		}
		if from == to {
			continue
		}
		block := ""
		if span.Typed >= 0 {
			block = spans.Typed[span.Typed].Block.SavedID
		}
		line := markdown[from:to]
		image, err := d.image(block, "", line, func(fill func(int, *rand.Rand) string) string { return replaceLine(line, d.rng, fill) })
		if err != nil {
			return "", err
		}
		edits = append(edits, copyEdit{from: from, to: to, text: image})
	}
	ids := make([]string, len(spans.Typed))
	for index, typed := range spans.Typed {
		opener, id, err := d.opener(markdown, typed)
		if err != nil {
			return "", err
		}
		edits, ids[index] = append(edits, opener...), id
	}
	for _, label := range spans.Labels {
		raw := markdown[label.From:label.To]
		image, err := d.image("footnote", "", raw, func(func(int, *rand.Rand) string) string { return syntheticLetters(len(raw), d.rng) })
		if err != nil {
			return "", err
		}
		edits = append(edits, copyEdit{from: label.From, to: label.To, text: image})
	}
	for _, mark := range spans.Marks {
		tag, err := d.markTag(markdown, mark)
		if err != nil {
			return "", err
		}
		edits = append(edits, tag...)
	}
	slices.SortFunc(edits, func(a, b copyEdit) int { return a.from - b.from })
	var out strings.Builder
	out.Grow(len(markdown))
	last := 0
	for _, edit := range edits {
		if edit.from < last {
			return "", fmt.Errorf("its parse reads two parts at byte %d", edit.from)
		}
		out.WriteString(markdown[last:edit.from])
		out.WriteString(edit.text)
		last = edit.to
	}
	out.WriteString(markdown[last:])
	copied := out.String()
	if err := verifyCopiedVersion(spans, ids, copied); err != nil {
		return "", err
	}
	return copied, nil
}

func (d *copyDocumentText) fragment(recorded string) string {
	if copied, err := d.version(recorded); err == nil {
		return copied
	}
	return replacePrivateString(recorded, d.rng.Uint64())
}

// markTag keeps of a mark's tag what the server's reader makes the mark from: the ids, mapped as in
// their rows, and the fixed words, each as its name is last written. Every other run becomes letters
// of its length, which read as attributes with no value: spaces alone could leave a blank line, which
// would end the tag's paragraph. Only what touches a kept attribute, on that attribute's line, becomes
// spaces, since letters there would join its name.
func (d *copyDocumentText) markTag(markdown string, mark pmdoc.VersionMarkSpan) ([]copyEdit, error) {
	last := map[string]int{}
	for index, value := range mark.Values {
		last[value.Name] = index
	}
	var edits, kept []copyEdit
	for index, value := range mark.Values {
		mapped := value.Value
		switch {
		case last[value.Name] != index:
			continue
		case copyMarkIdentities[value.Name]:
			mapped = d.maps.reference(value.Value)
		case !slices.Contains(copyMarkWords[value.Name], value.Value):
			continue
		}
		if mapped != value.Value {
			edits = append(edits, copyEdit{from: value.From, to: value.To, text: mapped})
		}
		kept = append(kept, copyEdit{from: value.From - len(value.Name+`="`), to: value.To + len(`"`)})
	}
	for _, run := range mark.Runs {
		from, whole := run.From, true
		for _, attribute := range kept {
			if attribute.to <= from || attribute.from >= run.To {
				continue
			}
			if from < attribute.from {
				edits = append(edits, copyEdit{from: from, to: attribute.from, text: strings.Repeat(" ", attribute.from-from)})
			}
			from, whole = attribute.to, false
		}
		if from >= run.To {
			continue
		}
		image := strings.Repeat(" ", run.To-from)
		if whole {
			raw := markdown[run.From:run.To]
			var err error
			if image, err = d.image("", "mark", raw, func(func(int, *rand.Rand) string) string { return syntheticLetters(len(raw), d.rng) }); err != nil {
				return nil, err
			}
		}
		edits = append(edits, copyEdit{from: from, to: run.To, text: image})
	}
	return edits, nil
}

func (d *copyDocumentText) opener(markdown string, typed pmdoc.VersionTypedSpan) ([]copyEdit, string, error) {
	attributes, _ := pmdoc.BlockTypeAttributes(typed.Block.Type)
	block, id := typed.Block.SavedID, typed.Block.SavedID
	var edits []copyEdit
	for _, value := range typed.Values {
		attribute, declared := attributes.Lookup(value.Name)
		mapped, reference, err := d.maps.value(typed.Block.Type, value, attribute, declared)
		if err != nil {
			return nil, "", fmt.Errorf("block %s: %w", typed.Block.Path, err)
		}
		if value.Name == pmdoc.BlockIDAttr {
			id = mapped
			if mapped == value.Value {
				continue
			}
			from, to := value.From, value.To
			switch {
			case from > 0 && markdown[from-1] == '#':
				from--
			case strings.HasSuffix(markdown[:from], `id="`) && strings.HasPrefix(markdown[to:], `"`):
				from, to = from-len(`id="`), to+len(`"`)
			default:
				return nil, "", fmt.Errorf("the id of block %s is written as neither #id nor id=\"id\"", typed.Block.Path)
			}
			edits = append(edits, copyEdit{from: from, to: to, text: pmdoc.TypedBlockIDAttribute(mapped)})
			continue
		}
		if reference {
			if mapped != value.Value {
				edits = append(edits, copyEdit{from: value.From, to: value.To, text: escapeDirectiveValue(mapped)})
			}
			continue
		}
		raw := markdown[value.From:value.To]
		if raw == "" || declared && copyKeepsValue(attribute, value.Value) {
			continue
		}
		image, err := d.image(block, value.Name, raw, func(fill func(int, *rand.Rand) string) string {
			if declared && attribute.Kind == pmdoc.BlockAttributeStringList {
				if list, ok := scrubDirectiveStringList(raw, value.Value, d.rng, fill); ok {
					return list
				}
			}
			return replaceLine(raw, d.rng, fill)
		})
		if err != nil {
			return nil, "", err
		}
		edits = append(edits, copyEdit{from: value.From, to: value.To, text: image})
	}
	return edits, id, nil
}

func copyKeepsValue(attribute pmdoc.BlockAttributeSchema, value string) bool {
	switch attribute.Kind {
	case pmdoc.BlockAttributeEnum:
		return slices.Contains(attribute.Choices, value)
	case pmdoc.BlockAttributeBool:
		return value == "true" || value == "false"
	}
	class, classified := copyAttributeKinds[attribute.Kind]
	return classified && !class.Prose
}

func verifyCopiedVersion(original pmdoc.VersionSpans, ids []string, copied string) error {
	read, err := pmdoc.VersionSourceSpans(copied)
	if err != nil {
		return errors.New("its copy does not read")
	}
	blocks := read.Blocks
	if len(blocks) != len(original.Blocks) || len(read.Marks) != len(original.Marks) {
		return fmt.Errorf("its copy reads %d blocks and %d mark tags, where it read %d and %d", len(blocks), len(read.Marks), len(original.Blocks), len(original.Marks))
	}
	for index, mark := range original.Marks {
		if read.Marks[index].Type != mark.Type {
			return fmt.Errorf("its copy reads mark tag %d as %q, where it read %q", index, read.Marks[index].Type, mark.Type)
		}
	}
	typed := 0
	for index, block := range original.Blocks {
		got, want := blocks[index], block.SavedID
		if block.Typed != nil {
			want = ids[typed]
			typed++
		}
		if got.Path != block.Path || got.Type != block.Type || got.SavedID != want {
			return fmt.Errorf("its copy reads block %s as %s %s %s, where it read a %s whose copied id is %s", block.Path, got.Path, got.Type, rowTextHash(got.SavedID), block.Type, rowTextHash(want))
		}
		if block.Typed == nil {
			continue
		}
		for _, attribute := range block.Typed.Attributes {
			if attribute.Kind == string(pmdoc.BlockAttributeEnum) && !slices.Contains(got.Typed.Attributes, attribute) {
				return fmt.Errorf("its copy reads block %s with another %s", block.Path, attribute.Name)
			}
		}
	}
	return nil
}

type copyHistoryVersion struct {
	number int
	copied bool
}

type copyStamp struct {
	block   string
	version int
}

type copyReviewSum struct {
	id, sum string
}

type copyHistory struct {
	document      string
	text          *copyDocumentText
	before, after map[int]versions.Stored
	blocks        map[copyHistoryVersion]map[string]string
}

func (h *copyHistory) blockTexts(number int, copied bool) (map[string]string, error) {
	key := copyHistoryVersion{number: number, copied: copied}
	if texts, held := h.blocks[key]; held {
		return texts, nil
	}
	stored, held := h.before[number]
	if copied {
		stored, held = h.after[number]
	}
	var texts map[string]string
	if held {
		markdown, blocks, err := docs.VersionRenderingBlocks(stored)
		if err == nil {
			texts = map[string]string{}
			for _, block := range blocks {
				if !pmdoc.IsTypedBlock(block.Type) {
					continue
				}
				id := block.ID
				if !copied {
					id = copyRepoNameForm.renameIn(id, h.text.maps.repos)
				}
				texts[id] = markdown[block.From:block.To]
			}
		} else if copied {
			original, readErr := h.blockTexts(number, false)
			if readErr != nil {
				return nil, readErr
			}
			if original != nil {
				return nil, fmt.Errorf("version %d of document %s reads no blocks once copied, as it did before: %w", number, h.document, errDocumentUnread)
			}
		}
	}
	h.blocks[key] = texts
	return texts, nil
}

func (h *copyHistory) mapped(block string) string {
	block = copyKeyNameForm.renameIn(block, h.text.maps.keys)
	if h.text.private && h.text.maps.ids != nil {
		block = h.text.maps.ids.text(block)
	}
	return block
}

func (h *copyHistory) copiedBlock(block string, number int) (string, error) {
	texts, err := h.blockTexts(number, true)
	if err != nil {
		return "", err
	}
	copied, held := texts[h.mapped(block)]
	if !held {
		return "", fmt.Errorf("block %s of version %d of document %s is in no block of its copy", rowTextHash(block), number, h.document)
	}
	return copied, nil
}

func (h *copyHistory) rewrite(ctx context.Context, tx pgx.Tx) (bool, []copyReviewSum, error) {
	rows, err := tx.Query(ctx, `select block_id, version, text from document_block_texts where artifact_id = $1::uuid order by block_id, version`, h.document)
	if err != nil {
		return false, nil, fmt.Errorf("read the block history of document %s: %w", h.document, err)
	}
	type recordedText struct {
		stamp copyStamp
		text  *string
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedText, error) {
		var held recordedText
		err := row.Scan(&held.stamp.block, &held.stamp.version, &held.text)
		return held, err
	})
	if err != nil {
		return false, nil, fmt.Errorf("read the block history of document %s: %w", h.document, err)
	}
	before, after := map[copyStamp]string{}, map[copyStamp]string{}
	latest := map[string]int{}
	batch := &pgx.Batch{}
	for _, row := range recorded {
		latest[row.stamp.block] = row.stamp.version
		if row.text == nil {
			continue
		}
		before[row.stamp] = *row.text
		original, err := h.blockTexts(row.stamp.version, false)
		if err != nil {
			return false, nil, err
		}
		copied := ""
		if source, held := original[row.stamp.block]; held && source == *row.text {
			if copied, err = h.copiedBlock(row.stamp.block, row.stamp.version); err != nil {
				return false, nil, err
			}
		} else {
			copied = h.text.fragment(*row.text)
		}
		after[row.stamp] = copied
		if copied != *row.text {
			batch.Queue(`update document_block_texts set text = $4 where artifact_id = $1::uuid and block_id = $2 and version = $3`,
				h.document, row.stamp.block, row.stamp.version, copied)
		}
	}
	changed := batch.Len() > 0
	sum := func(stamp copyStamp, digest string) (string, error) {
		source, held := before[stamp]
		if !held {
			original, err := h.blockTexts(stamp.version, false)
			if err != nil {
				return "", err
			}
			source, held = original[stamp.block]
		}
		if !held || refs.BlockTextSum(source) != digest {
			return digest, nil
		}
		copied, held := after[stamp]
		if !held {
			var err error
			if copied, err = h.copiedBlock(stamp.block, stamp.version); err != nil {
				return "", err
			}
		}
		next := refs.BlockTextSum(copied)
		h.keep(next)
		return next, nil
	}
	newest := 0
	for number := range h.before {
		newest = max(newest, number)
	}
	for _, stamped := range []struct {
		read, write       string
		current, document bool
	}{
		{`select id::text, check_block_id, coalesce(check_version, 0), coalesce(check_sha256, '') from check_results where check_artifact_id = $1::uuid`,
			`update check_results set check_sha256 = $2 where id = $1::uuid`, false, false},
		{`select block_id, block_id, coalesce(changed_version, 0), coalesce(text_sha256, '') from decision_keeps where artifact_id = $1::uuid`,
			`update decision_keeps set text_sha256 = $2 where artifact_id = $3::uuid and block_id = $1`, false, true},
		{`select block_id, block_id, 0, coalesce(text_sha256, '') from document_blocks where artifact_id = $1::uuid`,
			`update document_blocks set text_sha256 = $2 where artifact_id = $3::uuid and block_id = $1`, true, true},
	} {
		rows, err := tx.Query(ctx, stamped.read, h.document)
		if err != nil {
			return false, nil, fmt.Errorf("read the block sums of document %s: %w", h.document, err)
		}
		var key, block, digest string
		var version int
		var updates [][]any
		if _, err := pgx.ForEachRow(rows, []any{&key, &block, &version, &digest}, func() error {
			if stamped.current {
				version = newest
				if held, recordedAt := latest[block]; recordedAt {
					version = held
				}
			}
			next, err := sum(copyStamp{block: block, version: version}, digest)
			if err == nil && next != digest {
				update := []any{key, next}
				if stamped.document {
					update = append(update, h.document)
				}
				updates = append(updates, update)
			}
			return err
		}); err != nil {
			return false, nil, fmt.Errorf("rewrite the block sums of document %s: %w", h.document, err)
		}
		for _, update := range updates {
			batch.Queue(stamped.write, update...)
		}
	}
	if batch.Len() > 0 {
		if err := sendCopyBatch(ctx, tx, batch); err != nil {
			return false, nil, fmt.Errorf("write the block history of document %s: %w", h.document, err)
		}
	}
	rows, err = tx.Query(ctx, `select id::text, version, content_sha256 from artifact_reviews where artifact_id = $1::uuid and content_sha256 is not null`, h.document)
	if err != nil {
		return false, nil, fmt.Errorf("read the reviews of document %s: %w", h.document, err)
	}
	var reviews []copyReviewSum
	var id, digest string
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&id, &version, &digest}, func() error {
		original, held := h.before[version]
		if held && textSum(original.Text) == digest {
			next := textSum(h.after[version].Text)
			h.keep(next)
			if next != digest {
				reviews = append(reviews, copyReviewSum{id: id, sum: next})
			}
		}
		return nil
	}); err != nil {
		return false, nil, fmt.Errorf("read the reviews of document %s: %w", h.document, err)
	}
	return changed, reviews, nil
}

func (h *copyHistory) keep(digest string) {
	if h.text.private && h.text.maps.ids != nil {
		delete(h.text.maps.ids.words, digest)
	}
}

func textSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeReviewSums(ctx context.Context, tx pgx.Tx, reviews []copyReviewSum) error {
	if len(reviews) == 0 {
		return nil
	}
	const trigger = "artifact_reviews_content_sha256_update"
	var enabled string
	if err := tx.QueryRow(ctx, `select t.tgenabled::text from pg_trigger t where t.tgrelid = 'public.artifact_reviews'::regclass and t.tgname = $1`, trigger).Scan(&enabled); err != nil {
		return fmt.Errorf("read the trigger that keeps a review's hash: %w", err)
	}
	if _, err := tx.Exec(ctx, `alter table public.artifact_reviews disable trigger `+quoteIdent(trigger)); err != nil {
		return err
	}
	ids, sums := make([]string, len(reviews)), make([]string, len(reviews))
	for index, review := range reviews {
		ids[index], sums[index] = review.id, review.sum
	}
	if _, err := tx.Exec(ctx, `update public.artifact_reviews r set content_sha256 = written.sum
		from unnest($1::uuid[], $2::text[]) as written(id, sum) where r.id = written.id`, ids, sums); err != nil {
		return fmt.Errorf("record the hashes of the copied reviewed versions: %w", err)
	}
	mode := map[string]string{"A": "enable always", "R": "enable replica", "D": "disable"}[enabled]
	if mode == "" {
		mode = "enable"
	}
	_, err := tx.Exec(ctx, `alter table public.artifact_reviews `+mode+` trigger `+quoteIdent(trigger))
	return err
}
