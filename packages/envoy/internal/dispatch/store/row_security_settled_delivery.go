package store

import (
	"fmt"
	"io/fs"
)

const deliveryRowSecurity = "20261226065701_delivery_operational_row_security"

var deliveryPolicies = tableStage{
	Step: "delivery_policy", First: "20261226065710", Other: "20261226065750", Wait: "3s",
	About:      "The server alone reads and writes %s, as its owner.",
	AboutOther: "The server alone reads and writes these records of its delivery work, as their owner.",
}

// RowSecuritySettledDeliveryMigrations installs every settled delivery policy, including both server-only session-group
// tables. A migration before them gives the views of the delivery records the rights of their reader.
func RowSecuritySettledDeliveryMigrations(installed RowSecurityList) ([]RowSecurityMigration, error) {
	return rowSecuritySettledDeliveryMigrations(migrationFiles, installed)
}

func rowSecuritySettledDeliveryMigrations(files fs.FS, installed RowSecurityList) ([]RowSecurityMigration, error) {
	classes := beforeSessionTuples(installed)
	var names []string
	for _, name := range deliveryRowSecurityRelations {
		table, found := classes[name]
		if !found {
			return nil, fmt.Errorf("row security: settled delivery relation %s has no canonical class", name)
		}
		if table.View {
			continue
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
		names = append(names, name)
	}
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		return nil, err
	}
	stamps, err := stageStamps(files, "20261226065700", deliveryRowSecurity, "Delivery operations keep server-owned records behind their declared request boundaries.", statements.Stamps)
	if err != nil {
		return nil, err
	}
	stamps[len(stamps)-1].Up += deliveryMaintenanceFunctionsSQL + statements.Grants
	policies, err := classes.tableMigrations(deliveryPolicies, statements.Policies)
	return append(stamps, policies...), err
}
