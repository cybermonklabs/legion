package store

import (
	"fmt"
	"maps"
	"slices"
)

// RowSecuritySettledDeliverySQL installs every settled delivery policy, including both server-only session-group tables.
// dropped holds the classes of the tables that this migration protects and that a later one drops.
func RowSecuritySettledDeliverySQL(installed, dropped RowSecurityList) (string, error) {
	classes := beforeSessionTuples(installed)
	maps.Copy(classes, dropped)
	names := slices.AppendSeq(slices.Clone(deliveryRowSecurityRelations), maps.Keys(dropped))
	for _, name := range names {
		table, found := classes[name]
		if !found {
			return "", fmt.Errorf("row security: settled delivery relation %s has no canonical class", name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	sql, err := RowSecuritySQL(classes, names)
	if err != nil {
		return "", err
	}
	return "-- Delivery operations keep server-owned records behind their declared request boundaries.\n" + sql + deliveryMaintenanceFunctionsSQL, nil
}
