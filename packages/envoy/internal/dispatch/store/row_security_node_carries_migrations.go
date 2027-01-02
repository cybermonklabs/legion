//go:build testhooks

package store

import "slices"

const nodeCarryKeysMigration = "20270102144022_check_result_node_carry_keys"

const nodeCarryKeysHead = `-- ` + nodeCarryKeysMigration + `.up.sql: a carry of a check node's pass takes the keys of the pass that it copies, as a carry
-- of a check block's pass does, because it holds that pass's run, surface and negative control. A node's result names no
-- document, so the equality of documents that finds the copied pass matches none for it.
-- Replacing a function locks no table. The release before writes no node's result, so no stored row needs the key fill.
set local lock_timeout = '500ms';
`

func beforeNodeCarries(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	results := classes["check_results"]
	results.Targets = slices.DeleteFunc(slices.Clone(results.Targets), func(edge RowSecurityParent) bool { return edge.On == nodeCarriedPass })
	classes["check_results"] = results
	return classes
}

// RowSecurityNodeCarriesSQL renders the stamp and the propagations that give a carry of a check node's pass the keys of
// that pass.
func RowSecurityNodeCarriesSQL() (string, error) {
	classes := contentLeftThrough(RowSecurityClasses, nodeCarryKeysMigration)
	changed, err := changedStatements(beforeNodeCarries(classes), classes)
	if err != nil {
		return "", err
	}
	return nodeCarryKeysHead + changed, nil
}
