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
		return RowSecurityMetadata{}, fmt.Errorf("row security: issues require project_key as their only stored text key")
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
	}, nil
}
