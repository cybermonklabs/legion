package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type BatchQueryer interface {
	store.Queryer
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type Target struct {
	Kind string
	ID   string
}

var refsSources = KindsOf("artifact", string(ItemAsk), string(ItemComment), string(ItemMessage))

func EditedTargets(previous, body string, origins text.Origins, found []text.Ref) []Target {
	if ItemExcerpt(previous, origins) == ItemExcerpt(body, origins) {
		return nil
	}
	kinds, ids := refTargets(found)
	targets := make([]Target, len(kinds))
	for index := range kinds {
		targets[index] = Target{Kind: kinds[index], ID: ids[index]}
	}
	return targets
}

func replaceRefs(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time, whole bool) ([]Target, error) {
	replacement, err := PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return nil, err
	}
	if whole {
		replacement = replacement.SettlingForms()
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}); err != nil {
		return nil, err
	}
	return replacement.Changed(), nil
}

type Replacement struct {
	fromKind, fromID string
	kinds, ids       []string
	insertedAt       *time.Time
	stored           map[Target]struct{}
	changed          []Target
	held             []Target
	forms            bool
}

func PlanReplace(ctx context.Context, q store.Queryer, fromKind, fromID string, found []text.Ref, insertedAt *time.Time) (Replacement, error) {
	held, err := HeldTargets(ctx, q, fromKind, fromID)
	if err != nil {
		return Replacement{}, err
	}
	return PlanReplaceFrom(held, fromKind, fromID, found, insertedAt), nil
}

// HeldTargets reads what a source's stored references name, as the tables' owner: a target that the writer may not
// see has to be taken back with the others, and its change counted. Only the write and its event may use the answer.
func HeldTargets(ctx context.Context, q store.Queryer, fromKind, fromID string) ([]Target, error) {
	var held []Target
	err := store.AsOwnerIn(ctx, q, store.OwnerWritesTextReferences, func(q store.Queryer) error {
		var err error
		held, err = scanTargets(q.Query(ctx, heldTargetsStatement, fromKind, fromID, nodeKinds))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read references: %w", err)
	}
	return held, nil
}

// QueueHeldTargets is HeldTargets queued on a batch that its caller sends on tx.
func QueueHeldTargets(ctx context.Context, tx pgx.Tx, b *pgx.Batch, fromKind, fromID string, held *[]Target) error {
	return store.QueueReadAsOwner(ctx, tx, b, store.OwnerWritesTextReferences, func(b *pgx.Batch) {
		b.Queue(heldTargetsStatement, fromKind, fromID, nodeKinds).Query(func(rows pgx.Rows) error {
			targets, err := scanTargets(rows, nil)
			if err != nil {
				return fmt.Errorf("read references: %w", err)
			}
			*held = targets
			return nil
		})
	})
}

const heldTargetsStatement = `
		select to_kind, to_id from refs where from_kind = $1 and from_id = $2 and to_kind = any($3)
	`

func PlanReplaceFrom(held []Target, fromKind, fromID string, found []text.Ref, insertedAt *time.Time) Replacement {
	kinds, ids := refTargets(found)
	cited := make(map[Target]struct{}, len(kinds))
	after := make([]Target, len(kinds))
	for index := range kinds {
		after[index] = Target{Kind: kinds[index], ID: ids[index]}
		cited[after[index]] = struct{}{}
	}
	stored := make(map[Target]struct{}, len(held))
	changed := []Target{}
	for _, target := range held {
		stored[target] = struct{}{}
		if _, kept := cited[target]; !kept {
			changed = append(changed, target)
		}
	}
	for _, target := range after {
		if _, kept := stored[target]; !kept {
			changed = append(changed, target)
		}
	}
	return Replacement{fromKind: fromKind, fromID: fromID, kinds: kinds, ids: ids, insertedAt: insertedAt, stored: stored, changed: changed, held: after}
}

func (r Replacement) Changed() []Target {
	return r.changed
}

func (r Replacement) Held() []Target {
	return r.held
}

func (r Replacement) SettlingForms() Replacement {
	r.forms = true
	return r
}

func (r Replacement) Queue(b *store.WriteBatch) {
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		r.queueClear(b)
		r.queueInsert(b, r.kinds, r.ids)
		queueSettleSourceOwed(b, r.fromKind, r.fromID, r.forms)
	})
}

// QueueWithExcerpts queues the replacement and records at version the excerpts of the mentions that
// it adds. It sends no excerpt of a mention the document already held: ExcerptRecord.Queue, queued
// behind it, writes those that differ.
func (r Replacement) QueueWithExcerpts(b *store.WriteBatch, version int, excerpts map[Target]model.GraphExcerpt) {
	if excerpts == nil || r.fromKind != "artifact" {
		r.Queue(b)
		return
	}
	var keptKinds, keptIDs, newKinds, newIDs []string
	var blockIDs, texts []*string
	for _, target := range r.held {
		if _, kept := r.stored[target]; kept {
			keptKinds, keptIDs = append(keptKinds, target.Kind), append(keptIDs, target.ID)
			continue
		}
		var blockID, excerptText *string
		if excerpt, found := excerpts[target]; found {
			blockID, excerptText = &excerpt.BlockID, &excerpt.Text
		}
		newKinds, newIDs = append(newKinds, target.Kind), append(newIDs, target.ID)
		blockIDs, texts = append(blockIDs, blockID), append(texts, excerptText)
	}
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		r.queueClear(b)
		r.queueInsert(b, keptKinds, keptIDs)
		if len(newKinds) > 0 {
			b.Queue("write reference with excerpts", insertReferencesWithExcerptsStatement,
				r.fromKind, r.fromID, newKinds, newIDs, r.insertedAt, version, blockIDs, texts)
		}
		queueSettleSourceOwed(b, r.fromKind, r.fromID, r.forms)
	})
}

// unheldReference leaves out the references that stand already. Postgres runs a before-insert trigger for each row
// proposed to an insert before it finds the row's conflict, and most references of an edited text stand unchanged. The
// owner's lock, which every writer of a source's references holds, keeps a reference found here until the write ends.
//
// Every comparison of a text's links with those that stand is a `not in`: Postgres answers it from a hash table while
// it expects the list to fit in work_mem, which takes some 55,000 links by default. The generic plan of a prepared
// statement expects ten entries of an array parameter, and may compare every pair of a `not exists`. A `not in` finds
// nothing beside a null, and no value compared here is null.
const unheldReference = `
	where (target.kind, target.id) not in (
		select standing.to_kind, standing.to_id from refs standing
		where standing.from_kind = $1 and standing.from_id = $2)`

const insertReferencesStatement = `
	insert into refs (from_kind, from_id, to_kind, to_id, created_at)
	select $1, $2, target.kind, target.id, coalesce($5::timestamptz, now())
	from unnest($3::text[], $4::text[]) as target(kind, id)` + unheldReference + `
	on conflict (from_kind, from_id, to_kind, to_id) do nothing
`

const insertReferencesWithExcerptsStatement = `
	insert into refs (from_kind, from_id, to_kind, to_id, created_at, excerpt_version, excerpt_block_id, excerpt_text)
	select $1, $2, target.kind, target.id, coalesce($5::timestamptz, now()), $6, target.block_id, target.text
	from unnest($3::text[], $4::text[], $7::text[], $8::text[]) as target(kind, id, block_id, text)` + unheldReference + `
	on conflict (from_kind, from_id, to_kind, to_id) do nothing
`

func (r Replacement) queueClear(b *store.WriteBatch) {
	b.Queue("clear references", `
		delete from refs
		where from_kind = $1 and from_id = $2 and to_kind = any($5)
		  and (to_kind, to_id) not in (select target.kind, target.id from unnest($3::text[], $4::text[]) as target(kind, id))
	`, r.fromKind, r.fromID, r.kinds, r.ids, nodeKinds)
}

func (r Replacement) queueInsert(b *store.WriteBatch, kinds, ids []string) {
	if len(kinds) > 0 {
		b.Queue("write reference", insertReferencesStatement, r.fromKind, r.fromID, kinds, ids, r.insertedAt)
	}
}

func queueSettleSourceOwed(b *store.WriteBatch, fromKind, fromID string, forms bool) {
	id, ok := canonicalUUID(fromID)
	if !ok {
		return
	}
	statement := `delete from refs_grammar_owed where kind = $1 and id = $2::uuid`
	if forms {
		statement = `
			with grammar as (delete from refs_grammar_owed where kind = $1 and id = $2::uuid)
			delete from refs_forms_owed where kind = $1 and id = $2::uuid`
	}
	b.Queue(fmt.Sprintf("settle the index owed by %s %s", fromKind, fromID), statement, fromKind, id)
	// kept for one release: decisions-ref-repair
	// kept for one release: store-forms-ref-repair
	// kept for one release: result-forms-ref-repair
	// kept for one release: one-source-ref-repair
	if forms {
		b.Queue(fmt.Sprintf("settle the relayed forms index owed by %s %s", fromKind, fromID),
			settleRelayedFormsStatement, fromKind, id)
	}
}

func scanTargets(rows pgx.Rows, err error) ([]Target, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changed := []Target{}
	for rows.Next() {
		var target Target
		if err := rows.Scan(&target.Kind, &target.ID); err != nil {
			return nil, err
		}
		changed = append(changed, target)
	}
	return changed, rows.Err()
}

func TargetOf(ref text.Ref) (Target, bool) {
	if ref.Kind == "url" || ref.IsParty() {
		return Target{}, false
	}
	kind := ref.Kind
	if kind == "block" && ref.Item != "" {
		kind = ItemKind(ref.Item).BlockKind()
	}
	return Target{Kind: kind, ID: text.TargetID(ref)}, true
}

func refTargets(found []text.Ref) ([]string, []string) {
	kinds, ids := []string{}, []string{}
	seen := make(map[Target]struct{})
	for _, ref := range found {
		target, ok := TargetOf(ref)
		if !ok {
			continue
		}
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		kinds = append(kinds, target.Kind)
		ids = append(ids, target.ID)
	}
	return kinds, ids
}

func Stamp(ctx context.Context, tx pgx.Tx, fromKind, fromID string, eventID int64) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueStamp(b, fromKind, fromID, &eventID)
		return nil
	})
}

func QueueStamp(b *store.WriteBatch, fromKind, fromID string) {
	queueStamp(b, fromKind, fromID, nil)
}

func queueStamp(b *store.WriteBatch, fromKind, fromID string, eventID *int64) {
	refsID, refsArgs := store.LatestEventID, []any{fromKind, fromID}
	blocksID, blocksArgs := store.LatestEventID, []any{fromID}
	if eventID != nil {
		refsID, refsArgs = "$3", append(refsArgs, *eventID)
		blocksID, blocksArgs = "$2", append(blocksArgs, *eventID)
	}
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		b.Queue("stamp references", `
		update refs set source_seq = `+refsID+`
		where `+unstampedRefs("$1", "$2"), refsArgs...)
		_, unstamped, held := unstampedBlockRefs(fromKind, fromID, "$1")
		switch {
		case !held:
			return
		case fromKind == "artifact":
			restore := b.QueueStatementTimeout(blockRefsStampStatementTimeout)
			b.Queue("stamp block references", `update block_refs set source_seq = `+blocksID+` where `+unstamped, blocksArgs...)
			restore()
		default:
			tables, _ := ItemKind(fromKind).tables()
			b.Queue("stamp block references", `update `+tables.refs+` set source_seq = `+blocksID+` where `+unstamped, blocksArgs...)
		}
	})
}

const blockRefsStampStatementTimeout = 150 * time.Second

func Unstamped(ctx context.Context, q store.Queryer, fromKind, fromID string) (bool, error) {
	query, args := `select exists (select 1 from refs where `+unstampedRefs("$1", "$2")+`)`, []any{fromKind, fromID}
	if table, unstamped, held := unstampedBlockRefs(fromKind, fromID, "$3"); held {
		query += ` or exists (select 1 from ` + table + ` where ` + unstamped + `)`
		args = append(args, fromID)
	}
	var found bool
	if err := q.QueryRow(ctx, query, args...).Scan(&found); err != nil {
		return false, fmt.Errorf("read whether %s %s holds an edge with no provenance: %w", fromKind, fromID, err)
	}
	return found, nil
}

func unstampedRefs(kind, id string) string {
	return `from_kind = ` + kind + ` and from_id = ` + id + ` and source_seq is null`
}

func unstampedBlockRefs(fromKind, fromID, id string) (table, unstamped string, held bool) {
	switch fromKind {
	case "artifact":
		return "block_refs", `artifact_id = ` + id + ` and source_seq is null`, true
	case string(ItemComment), string(ItemMessage), string(ItemAsk):
		if uuid.Validate(fromID) != nil {
			return "", "", false
		}
		tables, _ := ItemKind(fromKind).tables()
		return tables.refs, tables.item + ` = ` + id + `::uuid and source_seq is null`, true
	}
	return "", "", false
}

const CountedChangeLimit = contracts.CountedReferenceLimit

var countedKinds = [...]string{"issue", "ask", "artifact", "block"}

// CountedChanges resolves the targets that a write moved to what its event names. It reads as the tables' owner
// under rule, the one that the write itself runs under, so that the event is complete where the writer may not see
// a target. The event's readers get what they may see of it. Past the limit it asks what the writers see (writersSee),
// since only that counts towards the limit (model.ReferenceChanges).
func CountedChanges(ctx context.Context, q store.Queryer, rule store.OwnerRule, changed []Target) (model.ReferenceChanges, error) {
	var changes model.ReferenceChanges
	err := store.AsOwnerIn(ctx, q, rule, func(owner store.Queryer) error {
		references, err := changedReferences(ctx, owner, changed)
		if err != nil {
			return err
		}
		named := make(map[string]int, len(countedKinds))
		for _, reference := range references {
			named[reference.Kind]++
		}
		if !slices.ContainsFunc(countedKinds[:], func(kind string) bool { return named[kind] > CountedChangeLimit }) {
			changes.Targets = append(changes.Targets, references...)
			return nil
		}
		changes, err = withinLimit(ctx, q, owner, references, named)
		return err
	})
	return changes, err
}

func changedReferences(ctx context.Context, q store.Queryer, changed []Target) ([]model.ChangedReference, error) {
	type counted struct{ target, lookup Target }
	lookups := map[string][]string{}
	ordered := make([]counted, 0, len(changed))
	seen := make(map[[2]string]struct{}, len(changed))
	for _, target := range changed {
		if kind, itemID, _, ok := ParseItemBlockNode(target.ID); ok && target.Kind == kind.BlockKind() {
			target = Target{Kind: string(kind), ID: itemID}
		}
		if _, duplicate := seen[[2]string{target.Kind, target.ID}]; duplicate {
			continue
		}
		seen[[2]string{target.Kind, target.ID}] = struct{}{}
		lookup := target
		if target.Kind == "block" {
			document, _, _ := strings.Cut(target.ID, "#")
			lookup = Target{Kind: "artifact", ID: document}
		}
		lookups[lookup.Kind] = append(lookups[lookup.Kind], lookup.ID)
		ordered = append(ordered, counted{target: target, lookup: lookup})
	}
	issueKeys, err := resolveIssueTargets(ctx, q, lookups["issue"])
	if err != nil {
		return nil, err
	}
	issues := make(map[string]resolvedTarget, len(issueKeys))
	for key := range issueKeys {
		issues[key] = resolvedTarget{reference: &model.ChangedReference{Kind: "issue", ID: key, Project: referenceIssueProject(key)}}
	}
	asks, err := resolveAskTargets(ctx, q, lookups["ask"])
	if err != nil {
		return nil, err
	}
	artifacts, err := resolveArtifactTargets(ctx, q, lookups["artifact"])
	if err != nil {
		return nil, err
	}
	comments, err := resolveItemIssues(ctx, q, ItemComment, lookups["comment"])
	if err != nil {
		return nil, err
	}
	messages, err := resolveItemIssues(ctx, q, ItemMessage, lookups["message"])
	if err != nil {
		return nil, err
	}
	resolved := map[string]map[string]resolvedTarget{
		"issue": issues, "ask": asks, "artifact": artifacts, "comment": comments, "message": messages,
	}
	references := make([]model.ChangedReference, 0, len(ordered))
	owners := make([]string, 0, len(ordered))
	for _, change := range ordered {
		entry, found := resolved[change.lookup.Kind][change.lookup.ID]
		if !found {
			continue
		}
		if change.target.Kind == "block" {
			entry = blockTarget(entry, change.target.ID)
		}
		if entry.reference != nil {
			references = append(references, *entry.reference)
		}
		if entry.issue != "" {
			owners = append(owners, entry.issue)
		}
	}
	issuesNamed := make(map[string]struct{}, len(references)+len(owners))
	for _, reference := range references {
		if reference.Kind == "issue" {
			issuesNamed[reference.ID] = struct{}{}
		}
	}
	for _, owner := range owners {
		if _, named := issuesNamed[owner]; named {
			continue
		}
		issuesNamed[owner] = struct{}{}
		references = append(references, model.ChangedReference{Kind: "issue", ID: owner, Project: referenceIssueProject(owner)})
	}
	return references, nil
}

func withinLimit(ctx context.Context, q, owner store.Queryer, references []model.ChangedReference, named map[string]int) (model.ReferenceChanges, error) {
	changes := model.ReferenceChanges{}
	writersSee, err := writersSee(ctx, q, references)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	everybodySees, err := seenByEach(ctx, owner, []model.Actor{{}})
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	counted, public := make(map[string]int, len(countedKinds)), make(map[string]int, len(countedKinds))
	inProjects := make(projectCounts, len(countedKinds))
	for _, reference := range references {
		if writersSee(reference) {
			counted[reference.Kind]++
		}
		if everybodySees(reference) {
			public[reference.Kind]++
			inProjects.add(reference)
		}
	}
	for _, kind := range countedKinds {
		if counted[kind] > CountedChangeLimit {
			changes.TruncatedKinds = append(changes.TruncatedKinds, kind)
		}
	}
	changes.TruncatedProjects = inProjects.pastLimit(changes.TruncatedKinds)
	beside := make(map[string]int, len(countedKinds))
	for _, reference := range references {
		kind := reference.Kind
		if counted[kind] <= CountedChangeLimit && (named[kind] <= CountedChangeLimit || writersSee(reference)) {
			changes.Targets = append(changes.Targets, reference)
			continue
		}
		if counted[kind] > CountedChangeLimit && (public[kind] > CountedChangeLimit || !everybodySees(reference)) || beside[kind] == CountedChangeLimit {
			continue
		}
		changes.Beside = append(changes.Beside, reference)
		beside[kind]++
	}
	return changes, nil
}

func writersSee(ctx context.Context, q store.Queryer, references []model.ChangedReference) (func(model.ChangedReference) bool, error) {
	var keys []string
	for _, reference := range references {
		if reference.Project != nil && *reference.Project != "" && !slices.Contains(keys, *reference.Project) {
			keys = append(keys, *reference.Project)
		}
	}
	var projects []string
	var restricted, open bool
	if err := q.QueryRow(ctx, `
		select array(select key from projects where key = any($1)), row_security_active('public.projects'), public.dispatch_viewer_open()
	`, keys).Scan(&projects, &restricted, &open); err != nil {
		return nil, fmt.Errorf("read which projects of the changed references the writer sees: %w", err)
	}
	namedWritersSee, err := seenByEach(ctx, q, writersOf(ctx))
	if err != nil {
		return nil, err
	}
	return func(reference model.ChangedReference) bool {
		seen := open
		if reference.Project != nil && *reference.Project != "" {
			seen = slices.Contains(projects, *reference.Project)
		}
		return (seen || !restricted) && namedWritersSee(reference)
	}, nil
}

type projectCounts map[string]map[string]int

func (counts projectCounts) add(reference model.ChangedReference) {
	if reference.Project == nil || *reference.Project == "" {
		return
	}
	if counts[reference.Kind] == nil {
		counts[reference.Kind] = map[string]int{}
	}
	counts[reference.Kind][*reference.Project]++
}

func (counts projectCounts) pastLimit(kinds []string) map[string]map[string]int {
	var past map[string]map[string]int
	for _, kind := range kinds {
		total := 0
		for _, count := range counts[kind] {
			total += count
		}
		if total <= CountedChangeLimit {
			continue
		}
		if past == nil {
			past = map[string]map[string]int{}
		}
		past[kind] = counts[kind]
	}
	return past
}

func seenByEach(ctx context.Context, q store.Queryer, writers []model.Actor) (func(model.ChangedReference) bool, error) {
	viewers := make([]model.Viewer, len(writers))
	for index, writer := range writers {
		var err error
		if viewers[index], err = access.RecordedViewer(ctx, q, writer); err != nil {
			return nil, err
		}
	}
	return func(reference model.ChangedReference) bool {
		return !slices.ContainsFunc(viewers, func(viewer model.Viewer) bool {
			if access.SeesEveryRow(viewer) {
				return false
			}
			if reference.Project == nil || *reference.Project == "" {
				return !viewer.Open
			}
			return !slices.Contains(viewer.Sees, *reference.Project)
		})
	}, nil
}

type resolvedTarget struct {
	reference *model.ChangedReference
	issue     string
}

func blockTarget(document resolvedTarget, nodeID string) resolvedTarget {
	_, blockID, _ := strings.Cut(nodeID, "#")
	artifactID := document.reference.ID
	return resolvedTarget{
		reference: &model.ChangedReference{
			Kind:       "block",
			ID:         nodeID,
			ArtifactID: &artifactID,
			Ref:        BlockRef(document.reference.Ref, blockID),
			Project:    document.reference.Project,
		},
		issue: document.issue,
	}
}

// MergeChanges joins what two parts of one write moved into what its event names. Two lists can pass the limit
// together alone, so it asks again what the writers see.
func MergeChanges(ctx context.Context, q store.Queryer, first, second model.ReferenceChanges) (model.ReferenceChanges, error) {
	truncated := make(map[string]bool, len(countedKinds))
	for _, kind := range slices.Concat(first.TruncatedKinds, second.TruncatedKinds) {
		truncated[kind] = true
	}
	references := make([]model.ChangedReference, 0, len(first.Targets)+len(second.Targets))
	seen := make(map[[2]string]struct{}, len(first.Targets)+len(second.Targets))
	named := make(map[string]int, len(countedKinds))
	for _, reference := range slices.Concat(first.Targets, second.Targets) {
		key := [2]string{reference.Kind, reference.ID}
		if _, duplicate := seen[key]; duplicate || truncated[reference.Kind] {
			continue
		}
		seen[key] = struct{}{}
		references = append(references, reference)
		named[reference.Kind]++
	}
	pastLimit := func(kind string) bool { return named[kind] > CountedChangeLimit }
	besides := slices.Concat(first.Beside, second.Beside)
	if slices.ContainsFunc(countedKinds[:], pastLimit) {
		writersSee, err := writersSee(ctx, q, references)
		if err != nil {
			return model.ReferenceChanges{}, err
		}
		references = slices.DeleteFunc(references, func(reference model.ChangedReference) bool {
			if !pastLimit(reference.Kind) || writersSee(reference) {
				return false
			}
			besides = append(besides, reference)
			return true
		})
		clear(named)
		for _, reference := range references {
			named[reference.Kind]++
		}
	}
	merged := model.ReferenceChanges{}
	for _, kind := range countedKinds {
		if truncated[kind] || pastLimit(kind) {
			merged.TruncatedKinds = append(merged.TruncatedKinds, kind)
		}
	}
	listed := make(map[[2]string]struct{}, len(seen))
	for _, reference := range references {
		listed[[2]string{reference.Kind, reference.ID}] = struct{}{}
		if !pastLimit(reference.Kind) {
			merged.Targets = append(merged.Targets, reference)
		}
	}
	beside := make(map[string]int, len(countedKinds))
	for _, reference := range besides {
		key := [2]string{reference.Kind, reference.ID}
		if _, duplicate := listed[key]; duplicate || beside[reference.Kind] == CountedChangeLimit {
			continue
		}
		listed[key] = struct{}{}
		merged.Beside = append(merged.Beside, reference)
		beside[reference.Kind]++
	}
	if merged.Truncated() {
		merged.TruncatedProjects = mergedProjects(first, second).pastLimit(merged.TruncatedKinds)
	}
	return merged, nil
}

func mergedProjects(first, second model.ReferenceChanges) projectCounts {
	counts := make(projectCounts, len(countedKinds))
	seen := map[[2]string]struct{}{}
	for _, reference := range slices.Concat(first.Named(), second.Named()) {
		key := [2]string{reference.Kind, reference.ID}
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			counts.add(reference)
		}
	}
	for _, part := range [...]model.ReferenceChanges{first, second} {
		for kind, projects := range part.TruncatedProjects {
			if counts[kind] == nil {
				counts[kind] = map[string]int{}
			}
			for project, count := range projects {
				counts[kind][project] = max(counts[kind][project], count)
			}
		}
	}
	return counts
}

func resolveIssueTargets(ctx context.Context, q store.Queryer, keys []string) (map[string]struct{}, error) {
	found := map[string]struct{}{}
	if len(keys) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `select key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("resolve changed issue references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan changed issue reference: %w", err)
		}
		found[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, keys, func(pending Pending, key string) (struct{}, bool) {
		return struct{}{}, pending.PendingIssue(key)
	})
	return found, nil
}

func resolveAskTargets(ctx context.Context, q store.Queryer, ids []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	addressable := uuidsOf(ids)
	if len(addressable) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.issue_key, a.artifact_id::text,
		       coalesce(a.project_key, (select i.project_key from issues i where i.key = a.issue_key),
		                (select d.project_key from artifacts d where d.id = a.artifact_id), '')
		from asks a
		where a.id = any($1)
	`, addressable)
	if err != nil {
		return nil, fmt.Errorf("resolve changed ask references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		reference := model.ChangedReference{Kind: "ask"}
		if err := rows.Scan(&reference.ID, &reference.IssueKey, &reference.ArtifactID, &reference.Project); err != nil {
			return nil, fmt.Errorf("scan changed ask reference: %w", err)
		}
		found[reference.ID] = askTarget(reference)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, ids, func(pending Pending, id string) (resolvedTarget, bool) {
		ask, queued := pending.PendingAsk(id)
		if !queued {
			return resolvedTarget{}, false
		}
		return askTarget(model.ChangedReference{Kind: "ask", ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Project: ask.Project}), true
	})
	return found, nil
}

func askTarget(reference model.ChangedReference) resolvedTarget {
	target := resolvedTarget{reference: &reference}
	if reference.IssueKey != nil {
		target.issue = *reference.IssueKey
	}
	return target
}

func referenceIssueProject(key string) *string {
	project, valid := contracts.IssueProject(key)
	if !valid {
		return nil
	}
	return &project
}

func uuidsOf(ids []string) []uuid.UUID {
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if value, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, value)
		}
	}
	return parsed
}

func resolveArtifactTargets(ctx context.Context, q store.Queryer, refKeys []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	if len(refKeys) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary,
		       coalesce(a.subject_project, a.project_key, (select i.project_key from issues i where i.key = a.issue_key), '')
		from artifacts a
		where a.ref_key = any($1)
	`, refKeys)
	if err != nil {
		return nil, fmt.Errorf("resolve changed artifact references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, refKey, project, slug, kind string
		var issueKey, session *string
		var primary bool
		var placement *string
		if err := rows.Scan(&id, &refKey, &issueKey, &project, &session, &slug, &kind, &primary, &placement); err != nil {
			return nil, fmt.Errorf("scan changed artifact reference: %w", err)
		}
		artifact := resolvedTarget{reference: &model.ChangedReference{
			Kind:    "artifact",
			ID:      id,
			Ref:     ArtifactRef(issueKey, project, session, slug, kind, primary),
			Project: placement,
		}}
		if issueKey != nil {
			artifact.issue = *issueKey
		}
		found[refKey] = artifact
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, refKeys, func(pending Pending, refKey string) (resolvedTarget, bool) {
		id, ref, project, queued := pending.PendingArtifact(refKey)
		if !queued {
			return resolvedTarget{}, false
		}
		return resolvedTarget{reference: &model.ChangedReference{Kind: "artifact", ID: id, Ref: ref, Project: &project}}, true
	})
	return found, nil
}

func resolveItemIssues(ctx context.Context, q store.Queryer, kind ItemKind, ids []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	addressable := uuidsOf(ids)
	if len(addressable) == 0 {
		return found, nil
	}
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select id::text, issue_key
		from `+tables.items+`
		where id = any($1) and issue_key is not null
	`, addressable)
	if err != nil {
		return nil, fmt.Errorf("resolve the issues of changed %s references: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, issueKey string
		if err := rows.Scan(&id, &issueKey); err != nil {
			return nil, fmt.Errorf("scan the issue of a changed %s reference: %w", kind, err)
		}
		found[id] = resolvedTarget{issue: issueKey}
	}
	return found, rows.Err()
}

func mergePending[Key comparable, Target any](
	ctx context.Context,
	found map[Key]Target,
	keys []Key,
	queued func(pending Pending, key Key) (Target, bool),
) {
	pending := pendingOf(ctx)
	if pending == nil {
		return
	}
	for _, key := range keys {
		if _, stored := found[key]; stored {
			continue
		}
		if target, ok := queued(pending, key); ok {
			found[key] = target
		}
	}
}

func ReferencedBy(ctx context.Context, q BatchQueryer, who model.Actor, refKey string, origins text.Origins) ([]model.ReferencedBy, error) {
	edges, err := resolveEdges(ctx, q, who, Query{
		Origins: origins, Direction: "in", Kind: "artifact", ID: refKey, Kinds: []string{"mentions"}, WholeDocuments: true,
	})
	if err != nil {
		return nil, err
	}
	references := make([]model.ReferencedBy, 0, len(edges))
	seen := make(map[[2]string]struct{}, len(edges))
	for _, edge := range edges {
		source := [2]string{edge.Node.Kind, edge.Node.ID}
		if _, listed := seen[source]; listed {
			continue
		}
		seen[source] = struct{}{}
		reference := model.ReferencedBy{
			Kind:     edge.Node.Kind,
			ID:       edge.Node.ID,
			IssueKey: edge.Node.IssueKey,
			Project:  edge.Node.Project,
			RefKey:   edge.refKey,
		}
		if edge.Excerpt != nil {
			reference.Excerpt = edge.Excerpt.Text
		}
		references = append(references, reference)
	}
	sort.Slice(references, func(left, right int) bool {
		if references[left].Kind != references[right].Kind {
			return references[left].Kind < references[right].Kind
		}
		return references[left].ID < references[right].ID
	})
	return references, nil
}

func Outgoing(ctx context.Context, q store.Queryer, who model.Actor, artifactID string) ([]model.OutgoingReference, error) {
	rows, err := q.Query(ctx, `
		select `+outgoingTargetColumns+`,
		       coalesce(v.number, 0), coalesce(v.named, false), v.summary, coalesce(v.authors, '[]'::jsonb), coalesce(v.created_at, timestamptz 'epoch'), `+versions.SizeOf("v")+`, v.mime, v.sha256
		`+outgoingFrom+`
		left join artifact_versions v on v.artifact_id = a.id
		`+outgoingMentionsWhere()+`
		order by e.to_kind, e.to_id, v.number
	`, artifactID, nodeKinds, VisibilityArg(who))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	outgoing := []model.OutgoingReference{}
	positions := make(map[string]int)
	for rows.Next() {
		var target outgoingTarget
		var authors []byte
		var version model.Version
		if err := rows.Scan(append(target.destinations(),
			&version.Number,
			&version.Named,
			&version.Summary,
			&authors,
			&version.CreatedAt,
			&version.Size,
			&version.MIME,
			&version.SHA256,
		)...); err != nil {
			return nil, err
		}
		artifact, err := target.resolved()
		if err != nil {
			return nil, err
		}
		reference := target.reference
		if artifact == nil {
			outgoing = append(outgoing, reference)
			continue
		}
		if err := json.Unmarshal(authors, &version.Authors); err != nil {
			return nil, fmt.Errorf("decode artifact version authors: %w", err)
		}
		if position, found := positions[reference.ToID]; found {
			outgoing[position].Artifact.Versions = append(outgoing[position].Artifact.Versions, version)
			continue
		}
		artifact.Versions = []model.Version{version}
		reference.Artifact = artifact
		positions[reference.ToID] = len(outgoing)
		outgoing = append(outgoing, reference)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, reference := range outgoing {
		if reference.Artifact != nil {
			model.StateFileTokens(reference.Artifact.Kind, reference.Artifact.Versions)
		}
	}
	return outgoing, nil
}

const outgoingTargetColumns = `e.to_kind, e.to_id,
		       a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, coalesce(a.ref_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), coalesce(a.kind, ''), coalesce(a.is_primary, false),
		       coalesce(a.created_by, '{}'::jsonb), coalesce(a.created_at, timestamptz 'epoch')`

const outgoingFrom = `from graph_edges e
		left join document_blocks d on e.to_kind = 'block' and d.node_id = e.to_id
		cross join lateral (
			select case e.to_kind when 'artifact' then e.to_id when 'block' then split_part(d.node_id, '#', 1) end as ref_key
			offset 0
		) named
		left join artifacts a on a.ref_key = named.ref_key`

type outgoingTarget struct {
	reference  model.OutgoingReference
	artifactID *string
	artifact   model.Artifact
	createdBy  []byte
}

func (o *outgoingTarget) destinations() []any {
	return []any{
		&o.reference.Kind,
		&o.reference.ToID,
		&o.artifactID,
		&o.artifact.IssueKey,
		&o.artifact.Project,
		&o.artifact.SessionID,
		&o.artifact.RefKey,
		&o.artifact.Slug,
		&o.artifact.Name,
		&o.artifact.Kind,
		&o.artifact.Primary,
		&o.createdBy,
		&o.artifact.CreatedAt,
	}
}

func (o *outgoingTarget) resolved() (*model.Artifact, error) {
	if o.artifactID == nil {
		return nil, nil
	}
	o.artifact.ID = *o.artifactID
	if err := json.Unmarshal(o.createdBy, &o.artifact.CreatedBy); err != nil {
		return nil, fmt.Errorf("decode artifact author: %w", err)
	}
	return &o.artifact, nil
}

func outgoingMentionsWhere() string {
	return `where e.from_kind = 'artifact' and e.from_id = $1 and e.kind = 'mentions' and e.to_kind = any($2)
		  and e.to_kind not in ` + itemBlockKinds + `
		  and (e.to_kind <> 'block' or d.node_id is not null)
		  and ` + VisibleKind("artifact", `(select s.ref_key from artifacts s where s.id = $1::text::uuid)`, "$3") + `
		  and ` + VisibleEnd(AnyKind, "e.to_kind", "e.to_id", true, "$3") + `
		  and (e.to_kind <> 'block' or ` + VisibleKind("artifact", "a.ref_key", "$3") + `)`
}

func OutgoingRows(ctx context.Context, q store.Queryer, who model.Actor, artifactID string) ([]model.OutgoingReference, error) {
	rows, err := q.Query(ctx, `
		select `+outgoingTargetColumns+`
		`+outgoingFrom+`
		`+outgoingMentionsWhere()+`
		order by e.to_kind, e.to_id
	`, artifactID, nodeKinds, VisibilityArg(who))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	outgoing := []model.OutgoingReference{}
	seen := make(map[string]struct{})
	for rows.Next() {
		var target outgoingTarget
		if err := rows.Scan(target.destinations()...); err != nil {
			return nil, err
		}
		reference := target.reference
		if target.artifactID != nil {
			if _, found := seen[reference.ToID]; found {
				continue
			}
			artifact, err := target.resolved()
			if err != nil {
				return nil, err
			}
			reference.Artifact = artifact
			seen[reference.ToID] = struct{}{}
		}
		outgoing = append(outgoing, reference)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return outgoing, nil
}
