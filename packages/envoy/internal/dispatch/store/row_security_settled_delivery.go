package store

import "fmt"

// RowSecuritySettledDeliverySQL installs every settled delivery policy, including both server-only session-group tables.
func RowSecuritySettledDeliverySQL(installed RowSecurityList) (string, error) {
	classes := cloneRowSecurityClasses(installed)
	names := make([]string, 0, len(deliveryRowSecurityRelations))
	for _, name := range deliveryRowSecurityRelations {
		table, found := classes[name]
		if !found {
			return "", fmt.Errorf("row security: settled delivery relation %s has no canonical class", name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
		names = append(names, name)
	}
	sql, err := RowSecuritySQL(classes, names)
	if err != nil {
		return "", err
	}
	return "-- Delivery operations keep server-owned records behind their declared request boundaries.\n" + sql + deliveryMaintenanceFunctionsSQL, nil
}
