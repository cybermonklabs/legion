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

	"github.com/google/uuid"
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
type sectionFacts struct {
	ties    sectionTies
	keeps   map[string]recordedKeep
	authors map[int]model.Actor
	kept    map[int]*keptVersion
	fresh   []string
}

// kept for one release: decisions-step
type recordedKeep struct {
	sum, keptBy string
	version     int
	keeper      model.Actor
	keptAt      time.Time
}

// kept for one release: decisions-step
type keptVersion struct {
	number   int
	markdown string
	declared int
}

// kept for one release: decisions-step
type unreadSectionFacts struct {
	authors []int
	kept    []int
	fresh   int
}

func (e *unreadSectionFacts) Error() string {
	return fmt.Sprintf("the decisions step has not read the authors of %d versions, %d versions its Keeps name and %d fresh block ids", len(e.authors), len(e.kept), e.fresh)
}

// kept for one release: decisions-step
func (r *issueRestore) readSectionFacts(ctx context.Context) (*sectionFacts, error) {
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
	keeps, err := r.readKeeps(ctx)
	if err != nil {
		return nil, err
	}
	return &sectionFacts{ties: ties, keeps: keeps, authors: map[int]model.Actor{}, kept: map[int]*keptVersion{}}, nil
}

// kept for one release: decisions-step
func (r *issueRestore) readingSectionFacts(ctx context.Context, facts *sectionFacts, run func() error) error {
	for {
		err := run()
		var unread *unreadSectionFacts
		if !errors.As(err, &unread) {
			return err
		}
		if err := r.readUnreadSectionFacts(ctx, facts, unread); err != nil {
			return err
		}
	}
}

// kept for one release: decisions-step
func (r *issueRestore) readUnreadSectionFacts(ctx context.Context, facts *sectionFacts, unread *unreadSectionFacts) error {
	if len(unread.authors) > 0 {
		if err := r.readSectionAuthors(ctx, facts, unread.authors); err != nil {
			return err
		}
	}
	if len(unread.kept) > 0 {
		if err := r.readKeptVersions(ctx, facts, unread.kept); err != nil {
			return err
		}
	}
	for range unread.fresh {
		id, err := r.freshBlockID(ctx)
		if err != nil {
			return err
		}
		facts.fresh = append(facts.fresh, id)
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) freshIDsWanted(sections []decisionSection) int {
	wanted := 0
	for _, section := range sections {
		if id := section.headingID(); id == "" || r.specBlocks[id] || r.restoreHolds(id) {
			wanted++
		}
	}
	return wanted
}

// kept for one release: decisions-step
func (r *issueRestore) planSections(write *liveWrite, tree *pmdoc.Node, facts *sectionFacts) (map[string]bool, error) {
	sections := decisionSectionsOf(tree)
	authors, unreadAuthors := facts.sectionAuthors(r.indexedBlocks, sections)
	keeps, unreadKept, err := facts.sectionKeeps(write, tree, sections)
	if err != nil {
		return nil, err
	}
	unreadFresh := max(0, r.freshIDsWanted(sections)-len(facts.fresh))
	if len(unreadAuthors) > 0 || len(unreadKept) > 0 || unreadFresh > 0 {
		return nil, &unreadSectionFacts{authors: unreadAuthors, kept: unreadKept, fresh: unreadFresh}
	}
	drop := map[string]bool{}
	movedBy := map[string]*restoredBlock{}
	for _, restore := range r.restores {
		if restore.work.Shape == graphcensus.RestoreReturns && r.ownedByDecisions(restore.work.BlockID) {
			continue
		}
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			id := node.ID()
			if !r.schema.TypeWaitsOnPerson(node.Type) || id != restore.work.BlockID || restore.moved != nil {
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
	for index, section := range sections {
		converted := &convertedSection{section: section, author: authors[index], keep: keeps[section.headingID()]}
		r.sections = append(r.sections, converted)
		if err := r.planSection(facts, converted, facts.ties, movedBy); err != nil {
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
func (r *issueRestore) planSection(facts *sectionFacts, converted *convertedSection, ties sectionTies, movedBy map[string]*restoredBlock) error {
	section := converted.section
	moving := func(node *pmdoc.Node) bool {
		_, moves := movedBy[node.ID()]
		return moves && r.schema.TypeWaitsOnPerson(node.Type)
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
		return r.planReplaced(facts, converted, answered, body, unplaced.held)
	case len(answered) == 1:
		return r.planRestating(facts, converted, answered[0], body, unplaced)
	case len(heldBlocks) == 0:
		if !r.convert {
			return nil
		}
		return r.planDecision(facts, converted, body, nil)
	case len(heldBlocks) == 1 && len(body) == 0:
		converted.fate, converted.ask = fateDropped, heldBlocks[0].row.ID
		converted.askDocument, converted.askBlock = r.spec, heldBlocks[0].id
		return nil
	default:
		unplaced.cause = unplacedBody
	}
	return r.planUnplaced(facts, converted, body, unplaced)
}

// kept for one release: decisions-step
func (r *issueRestore) planRestating(facts *sectionFacts, converted *convertedSection, ask string, body []*pmdoc.Node, unplaced unplacedSection) error {
	document, blockID, stands := r.askBlockOf(ask)
	if !stands {
		if row := r.rows[ask]; row.BlockArtifactID != nil && r.deleted[*row.BlockArtifactID] {
			converted.fate = r.leftUnlessRestoring(unplaced.held)
			return nil
		}
		unplaced.cause = unplacedNoBlock
		return r.planUnplaced(facts, converted, body, unplaced)
	}
	answered := r.answered[ask]
	fate := fateReading
	switch {
	case len(body) == 0 || answered && plainAnswer(body, r.rows[ask]):
		fate = fateDropped
	case !answered || !allParagraphs(body):
		unplaced.cause = unplacedBody
		return r.planUnplaced(facts, converted, body, unplaced)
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
	reading, err := readingOf(r.schema, body)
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
func (r *issueRestore) planReplaced(facts *sectionFacts, converted *convertedSection, answered []string, body []*pmdoc.Node, held bool) error {
	if !r.convert {
		converted.fate = r.leftUnlessRestoring(held)
		return nil
	}
	if len(answered) == 1 {
		converted.ask = answered[0]
	}
	return r.planDecision(facts, converted, body, nil)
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
func (r *issueRestore) planUnplaced(facts *sectionFacts, converted *convertedSection, body []*pmdoc.Node, unplaced unplacedSection) error {
	if !r.convert {
		converted.fate = r.leftUnlessRestoring(unplaced.held)
		return nil
	}
	return r.planDecision(facts, converted, body, &unplaced)
}

// kept for one release: decisions-step
func (r *issueRestore) leftUnlessRestoring(holds bool) sectionFate {
	if !r.convert && !holds {
		return fateUntouched
	}
	return fateLeft
}

// kept for one release: decisions-step
func (r *issueRestore) planDecision(facts *sectionFacts, converted *convertedSection, body []*pmdoc.Node, unplaced *unplacedSection) error {
	section := converted.section
	id := section.headingID()
	if id == "" || r.specBlocks[id] || r.restoreHolds(id) {
		id, facts.fresh = facts.fresh[0], facts.fresh[1:]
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
	decision, err := parsedTypedBlock(r.schema, decisionNode(attrs, heading, words))
	leftOut := false
	if err != nil {
		words, leftOut = holdableWords(r.schema, attrs, heading, words)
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
		decision, err = parsedTypedBlock(r.schema, decisionNode(attrs, heading, append(slices.Clone(words), closing...)))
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
func holdableWords(schema pmdoc.SchemaContext, attrs pmdoc.Attrs, heading *pmdoc.Node, words []*pmdoc.Node) ([]*pmdoc.Node, bool) {
	var kept []*pmdoc.Node
	for _, block := range words {
		if _, err := parsedTypedBlock(schema, decisionNode(attrs, heading, []*pmdoc.Node{block})); err == nil {
			kept = append(kept, block)
		}
	}
	return kept, len(kept) < len(words)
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
func readingOf(schema pmdoc.SchemaContext, body []*pmdoc.Node) (*pmdoc.Node, error) {
	reading := &pmdoc.Node{
		Type: readingType, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(uuid.NewString())}, Children: slices.Clone(body),
	}
	holder, err := parsedTypedBlock(schema, &pmdoc.Node{
		Type: decisionType, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(uuid.NewString())},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "holder"}}}, reading},
	})
	if err != nil {
		return nil, err
	}
	_, readings := schema.TypedContent(holder)
	if len(readings) != 1 || readings[0].Type != readingType {
		return nil, errors.New("the reading does not read back as one reading block")
	}
	return readings[0], nil
}

// kept for one release: decisions-step
const readingType = "reading"

// kept for one release: decisions-step
func parsedTypedBlock(schema pmdoc.SchemaContext, node *pmdoc.Node) (*pmdoc.Node, error) {
	parsed, refusal, err := parsedBlockBody(schema, []*pmdoc.Node{node}, pmdoc.NewWriteBudget())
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
func (f *sectionFacts) sectionAuthors(changes map[string]refs.BlockChange, sections []decisionSection) ([]model.Actor, []int) {
	authors := make([]model.Actor, len(sections))
	var unread []int
	for index, section := range sections {
		version := sectionChangedVersion(changes, section.blockIDs())
		if version == 0 {
			continue
		}
		author, read := f.authors[version]
		if !read {
			if !slices.Contains(unread, version) {
				unread = append(unread, version)
			}
			continue
		}
		authors[index] = author
	}
	return authors, unread
}

// kept for one release: decisions-step
func (r *issueRestore) readSectionAuthors(ctx context.Context, facts *sectionFacts, numbers []int) error {
	rows, err := r.tx.Query(ctx, `
		select number, authors from artifact_versions where artifact_id = $1::uuid and number = any($2::int[])
	`, r.decisions.id, numbers)
	if err != nil {
		return fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
	}
	for rows.Next() {
		var number int
		var listed []model.Actor
		if err := rows.Scan(&number, &listed); err != nil {
			rows.Close()
			return fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
		}
		if len(listed) > 0 {
			facts.authors[number] = listed[0]
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the authors of the decisions document of %s: %w", r.issue, err)
	}
	for _, number := range numbers {
		if _, read := facts.authors[number]; !read {
			facts.authors[number] = model.Actor{}
		}
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) readKeeps(ctx context.Context) (map[string]recordedKeep, error) {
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
	held := map[string]recordedKeep{}
	for rows.Next() {
		var block string
		var keep recordedKeep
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
	return held, nil
}

// kept for one release: decisions-step
func (f *sectionFacts) sectionKeeps(write *liveWrite, tree *pmdoc.Node, sections []decisionSection) (map[string]*sectionKeep, []int, error) {
	keeps := map[string]*sectionKeep{}
	if len(f.keeps) == 0 {
		return keeps, nil, nil
	}
	write.countWholeRender()
	markdown, offsets, err := renderTreeForSchema(write.schema, tree)
	if err != nil {
		return nil, nil, err
	}
	ranges := blockRanges(offsets)
	var waiting []keptElsewhere
	for _, section := range sections {
		keep, kept := f.keeps[section.headingID()]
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
	return keeps, f.keptAcrossRenderers(write.schema, markdown, waiting), nil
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
func (f *sectionFacts) keptAcrossRenderers(schema pmdoc.SchemaContext, markdown string, waiting []keptElsewhere) []int {
	if len(waiting) == 0 {
		return nil
	}
	current, read := decisionCuts(schema, markdown)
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
	var unread []int
	for _, number := range slices.Sorted(maps.Keys(numbers)) {
		if _, read := f.kept[number]; !read {
			unread = append(unread, number)
		}
	}
	if len(unread) > 0 {
		return unread
	}
	for number := range numbers {
		version := f.kept[number]
		if version == nil || schema.AdmitDeclared(version.declared) != nil {
			continue
		}
		cuts, read := decisionCuts(schema, version.markdown)
		if !read {
			continue
		}
		for index, keep := range waiting {
			if !standing[index] || keep.version != version.number {
				continue
			}
			kept, held := cuts[keys[index]]
			if held && kept.alone && kept.sum == keep.sum && schema.FragmentReadsAs(kept.text, keep.text) {
				keep.keep.matches = true
			}
		}
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) readKeptVersions(ctx context.Context, facts *sectionFacts, numbers []int) error {
	rows, err := r.tx.Query(ctx, `
		select number, coalesce(`+versions.TextOf("")+`, ''), coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1::uuid and number = any($2::int[]) and renderer_version is distinct from $3
	`, r.decisions.id, numbers, pmdoc.RendererVersion)
	if err != nil {
		return fmt.Errorf("read the versions the Keeps of the decisions document of %s name: %w", r.issue, err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*keptVersion, error) {
		version := &keptVersion{}
		err := row.Scan(&version.number, &version.markdown, &version.declared)
		return version, err
	})
	if err != nil {
		return fmt.Errorf("read the versions the Keeps of the decisions document of %s name: %w", r.issue, err)
	}
	for _, version := range stored {
		facts.kept[version.number] = version
	}
	for _, number := range numbers {
		if _, read := facts.kept[number]; !read {
			facts.kept[number] = nil
		}
	}
	return nil
}
