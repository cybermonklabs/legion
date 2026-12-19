package refs

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An event names what its write moved to every reader of its feed (CountedChanges), so it names a
// target of a private project only where every such reader reads that project: in an event of
// that project itself. The event's project is its owner's, the row whose project the append
// records on it (events.lockEventOwner): an issue's, or a document's that no issue owns. A target
// of another private project is not named, so to a reader who does not read that project the event
// tells its record from a key no row holds, which is never named, apart in no way (INFRA-6168). A
// reader who reads more than the event's project resolves the rest through its own read, as every
// read of a count already holds the count to its reader. A target of a public project, and one of no
// project, is named as before.
//
// Each resolver of CountedChanges answers this test beside each row it reads (eventHides), in the
// statement it already sends, so holding the targets to the event costs no statement of its own.

// eventHides is the SQL test, over the projects row alias project of a target's project, of
// whether the event of the owner the parameters issueParam and artifactParam name (ownerParams)
// hides the target: its project is private and is not the event's. A target of no project row
// (alias null) is never hidden. The event's project is read by a subquery of no row of the
// statement's, which Postgres reads once: the issue owner's project, else the document owner's,
// its own or its issue's. An owner the transaction has only queued - a new issue, a new project
// document - is no row the subquery reads, so its event names no private target: the write is
// that owner's first, and its readers read the owner's own content through their reads.
func eventHides(project, issueParam, artifactParam string) string {
	return `coalesce(` + project + `.visibility = 'private' and ` + project + `.key is distinct from coalesce(
		(select event_issue.project_key from issues event_issue where event_issue.key = ` + issueParam + `),
		(select coalesce(event_document.project_key, event_document_issue.project_key)
		 from artifacts event_document
		 left join issues event_document_issue on event_document_issue.key = event_document.issue_key
		 where event_document.id = ` + artifactParam + `)
	), false)`
}

// ownerParams is the two parameters eventHides reads owner by: the key of an issue owner and the
// uuid of a document owner, each nil where owner is not of that kind, and both nil for an event of
// no owner (a direct message's), whose readers are held to the public projects alone.
func ownerParams(owner *store.Owner) (issue *string, artifact *uuid.UUID) {
	if owner == nil {
		return nil, nil
	}
	switch owner.Kind {
	case store.OwnerIssue:
		return &owner.Key, nil
	case store.OwnerArtifact:
		if id, err := uuid.Parse(owner.Key); err == nil {
			return nil, &id
		}
	}
	return nil, nil
}

// resolveChangedIssues is resolveIssueTargets for CountedChanges: which of keys names an issue,
// each with whether the event of owner hides it (eventHides). An issue the reading transaction
// has only queued (Pending) is the write's own and hides nothing.
func resolveChangedIssues(ctx context.Context, q store.Queryer, owner *store.Owner, keys []string) (map[string]resolvedTarget, error) {
	found := map[string]resolvedTarget{}
	if len(keys) == 0 {
		return found, nil
	}
	issueOwner, documentOwner := ownerParams(owner)
	rows, err := q.Query(ctx, `
		select changed_issue.key, `+eventHides("changed_project", "$2", "$3")+`
		from issues changed_issue
		join projects changed_project on changed_project.key = changed_issue.project_key
		where changed_issue.key = any($1)
	`, keys, issueOwner, documentOwner)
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
