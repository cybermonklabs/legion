//go:build testhooks

package store

// RowSecurityMetadata holds the canonical contraction metadata for one relation.
type RowSecurityMetadata struct {
	RowSecurityStoredKeys
	Source      bool
	CopyColumns []string
	Policies    []RowSecurityPolicy
}

// RowSecurityMetadataFor returns the canonical stored-key, completeness, expected-key, provenance and policy metadata for
// table.
func RowSecurityMetadataFor(classes RowSecurityList, table string) (RowSecurityMetadata, error) {
	keys, err := RowSecurityStoredKeysOf(classes, table)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	metadata := RowSecurityMetadata{RowSecurityStoredKeys: keys}
	switch table {
	case "issues":
		metadata.Policies = issuePolicies()
		return metadata, nil
	case "search_records", "search_opened_hits":
		metadata.Policies = searchRecordPolicies(table)
		return metadata, nil
	}
	if metadata.Policies, err = rowSecurityPolicies(classes, table); err != nil {
		return RowSecurityMetadata{}, err
	}
	metadata.Source = classes[table].Source
	if classes[table].HasTargets() {
		metadata.CopyColumns = []string{"copied_project_keys", "copied_owner_required", "copied_parties"}
	}
	return metadata, nil
}

func issuePolicies() []RowSecurityPolicy {
	return []RowSecurityPolicy{
		{
			Name:       "issue_viewer",
			Command:    "ALL",
			Permissive: true,
			Roles:      []string{RequestRole},
			Using:      requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
			WithCheck:  requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
		},
		{
			Name:       "issue_other_logins",
			Command:    "ALL",
			Permissive: true,
			Roles:      []string{"public"},
			Using:      notARequest,
			WithCheck:  notARequest,
		},
		openRolePolicy,
	}
}
