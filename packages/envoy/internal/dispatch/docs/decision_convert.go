package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// kept for one release: decisions-step
func (r *issueRestore) planSections(ctx context.Context, tree *pmdoc.Node) (map[string]bool, error) {
	drop := map[string]bool{}
	movedBy := map[string]*restoredBlock{}
	for _, restore := range r.restores {
		if restore.work.Shape == graphcensus.RestoreReturns && r.ownedByDecisions(restore.work.BlockID) {
			continue
		}
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			id := node.ID()
			if !pmdoc.TypeWaitsOnPerson(node.Type) || id != restore.work.BlockID || restore.moved != nil {
				return true
			}
			restore.moved = node
			if restore.from == "" {
				restore.from = refs.BlockAddress(r.decisions.refKey, id)
			}
			movedBy[id] = restore
			drop[id] = true
			return false
		})
	}
	r.restores = slices.DeleteFunc(r.restores, func(restore *restoredBlock) bool {
		return restore.rowless && restore.moved == nil
	})
	sections := decisionSectionsOf(tree)
	ties, err := readSectionTies(ctx, r.tx, r.decisions.id, r.spec.id)
	if err != nil {
		return nil, err
	}
	if r.indexedBlocks, err = refs.BlockChanges(ctx, r.tx, r.decisions.id); err != nil {
		return nil, err
	}
	var indexed *int
	if err := r.tx.QueryRow(ctx, `select version from document_block_versions where artifact_id = $1::uuid`,
		r.decisions.id).Scan(&indexed); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the version the block index of the decisions document of %s stands at: %w", r.issue, err)
	}
	if indexed != nil {
		r.indexedVersion = *indexed
	}
	authors, err := r.sectionAuthors(ctx, sections)
	if err != nil {
		return nil, err
	}
	keeps, err := r.sectionKeeps(ctx, tree, sections)
	if err != nil {
		return nil, err
	}
	for index, section := range sections {
		converted := &convertedSection{section: section, author: authors[index], keep: keeps[section.headingID()]}
		r.sections = append(r.sections, converted)
		if err := r.planSection(ctx, converted, ties, movedBy); err != nil {
			return nil, err
		}
		switch converted.fate {
		case fateUntouched, fateLeft:
			r.sectionsLeft++
			if converted.fate == fateLeft {
				r.result.Left++
			}
			continue
		case fateDecision:
			r.result.Decisions++
		case fateReading:
			r.result.Readings++
		case fateDropped:
			r.result.Dropped++
		case fateRemovedAsk:
			r.result.Removed++
		}
		for _, id := range section.blockIDs() {
			drop[id] = true
		}
	}
	return drop, nil
}

// kept for one release: decisions-step
func (r *issueRestore) planSection(ctx context.Context, converted *convertedSection, ties sectionTies, movedBy map[string]*restoredBlock) error {
	section := converted.section
	moving := func(node *pmdoc.Node) bool {
		_, moves := movedBy[node.ID()]
		return moves && pmdoc.TypeWaitsOnPerson(node.Type)
	}
	var heldBlocks []*restoredBlock
	var held []string
	for _, block := range section.body {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if moving(node) {
				id := node.ID()
				heldBlocks = append(heldBlocks, movedBy[id])
				if !movedBy[id].rowless {
					held = append(held, movedBy[id].row.ID)
				}
			}
			return true
		})
	}
	body := section.body
	if len(heldBlocks) > 0 {
		left, _ := withoutBlocks(&pmdoc.Node{Type: "doc", Children: section.body}, moving)
		body = left.Children
	}
	if slices.ContainsFunc(body, pmdoc.HoldsAskBlock) {
		converted.fate = r.leftUnlessRestoring(len(heldBlocks) > 0)
		return nil
	}
	converted.links = tiesOf(section, ties.spec)
	about := slices.Clone(held)
	for _, ask := range tiesOf(section, ties.asks) {
		if row, found := r.rows[ask]; found && row.State == asks.StateAnswered {
			about = appendUnique(about, ask)
		}
	}
	var answered []string
	for _, ask := range about {
		if r.rows[ask].State == asks.StateAnswered {
			answered = append(answered, ask)
		}
	}
	unplaced := unplacedSection{asks: about, held: len(heldBlocks) > 0, mentions: ties.asks}
	switch {
	case len(answered) > 1:
		unplaced.cause = unplacedAsks
	case len(answered) == 1 && !slices.Contains(held, answered[0]) && r.removed[answered[0]]:
		converted.fate = r.leftUnlessRestoring(unplaced.held)
		if r.convert {
			converted.fate, converted.ask = fateRemovedAsk, answered[0]
		}
		return nil
	case section.replaced:
		return r.planReplaced(ctx, converted, answered, body, unplaced.held)
	case len(answered) == 1:
		return r.planRestating(ctx, converted, answered[0], body, unplaced)
	case len(heldBlocks) == 0:
		if !r.convert {
			return nil
		}
		return r.planDecision(ctx, converted, body, nil)
	case len(heldBlocks) == 1 && len(body) == 0:
		converted.fate, converted.ask = fateDropped, heldBlocks[0].row.ID
		converted.askDocument, converted.askBlock = r.spec, heldBlocks[0].id
		return nil
	default:
		unplaced.cause = unplacedBody
	}
	return r.planUnplaced(ctx, converted, body, unplaced)
}

// kept for one release: decisions-step
func (r *issueRestore) planRestating(ctx context.Context, converted *convertedSection, ask string, body []*pmdoc.Node, unplaced unplacedSection) error {
	document, blockID, stands := r.askBlockOf(ask)
	if !stands {
		if row := r.rows[ask]; row.BlockArtifactID != nil && r.deleted[*row.BlockArtifactID] {
			converted.fate = r.leftUnlessRestoring(unplaced.held)
			return nil
		}
		unplaced.cause = unplacedNoBlock
		return r.planUnplaced(ctx, converted, body, unplaced)
	}
	answered := r.answered[ask]
	fate := fateReading
	switch {
	case len(body) == 0 || answered && plainAnswer(body, r.rows[ask]):
		fate = fateDropped
	case !answered || !allParagraphs(body):
		unplaced.cause = unplacedBody
		return r.planUnplaced(ctx, converted, body, unplaced)
	}
	restore := r.restoreOf(ask)
	switch {
	case !answered:
	case restore != nil:
		restore.shaped = appendUnique(restore.shaped, converted.links...)
	case r.convert:
		edits := r.presentIn(document.id)
		edits.shaped[blockID] = appendUnique(edits.shaped[blockID], converted.links...)
	}
	if !r.convert && restore == nil {
		converted.fate = r.leftUnlessRestoring(unplaced.held)
		return nil
	}
	if !r.convert && !unplaced.held {
		return nil
	}
	converted.fate, converted.ask = fate, ask
	converted.askDocument, converted.askBlock = document, blockID
	if fate != fateReading {
		return nil
	}
	reading, err := readingOf(r.service.searchesOf(ctx), body)
	if err != nil {
		return err
	}
	converted.reading = reading
	if restore != nil {
		restore.readings = append(restore.readings, reading)
	} else {
		edits := r.presentIn(document.id)
		edits.readings[blockID] = append(edits.readings[blockID], reading)
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) planReplaced(ctx context.Context, converted *convertedSection, answered []string, body []*pmdoc.Node, held bool) error {
	if !r.convert {
		converted.fate = r.leftUnlessRestoring(held)
		return nil
	}
	if len(answered) == 1 {
		converted.ask = answered[0]
	}
	return r.planDecision(ctx, converted, body, nil)
}

// kept for one release: decisions-step
type unplacedSection struct {
	cause    string
	asks     []string
	held     bool
	mentions map[string][]string
}

// kept for one release: decisions-step
const (
	unplacedAsks    = "it cites more than one answered ask"
	unplacedNoBlock = "the answered ask it cites has its block in no document of the issue"
	unplacedBody    = "its body is no reading one answered ask can hold"
)

// kept for one release: decisions-step
func unplacedReason(cause string) string {
	return "The conversion of the decisions document could not place this section under one ask: " + cause +
		". It waits for a person's review."
}

// kept for one release: decisions-step
func (r *issueRestore) planUnplaced(ctx context.Context, converted *convertedSection, body []*pmdoc.Node, unplaced unplacedSection) error {
	if !r.convert {
		converted.fate = r.leftUnlessRestoring(unplaced.held)
		return nil
	}
	return r.planDecision(ctx, converted, body, &unplaced)
}

// kept for one release: decisions-step
func (r *issueRestore) leftUnlessRestoring(holds bool) sectionFate {
	if !r.convert && !holds {
		return fateUntouched
	}
	return fateLeft
}

// kept for one release: decisions-step
func (r *issueRestore) planDecision(ctx context.Context, converted *convertedSection, body []*pmdoc.Node, unplaced *unplacedSection) error {
	section := converted.section
	id := section.headingID()
	if id == "" || r.specBlocks[id] || r.restoreHolds(id) {
		source := id
		if source == "" {
			source = "\x00" + strconv.Itoa(len(r.sections))
		}
		var err error
		if id, err = r.freshBlockID(ctx, r.decisions.id, source); err != nil {
			return err
		}
	}
	attrs := pmdoc.Attrs{BlockID: pmdoc.Some(id), Block: pmdoc.BlockValues{}}
	words := body
	if unplaced != nil {
		attrs.Block["uncertainty"], attrs.Block["uncertainty_reason"] = "high", unplacedReason(unplaced.cause)
	} else if unsure, reason := section.unsure(); unsure != nil {
		words = slices.DeleteFunc(slices.Clone(body), func(block *pmdoc.Node) bool { return block == unsure })
		attrs.Block["uncertainty"] = "high"
		if reason != "" {
			attrs.Block["uncertainty_reason"] = reason
		}
	}
	if section.replaced {
		attrs.Block["replaced"] = true
	}
	if converted.ask != "" {
		attrs.Block["from_ask"] = refs.AskRef(text.Ref{IssueKey: r.issue, ID: converted.ask})
	}
	if len(converted.links) > 0 {
		attrs.Block[shapedAttribute] = r.specPointers(converted.links)
	}
	heading := &pmdoc.Node{Type: "paragraph", Children: section.heading.Children}
	decision, err := parsedTypedBlock(r.service.searchesOf(ctx), decisionNode(attrs, heading, words))
	leftOut := false
	if errors.Is(err, errSpellBeforeLock) {
		return err
	}
	if err != nil {
		var holdErr error
		if words, leftOut, holdErr = holdableWords(r.service.searchesOf(ctx), attrs, heading, words); holdErr != nil {
			return holdErr
		}
	}
	var closing []*pmdoc.Node
	if unplaced != nil {
		if uncited := r.uncitedAsks(section, words, *unplaced); len(uncited) > 0 {
			closing = append(closing, textParagraph("The asks this section cites: "+strings.Join(uncited, ", ")+"."))
		}
	}
	if leftOut {
		version := r.sectionVersion(section)
		if version == 0 {
			converted.fate = fateLeft
			return nil
		}
		closing = append(closing, textParagraph("The section as the decisions document held it: "+
			refs.BlockRef(r.decisions.address, section.headingID())+"@v"+strconv.Itoa(version)+"."))
	}
	if len(closing) > 0 {
		decision, err = parsedTypedBlock(r.service.searchesOf(ctx), decisionNode(attrs, heading, append(slices.Clone(words), closing...)))
	}
	if err != nil {
		return fmt.Errorf("write the section %q of the decisions document of %s as a decision: %w", section.title, r.issue, err)
	}
	converted.fate, converted.decision, converted.decisionID = fateDecision, decision, id
	return nil
}

// kept for one release: decisions-step
func decisionNode(attrs pmdoc.Attrs, heading *pmdoc.Node, words []*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: decisionType, Attrs: attrs, Children: append([]*pmdoc.Node{heading}, words...)}
}

// kept for one release: decisions-step
func holdableWords(w writeSearches, attrs pmdoc.Attrs, heading *pmdoc.Node, words []*pmdoc.Node) ([]*pmdoc.Node, bool, error) {
	var kept []*pmdoc.Node
	for _, block := range words {
		_, err := parsedTypedBlock(w, decisionNode(attrs, heading, []*pmdoc.Node{block}))
		if errors.Is(err, errSpellBeforeLock) {
			return nil, false, err
		}
		if err == nil {
			kept = append(kept, block)
		}
	}
	return kept, len(kept) < len(words), nil
}

// kept for one release: decisions-step
func textParagraph(words string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: words}}}
}

// kept for one release: decisions-step
func (r *issueRestore) uncitedAsks(section decisionSection, words []*pmdoc.Node, unplaced unplacedSection) []string {
	cited := map[string]bool{}
	cite := func(id string) {
		for _, ask := range unplaced.mentions[id] {
			cited[ask] = true
		}
	}
	cite(section.headingID())
	for _, block := range words {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if id := node.ID(); id != "" {
				cite(id)
			}
			return true
		})
	}
	var addresses []string
	for _, ask := range unplaced.asks {
		if !cited[ask] {
			addresses = append(addresses, refs.AskRef(text.Ref{IssueKey: r.issue, ID: ask}))
		}
	}
	return addresses
}

// kept for one release: decisions-step
func (r *issueRestore) sectionVersion(section decisionSection) int {
	if _, held := r.indexedBlocks[section.headingID()]; !held || section.headingID() == "" {
		return 0
	}
	return r.indexedVersion
}

// kept for one release: decisions-step
func (r *issueRestore) restoreHolds(id string) bool {
	for _, restore := range r.restores {
		if restore.id == id {
			return true
		}
	}
	return false
}

// kept for one release: decisions-step
func (r *issueRestore) specPointers(ids []string) []string {
	pointers := make([]string, 0, len(ids))
	for _, id := range ids {
		pointers = appendUnique(pointers, refs.BlockRef(r.spec.address, id))
	}
	return pointers
}

// kept for one release: decisions-step
func appendUnique(list []string, values ...string) []string {
	for _, value := range values {
		if !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}

// kept for one release: decisions-step
func plainAnswer(body []*pmdoc.Node, ask model.Ask) bool {
	if ask.Answer == nil {
		return false
	}
	answer := strings.Join(ask.Answer.Selected, ", ")
	if ask.Answer.Text != nil && strings.TrimSpace(*ask.Answer.Text) != "" {
		answer = *ask.Answer.Text
	}
	parts := make([]string, len(body))
	for index, block := range body {
		parts[index] = pmdoc.TextContent(block)
	}
	normalized := normalizedWords(strings.Join(parts, " "))
	return normalized != "" && normalized == normalizedWords(answer)
}

// kept for one release: decisions-step
func normalizedWords(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

// kept for one release: decisions-step
func allParagraphs(body []*pmdoc.Node) bool {
	for _, block := range body {
		if block.Type != "paragraph" {
			return false
		}
	}
	return true
}

// kept for one release: decisions-step
func readingOf(w writeSearches, body []*pmdoc.Node) (*pmdoc.Node, error) {
	ids := &pmdoc.Node{Type: decisionType, Children: []*pmdoc.Node{{Type: readingType}}}
	w.stampFresh(ids)
	reading := &pmdoc.Node{Type: readingType, Attrs: ids.Children[0].Attrs, Children: slices.Clone(body)}
	holder, err := parsedTypedBlock(w, &pmdoc.Node{
		Type: decisionType, Attrs: ids.Attrs,
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "holder"}}}, reading},
	})
	if err != nil {
		return nil, err
	}
	_, readings := pmdoc.TypedContent(holder)
	if len(readings) != 1 || readings[0].Type != readingType {
		return nil, errors.New("the reading does not read back as one reading block")
	}
	return readings[0], nil
}

// kept for one release: decisions-step
const readingType = "reading"

// kept for one release: decisions-step
func parsedTypedBlock(w writeSearches, node *pmdoc.Node) (*pmdoc.Node, error) {
	parsed, refusal, err := parsedBlockBody(w, []*pmdoc.Node{node}, pmdoc.NewWriteBudget())
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return nil, errors.New(refusal)
	}
	if len(parsed) != 1 || parsed[0].Type != node.Type {
		return nil, fmt.Errorf("the %s block does not read back as one %s block", node.Type, node.Type)
	}
	return parsed[0], nil
}

// kept for one release: decisions-step
func (r *issueRestore) sectionAuthors(ctx context.Context, sections []decisionSection) ([]model.Actor, error) {
	changes := r.indexedBlocks
	versions := make([]int, len(sections))
	wanted := map[int]bool{}
	for index, section := range sections {
		versions[index] = sectionChangedVersion(changes, section.blockIDs())
		if versions[index] > 0 {
			wanted[versions[index]] = true
		}
	}
	authors := make([]model.Actor, len(sections))
	if len(wanted) == 0 {
		return authors, nil
	}
	rows, err := r.tx.Query(ctx, `
		select number, authors from artifact_versions where artifact_id = $1::uuid and number = any($2::int[])
	`, r.decisions.id, slices.Sorted(maps.Keys(wanted)))
	if err != nil {
		return nil, fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
	}
	firsts := map[int]model.Actor{}
	for rows.Next() {
		var number int
		var listed []model.Actor
		if err := rows.Scan(&number, &listed); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
		}
		if len(listed) > 0 {
			firsts[number] = listed[0]
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
	}
	for index := range sections {
		authors[index] = firsts[versions[index]]
	}
	return authors, nil
}

// kept for one release: decisions-step
func (r *issueRestore) sectionKeeps(ctx context.Context, tree *pmdoc.Node, sections []decisionSection) (map[string]*sectionKeep, error) {
	rows, err := r.tx.Query(ctx, `
		select k.block_id, k.text_sha256, k.changed_version, k.kept_by, k.kept_at, kept.actor
		from decision_keeps k
		left join lateral (
			select e.actor from events e
			where e.issue_key = $2 and e.type = 'decision.kept'
			  and e.payload->>'artifact_id' = k.artifact_id::text and e.payload->>'block_id' = k.block_id
			order by e.id desc
			limit 1
		) kept on true
		where k.artifact_id = $1::uuid
	`, r.decisions.id, r.issue)
	if err != nil {
		return nil, fmt.Errorf("read the Keeps of the decisions document of %s: %w", r.issue, err)
	}
	type recorded struct {
		sum, keptBy string
		version     int
		keeper      model.Actor
		keptAt      time.Time
	}
	held := map[string]recorded{}
	for rows.Next() {
		var block string
		var keep recorded
		var actor *model.Actor
		if err := rows.Scan(&block, &keep.sum, &keep.version, &keep.keptBy, &keep.keptAt, &actor); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a Keep of the decisions document of %s: %w", r.issue, err)
		}
		keep.keeper = model.Actor{Kind: "user", ID: model.CanonicalLogin(keep.keptBy)}
		if actor != nil && actor.Kind == "user" && model.CanonicalLogin(actor.ID) == keep.keeper.ID {
			keep.keeper = *actor
		}
		held[block] = keep
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Keeps of the decisions document of %s: %w", r.issue, err)
	}
	keeps := map[string]*sectionKeep{}
	if len(held) == 0 {
		return keeps, nil
	}
	markdown, offsets, err := r.service.searchesOf(ctx).renderTreeWithOffsets(tree)
	if err != nil {
		return nil, err
	}
	ranges := blockRanges(offsets)
	var waiting []keptElsewhere
	for _, section := range sections {
		keep, kept := held[section.headingID()]
		if !kept {
			continue
		}
		text, found := sectionText(markdown, ranges, section.blockIDs())
		matches := found && decisionread.TextSum(text) == keep.sum
		converted := &sectionKeep{keptBy: keep.keptBy, keeper: keep.keeper, keptAt: keep.keptAt, matches: matches}
		keeps[section.headingID()] = converted
		if found && !matches {
			waiting = append(waiting, keptElsewhere{
				keep: converted, start: ranges[section.headingID()][0], text: text, sum: keep.sum, version: keep.version,
			})
		}
	}
	if err := r.keptAcrossRenderers(ctx, markdown, waiting); err != nil {
		return nil, err
	}
	return keeps, nil
}

// kept for one release: decisions-step
type keptElsewhere struct {
	keep    *sectionKeep
	start   int
	text    string
	sum     string
	version int
}

// kept for one release: decisions-step
func (r *issueRestore) keptAcrossRenderers(ctx context.Context, markdown string, waiting []keptElsewhere) error {
	if len(waiting) == 0 {
		return nil
	}
	current, read := decisionCuts(markdown)
	if !read {
		return nil
	}
	keyAt := make(map[int]sectionKey, len(current))
	for key, cut := range current {
		keyAt[cut.start] = key
	}
	keys := make([]sectionKey, len(waiting))
	standing := make([]bool, len(waiting))
	numbers := map[int]bool{}
	for index, keep := range waiting {
		key, found := keyAt[keep.start]
		if !found || !current[key].alone {
			continue
		}
		keys[index], standing[index] = key, true
		numbers[keep.version] = true
	}
	if len(numbers) == 0 {
		return nil
	}
	rows, err := r.tx.Query(ctx, `
		select number, coalesce(`+versions.TextOf("")+`, ''), coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1::uuid and number = any($2::int[]) and renderer_version is distinct from $3
	`, r.decisions.id, slices.Sorted(maps.Keys(numbers)), pmdoc.RendererVersion)
	if err != nil {
		return fmt.Errorf("read the versions the Keeps of the decisions document of %s name: %w", r.issue, err)
	}
	type storedVersion struct {
		number   int
		markdown string
		declared int
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedVersion, error) {
		var version storedVersion
		err := row.Scan(&version.number, &version.markdown, &version.declared)
		return version, err
	})
	if err != nil {
		return fmt.Errorf("read the versions the Keeps of the decisions document of %s name: %w", r.issue, err)
	}
	for _, version := range stored {
		if pmdoc.AdmitDeclared(version.declared) != nil {
			continue
		}
		cuts, read := decisionCuts(version.markdown)
		if !read {
			continue
		}
		for index, keep := range waiting {
			if !standing[index] || keep.version != version.number {
				continue
			}
			kept, held := cuts[keys[index]]
			if held && kept.alone && kept.sum == keep.sum && pmdoc.FragmentReadsAs(kept.text, keep.text) {
				keep.keep.matches = true
			}
		}
	}
	return nil
}
