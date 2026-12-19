package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An event names what its write moved to every reader of its feed (CountedChanges). It names only
// a target of the event's own project or of a public one (the plan owner's ruling on INFRA-6168's
// A1). Every full member who reads the feed reads such a target. A restricted member reads a public
// project only when they own it or its list names them (accessrule.PersonSeesProjectSQL), so the
// event can name to them a target they do not read. The event's project is its owner's, the row
// whose project the append records on it (events.lockEventOwner): an issue's, or a document's that
// no issue owns. A target of another private project is not named, so to a reader who does not read
// that project the event tells its record from a key no row holds, which is never named, apart in
// no way. While a project is private, a target of no project - a file of an agent's conversation,
// an ask on one - is not named either, since a restricted member of the event's project reads none
// (spec v21's decision d2, access.OpenClause; TD10407f's F2). While no project is private, such a
// target is named as main names it (R10407f's R5), also to a restricted member, whom their person
// row (people.member_kind) makes restricted whether or not a project is private. INFRA-6168's
// payload pass (api/payload_names.go) closes these gaps kind by kind, as plan-md v197 has it
// (dispatch://INFRA-6168/artifact/plan-md): slice 3 judges issue and project keys, references_changed
// among them; slice 4 document ids and ref_keys; slice 6 block addresses. The plan names no slice
// that judges an ask's id. Until a target's kind is judged, the event names it to a restricted
// member (the PR's Known limits). A reader who reads more than the event names resolves the rest
// through its own read, as every read of a count already holds the count to its reader.
//
// Each resolver of CountedChanges answers this test beside each row it reads (eventHides), in the
// statement it already sends, so holding the targets to the event costs no statement of its own.

// eventOwner is the owner of the event CountedChanges names targets for, as the two parameters
// eventHides reads it by: the key of an issue owner and the uuid of a document owner, each nil
// where the owner is not of that kind, and both nil for an event of no owner (a direct message's),
// which names no private target.
type eventOwner struct {
	issue    *string
	document *uuid.UUID
}

// ownerOfEvent is owner as eventHides reads it (eventOwner). An owner of another kind, or a
// document owner whose key is no uuid, is refused: no event of a write that counts its targets has
// one, and reading it as no owner would hide the targets of the event's own project with no word.
func ownerOfEvent(owner *store.Owner) (eventOwner, error) {
	if owner == nil {
		return eventOwner{}, nil
	}
	switch owner.Kind {
	case store.OwnerIssue:
		return eventOwner{issue: &owner.Key}, nil
	case store.OwnerArtifact:
		id, err := uuid.Parse(owner.Key)
		if err != nil {
			return eventOwner{}, fmt.Errorf("name changed references for the event of document %q: %w", owner.Key, err)
		}
		return eventOwner{document: &id}, nil
	}
	return eventOwner{}, fmt.Errorf("name changed references for an event of a %s owner, which no write that counts its targets appends", owner.Kind)
}

// eventHides is the SQL test, over the projects row alias project of a target's project, of
// whether the event of the owner the parameters issueParam and artifactParam name (eventOwner)
// hides the target: the target belongs to a private project the event's is not
// (access.HiddenPrivateProjectClause, over a viewer that sees the event's project alone), or to no
// project (alias null) while some project is private. The event's project and whether a project
// is private are read by subqueries of no row of the statement's, which Postgres reads once: the
// issue owner's project, else the document owner's, its own or its issue's. An owner the
// transaction has only queued - a new issue, a new project document - is no row the subquery
// reads, so its event names no private target: the write is that owner's first, and its readers
// read the owner's own content through their reads.
func eventHides(project, issueParam, artifactParam string) string {
	event := `coalesce(
		(select event_issue.project_key from issues event_issue where event_issue.key = ` + issueParam + `),
		(select coalesce(event_document.project_key, event_document_issue.project_key)
		 from artifacts event_document
		 left join issues event_document_issue on event_document_issue.key = event_document.issue_key
		 where event_document.id = ` + artifactParam + `))`
	return `((` + project + `.key is null and exists (select 1 from projects any_private where any_private.visibility = 'private')) or ` +
		access.HiddenPrivateProjectClause(project+`.key`, `jsonb_build_object('sees', jsonb_build_array(`+event+`))`) + `)`
}

// CountedChanges names the changed targets a reader refreshes by name — an issue (its detail, its
// count and its references read), an ask (every list that carries the ask row, plus the human
// Inbox), a document or file (its Referenced by panel) and a block of a document (its own panel
// and every link to it, which read one graph read, and its document's panel, which lists the
// edges at its blocks) — in the shape those readers are keyed by. A part of an ask is named as its
// ask, whose cards and panel are what a link to one of its parts moves. Comments, messages, their
// blocks and components are not named themselves: nothing counts them, and their panels refresh
// on the graph itself.
//
// A target that is an issue's own content — a document of the issue or a block of one, an ask of
// it or a part of one, a comment or a message on it or a block of either — also names that issue:
// the issue's references read lists what links into its content, so a link added to or removed
// from that content changes the read, and a page holding it refreshes it on a target of kind issue
// (dispatch://INFRA-4704, R6). Each such issue is named once, after every target named above, in
// the order of its first content target, and not where the write names it already. Content no
// issue owns (a project's or an agent's document, the ask or the comment of a project document, a
// direct message) names no issue, and nor does a document this transaction has only queued: the
// write that queues it appends an event of the document's own issue, which refreshes that issue's
// read. Each target's issue is read by key: a document's and an ask's from the row the target is
// resolved by, and a comment's and a message's, a block's through the item its node id names, by
// one primary key read of each kind.
//
// A kind with more than CountedChangeLimit named targets, the issues of content targets counted
// among the issues, names none of them and is listed in TruncatedKinds, and the reader falls back
// to refreshing every read of that kind; the other kinds are still named.
//
// owner is the owner of the event that names the targets, the issue or the document no issue owns
// whose project the append records on it (store.OwnerOf), and nil for an event of no owner. A
// target the event hides (eventHides) - of a private project other than the event's, or of no
// project - is not named, nor counted toward the limit, nor is the issue whose content it is.
//
// A reference the grammar accepts need not address anything: `dispatch://CORE-1/ask/hello`
// parses and is stored, so every lookup here compares text and a target that resolves to no
// row is simply not named. A write must never fail because of what its body cites, with one
// exception: a typed block's `block[]` attribute is a schema field, not prose, and an agent's or
// API write introducing a pointer is refused when it names a block of a type the attribute's
// targets do not allow, a block no document holds, or a block outside the issues and documents
// the attribute may point into (pmdoc.CheckBlockPointers). A browser's edit is never refused, so
// a pointer it leaves at a block no document holds stays unresolved.
func CountedChanges(ctx context.Context, q store.Queryer, owner *store.Owner, changed []Target) (model.ReferenceChanges, error) {
	event, err := ownerOfEvent(owner)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	// counted is a target to name and the target it is resolved by: a block is resolved through
	// its document, the ref_key before the first '#', and any other target as itself.
	type counted struct{ target, lookup Target }
	// lookups is the ids of each kind of target to resolve, in the targets' order.
	lookups := map[string][]string{}
	ordered := make([]counted, 0, len(changed))
	seen := make(map[[2]string]struct{}, len(changed))
	for _, target := range changed {
		// A block of an ask, a comment or a message is counted as its item, the one its node id
		// names, so two blocks of one item, or a block and the item's own row, count that item
		// once.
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
	issues, err := resolveChangedIssues(ctx, q, event, lookups["issue"])
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	asks, err := resolveAskTargets(ctx, q, event, lookups["ask"])
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	artifacts, err := resolveArtifactTargets(ctx, q, event, lookups["artifact"])
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	comments, err := resolveItemIssues(ctx, q, event, ItemComment, lookups["comment"])
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	messages, err := resolveItemIssues(ctx, q, event, ItemMessage, lookups["message"])
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	// resolved is each kind's resolved targets, keyed as the targets of that kind are looked up.
	// A target of a kind none resolves names nothing.
	resolved := map[string]map[string]resolvedTarget{
		"issue": issues, "ask": asks, "artifact": artifacts, "comment": comments, "message": messages,
	}
	references := make([]model.ChangedReference, 0, len(ordered))
	// owners is the issue of each content target, in the targets' order, an issue as often as
	// its content is changed.
	owners := make([]string, 0, len(ordered))
	for _, change := range ordered {
		// A target the event hides names nothing, nor does the issue whose content it is, which
		// belongs to the same project.
		entry, found := resolved[change.lookup.Kind][change.lookup.ID]
		if !found || entry.hidden {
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
	for _, issue := range owners {
		if _, named := issuesNamed[issue]; named {
			continue
		}
		issuesNamed[issue] = struct{}{}
		references = append(references, model.ChangedReference{Kind: "issue", ID: issue})
	}
	named := make(map[string]int, len(countedKinds))
	for _, reference := range references {
		named[reference.Kind]++
	}
	changes := model.ReferenceChanges{}
	for _, kind := range countedKinds {
		if named[kind] > CountedChangeLimit {
			changes.TruncatedKinds = append(changes.TruncatedKinds, kind)
		}
	}
	for _, reference := range references {
		if named[reference.Kind] <= CountedChangeLimit {
			changes.Targets = append(changes.Targets, reference)
		}
	}
	return changes, nil
}

// resolvedTarget is a changed target as its resolver answers it for CountedChanges: reference,
// the entry its readers are keyed by, nil for a target named by its issue alone (a comment, a
// message), and issue, the key of the issue whose own content the target is, empty for a target
// that is no issue's content (an issue itself, and content no issue owns) and for a document the
// reading transaction has only queued. hidden is whether the event that names it hides it
// (eventHides); a row only queued hides nothing.
type resolvedTarget struct {
	reference *model.ChangedReference
	issue     string
	hidden    bool
}

// blockTarget is block nodeID of the document resolved as document, as CountedChanges names it:
// its node id, its document's uuid and its reference, the block's id after the first '#' under
// its document's reference (BlockRef), and the issue that owns the document.
func blockTarget(document resolvedTarget, nodeID string) resolvedTarget {
	_, blockID, _ := strings.Cut(nodeID, "#")
	artifactID := document.reference.ID
	return resolvedTarget{
		reference: &model.ChangedReference{
			Kind:       "block",
			ID:         nodeID,
			ArtifactID: &artifactID,
			Ref:        BlockRef(document.reference.Ref, blockID),
		},
		issue: document.issue,
	}
}

// resolveChangedIssues is which of keys names an issue, for CountedChanges, each with whether the
// event of event hides it (eventHides): the Reader's resolveIssueTargets, which every write of a
// text runs and which reads no project, with the join to the issue's project. An issue the reading
// transaction has only queued (Pending) is the write's own and hides nothing.
func resolveChangedIssues(ctx context.Context, q store.Queryer, event eventOwner, keys []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	if len(keys) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		select changed_issue.key, `+eventHides("changed_project", "$2", "$3")+`
		from issues changed_issue
		join projects changed_project on changed_project.key = changed_issue.project_key
		where changed_issue.key = any($1)
	`, keys, event.issue, event.document)
	if err != nil {
		return nil, fmt.Errorf("resolve changed issue references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var hidden bool
		if err := rows.Scan(&key, &hidden); err != nil {
			return nil, fmt.Errorf("scan changed issue reference: %w", err)
		}
		found[key] = changedIssue(key, hidden)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, keys, func(pending Pending, key string) (resolvedTarget, bool) {
		return changedIssue(key, false), pending.PendingIssue(key)
	})
	return found, nil
}

// changedIssue is the issue key names as CountedChanges names it: as itself, no issue's content.
func changedIssue(key string, hidden bool) resolvedTarget {
	return resolvedTarget{reference: &model.ChangedReference{Kind: "issue", ID: key}, hidden: hidden}
}

// resolveAskTargets skips a citation that is not a uuid rather than casting the column to text:
// `dispatch://CORE-1/ask/hello` parses and must never fail the write, and a target nothing can
// address resolves to nothing either way — while `id = any(...)` keeps the asks primary key,
// which matters because this runs inside the write transaction of every body that cites an ask.
//
// An ask whose row the reading transaction has queued and not written yet is named from what
// that insert writes (Pending), as the stored ones are: settlement opens the ask of every new
// question block of an edit in one transaction, so a `#id` naming another new block of that
// same edit is stored as the edge of an ask no read of the table answers for. Beside each stored
// ask it answers whether the event of event hides it (eventHides), held to the project of its
// issue, else of its document, that document's own or its issue's, and none for an ask on a file
// of an agent's conversation.
func resolveAskTargets(ctx context.Context, q store.Queryer, event eventOwner, ids []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	addressable := uuidsOf(ids)
	if len(addressable) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.issue_key, a.artifact_id::text, `+eventHides("changed_project", "$2", "$3")+`
		from asks a
		left join issues ask_issue on ask_issue.key = a.issue_key
		left join artifacts ask_document on ask_document.id = a.artifact_id
		left join issues ask_document_issue on ask_document_issue.key = ask_document.issue_key
		left join projects changed_project
			on changed_project.key = coalesce(ask_issue.project_key, ask_document.project_key, ask_document_issue.project_key)
		where a.id = any($1)
	`, addressable, event.issue, event.document)
	if err != nil {
		return nil, fmt.Errorf("resolve changed ask references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		reference := model.ChangedReference{Kind: "ask"}
		var hidden bool
		if err := rows.Scan(&reference.ID, &reference.IssueKey, &reference.ArtifactID, &hidden); err != nil {
			return nil, fmt.Errorf("scan changed ask reference: %w", err)
		}
		target := askTarget(reference)
		target.hidden = hidden
		found[reference.ID] = target
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, ids, func(pending Pending, id string) (resolvedTarget, bool) {
		ask, queued := pending.PendingAsk(id)
		if !queued {
			return resolvedTarget{}, false
		}
		return askTarget(model.ChangedReference{Kind: "ask", ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID}), true
	})
	return found, nil
}

// askTarget is the ask whose entry is reference as CountedChanges names it: that entry, and the
// issue it is on, the one whose content it is.
func askTarget(reference model.ChangedReference) resolvedTarget {
	target := resolvedTarget{reference: &reference}
	if reference.IssueKey != nil {
		target.issue = *reference.IssueKey
	}
	return target
}

// resolveArtifactTargets resolves cited artifacts by the ref_key `refs` stores for them, the
// address GET /api/v1/references?to= resolves too, into the entry a Referenced by panel is
// matched by: the artifact's uuid (its node id in that read) and its dispatch:// address (the
// reference the dashboard opens the panel on, refs.ArtifactRef), beside the issue that owns it
// (CountedChanges names that issue too), none for an artifact no issue owns (a project's, an
// agent's). Keyed by ref_key. A document whose artifacts row the reading transaction has queued
// and not written yet is resolved from what that insert writes (Pending), which names no issue:
// a new issue's spec citing its own address names a row this transaction has only queued. Beside
// each stored document it answers whether the event of event hides it (eventHides), held to its
// own project, else its issue's, and none for a file of an agent's conversation.
func resolveArtifactTargets(ctx context.Context, q store.Queryer, event eventOwner, refKeys []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	if len(refKeys) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary,
			`+eventHides("changed_project", "$2", "$3")+`
		from artifacts a
		left join issues document_issue on document_issue.key = a.issue_key
		left join projects changed_project on changed_project.key = coalesce(a.project_key, document_issue.project_key)
		where a.ref_key = any($1)
	`, refKeys, event.issue, event.document)
	if err != nil {
		return nil, fmt.Errorf("resolve changed artifact references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, refKey, project, slug, kind string
		var issueKey, session *string
		var primary, hidden bool
		if err := rows.Scan(&id, &refKey, &issueKey, &project, &session, &slug, &kind, &primary, &hidden); err != nil {
			return nil, fmt.Errorf("scan changed artifact reference: %w", err)
		}
		artifact := resolvedTarget{reference: &model.ChangedReference{
			Kind: "artifact",
			ID:   id,
			Ref:  ArtifactRef(issueKey, project, session, slug, kind, primary),
		}, hidden: hidden}
		if issueKey != nil {
			artifact.issue = *issueKey
		}
		found[refKey] = artifact
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mergePending(ctx, found, refKeys, func(pending Pending, refKey string) (resolvedTarget, bool) {
		id, ref, queued := pending.PendingArtifact(refKey)
		if !queued {
			return resolvedTarget{}, false
		}
		return resolvedTarget{reference: &model.ChangedReference{Kind: "artifact", ID: id, Ref: ref}}, true
	})
	return found, nil
}

// resolveItemIssues resolves each of ids that names a comment or a message of kind into the issue
// it is on, keyed by id, with no entry of its own (resolvedTarget): nothing counts a comment or a
// message. It reads the items table by its primary key in one statement. An id that is no uuid
// (uuidsOf), names no row, or names a row no issue owns - a comment of a project document, a
// direct message - answers nothing. Beside each it answers whether the event of event hides the
// item's issue (eventHides).
func resolveItemIssues(ctx context.Context, q store.Queryer, event eventOwner, kind ItemKind, ids []string) (map[string]resolvedTarget, error) {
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
		select item.id::text, item.issue_key, `+eventHides("changed_project", "$2", "$3")+`
		from `+tables.items+` item
		join issues item_issue on item_issue.key = item.issue_key
		join projects changed_project on changed_project.key = item_issue.project_key
		where item.id = any($1) and item.issue_key is not null
	`, addressable, event.issue, event.document)
	if err != nil {
		return nil, fmt.Errorf("resolve the issues of changed %s references: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, issueKey string
		var hidden bool
		if err := rows.Scan(&id, &issueKey, &hidden); err != nil {
			return nil, fmt.Errorf("scan the issue of a changed %s reference: %w", kind, err)
		}
		found[id] = resolvedTarget{issue: issueKey, hidden: hidden}
	}
	return found, rows.Err()
}
