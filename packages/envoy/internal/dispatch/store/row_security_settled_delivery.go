package store

import "fmt"

// RowSecuritySettledDeliverySQL installs the remaining delivery policies after session-member protection is installed.
func RowSecuritySettledDeliverySQL(installed RowSecurityList) (string, error) {
	member, found := installed["delivery_session_group_members"]
	if !found || !member.Activated || member.Unkeyed {
		return "", fmt.Errorf("row security: settled delivery policies require installed session-member protection")
	}
	classes := cloneRowSecurityClasses(installed)
	names := make([]string, 0, len(deliveryRowSecurityRelations)-1)
	for _, name := range deliveryRowSecurityRelations {
		if name == "delivery_session_group_members" {
			continue
		}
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
