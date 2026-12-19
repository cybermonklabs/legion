package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldToWriter is references, the targets CountedChanges names, less each one of a private project
// that writer, the author the write records, does not read now (access.RecordedViewer, the viewer
// the author's short ids resolve for). An event names its write's targets to every reader of its
// feed, whatever project each reads, so a private record the writer cannot read would be named to a
// reader who does not read it either, where a key no row holds is never named: the event would tell
// the two apart (INFRA-6168). A writer who reads the project names its record as before, so the
// project's own members' pages still refresh on it.
//
// An issue is held to its project, a document and a block of one to the document's project (its
// issue's, for an issue's document), and an ask to its issue's or its document's. One statement
// reads which of the named issues and documents belong to a private project, and the writer's
// projects are read only when it answers one, so a deployment with no private project, and a write
// that names none of a private project's records, reads nothing more. A target the transaction has
// only queued is no row the statement reads, and stays named: the write that queued it is the
// writer's own.
func heldToWriter(ctx context.Context, q store.Queryer, writer model.Actor, references []model.ChangedReference) ([]model.ChangedReference, error) {
	var issues []string
	var documents []uuid.UUID
	for _, reference := range references {
		kind, id := heldBy(reference)
		switch kind {
		case "issue":
			issues = append(issues, id)
		case "artifact":
			if parsed, err := uuid.Parse(id); err == nil {
				documents = append(documents, parsed)
			}
		}
	}
	if len(issues) == 0 && len(documents) == 0 {
		return references, nil
	}
	rows, err := q.Query(ctx, `
		select 'issue', i.key, i.project_key
		from issues i join projects p on p.key = i.project_key
		where i.key = any($1) and p.visibility = 'private'
		union all
		select 'artifact', a.id::text, p.key
		from artifacts a
		left join issues i on i.key = a.issue_key
		join projects p on p.key = coalesce(a.project_key, i.project_key)
		where a.id = any($2) and p.visibility = 'private'
	`, issues, documents)
	if err != nil {
		return nil, fmt.Errorf("read the private projects of changed references: %w", err)
	}
	defer rows.Close()
	private := map[[2]string]string{}
	for rows.Next() {
		var kind, id, project string
		if err := rows.Scan(&kind, &id, &project); err != nil {
			return nil, fmt.Errorf("scan the private project of a changed reference: %w", err)
		}
		private[[2]string{kind, id}] = project
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(private) == 0 {
		return references, nil
	}
	viewer, err := access.RecordedViewer(ctx, q, writer)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(references, func(reference model.ChangedReference) bool {
		kind, id := heldBy(reference)
		project, hidden := private[[2]string{kind, id}]
		return hidden && !viewer.All && !slices.Contains(viewer.Sees, project)
	}), nil
}

// heldBy is the row whose project holds reference (heldToWriter): an issue by its key, a document
// by its uuid, a block by its document's, and an ask by its issue's key or, on a document of no
// issue, by that document's uuid. A reference of any other shape answers "".
func heldBy(reference model.ChangedReference) (kind, id string) {
	switch reference.Kind {
	case "issue":
		return "issue", reference.ID
	case "artifact":
		return "artifact", reference.ID
	case "block":
		if reference.ArtifactID != nil {
			return "artifact", *reference.ArtifactID
		}
	case "ask":
		if reference.IssueKey != nil {
			return "issue", *reference.IssueKey
		}
		if reference.ArtifactID != nil {
			return "artifact", *reference.ArtifactID
		}
	}
	return "", ""
}
