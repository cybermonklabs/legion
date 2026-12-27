package store

import "fmt"

func init() {
	table := RowSecurityClasses["issues"]
	table.Activated = true
	RowSecurityClasses["issues"] = table
}

func issueRowSecurityMetadata(classes RowSecurityList) (RowSecurityMetadata, error) {
	expected, err := RowSecurityExpectedKeys(classes, "issues")
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	columns := RowSecurityColumns(classes, "issues")
	if len(columns) != 1 || columns[0].Name != "project_key" || columns[0].Type != "text" {
		return RowSecurityMetadata{}, fmt.Errorf("row security: issues policies require project_key as their only stored text key")
	}
	_, complete, ok := RowSecurityKeyCheck(classes, "issues")
	if !ok || complete == "" {
		return RowSecurityMetadata{}, fmt.Errorf("row security: issues has no stored-key completeness rule")
	}
	return RowSecurityMetadata{
		Columns:      columns,
		Complete:     complete,
		ExpectedKeys: expected,
		Placement:    classes.placementOfRow("issues"),
		Policies: []RowSecurityPolicy{
			{
				Name:       "issue_viewer",
				Command:    "ALL",
				Permissive: true,
				Roles:      []string{"dispatch_app"},
				Using:      requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
				WithCheck:  requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
			},
			{
				Name:       "issue_other_logins",
				Command:    "ALL",
				Permissive: true,
				Roles:      []string{"public"},
				Using:      "not (select public.dispatch_request_role())",
				WithCheck:  "not (select public.dispatch_request_role())",
			},
		},
	}, nil
}
