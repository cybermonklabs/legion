package store

import (
	"fmt"
	"slices"
)

// RowSecurityPlacement holds SQL expressions over row alias t describing whether a row's home key
// came from a parent or from its writer, and what project that writer named.
type RowSecurityPlacement struct {
	RowProject         string
	WriterDecides      string
	WriterProject      string
	WriterProjectKnown string
	WriterOrigin       string
	RecipientProject   string
}

// RowSecurityMetadata holds the canonical contraction metadata for one relation.
type RowSecurityMetadata struct {
	Columns      []RowSecurityColumn
	Complete     string
	ExpectedKeys string
	Placement    RowSecurityPlacement
	Source       bool
	CopyColumns  []string
}

// RowSecurityMetadataFor returns the canonical stored-key, completeness, expected-key and provenance metadata for table.
func RowSecurityMetadataFor(classes RowSecurityList, table string) (RowSecurityMetadata, error) {
	entry, found := classes[table]
	if !found {
		return RowSecurityMetadata{}, fmt.Errorf("row security: unknown table %q", table)
	}
	if table == "issues" {
		return issueRowSecurityMetadata(classes)
	}
	if entry.TargetOnly && !entry.sourceRuled() {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s keeps only its target, and its source is not settled", table)
	}
	if !entry.sourceRuled() && slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Table == "repo_projects" }) {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s has unresolved repository ownership authority; legacy routing is not ownership evidence", table)
	}
	if len(entry.CustomKeyColumns) != 0 {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s lacks specialized metadata", table)
	}
	metadata := RowSecurityMetadata{
		Columns: RowSecurityColumns(classes, table),
		Source:  entry.Source,
	}
	if entry.HasTargets() {
		metadata.CopyColumns = []string{"copied_project_keys", "copied_owner_required", "copied_parties"}
	}
	if !entry.Keyed() {
		metadata.Placement = RowSecurityPlacement{
			RowProject:         "null::text",
			WriterDecides:      "false",
			WriterProject:      "null::text",
			WriterProjectKnown: "true",
			WriterOrigin:       "'owner'",
			RecipientProject:   "null::text",
		}
		return metadata, nil
	}
	if _, complete, ok := RowSecurityKeyCheck(classes, table); ok {
		metadata.Complete = complete
		if slices.Contains(retainedDocumentRevisionTables, table) && entry.Owner != "" {
			metadata.Complete = "(" + metadata.Complete + ") and (t." + entry.KeyColumn() + " = '" + NobodyTarget + "' or " + documentRevisionSourceComplete(table) + ")"
		}
		if table == "going_request_sources" || table == "going_request_posts" || table == "going_events" {
			metadata.Complete = "(" + metadata.Complete + ") and (copied_project_keys is not null and array_position(copied_project_keys, null) is null or " +
				entry.holdsMarker("target_project_keys", []string{NobodyTarget}) + ")"
		}
	}
	expected, err := classes.keysOfRow(table, false)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	metadata.ExpectedKeys = expected
	metadata.Placement = classes.placementOfRow(table)
	return metadata, nil
}

func (l RowSecurityList) placementOfRow(name string) RowSecurityPlacement {
	table := l[name]
	placement := RowSecurityPlacement{
		RowProject:         "t." + table.KeyColumn(),
		WriterDecides:      "false",
		WriterProject:      "null::text",
		WriterProjectKnown: "true",
		WriterOrigin:       "'parent'",
		RecipientProject:   "null::text",
	}
	if table.TargetOnly {
		placement.RowProject, placement.WriterOrigin = "null::text", "'owner'"
	}
	if table.Writer {
		placement.WriterDecides = "t.writer_decides"
		placement.WriterProject = "t.writer_project"
		placement.WriterProjectKnown = "t.writer_project_known"
		placement.WriterOrigin = "t.writer_origin"
		placement.RecipientProject = "t.recipient_project"
	}
	return placement
}
