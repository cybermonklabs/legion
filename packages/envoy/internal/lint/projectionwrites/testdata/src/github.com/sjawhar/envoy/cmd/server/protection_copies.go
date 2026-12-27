package main

func refreshCopiedProtection(table, expression string) {
	_ = "update " + table + " t set copied_project_keys = " + expression + ", copied_owner_required = " + expression + ", copied_parties = " + expression + " where id = $1"
	_ = "update " + table + " t set copied_project_keys = " + expression + ", copied_owner_required = " + expression + ", copied_parties = " + expression + ", copied_reader_people = " + expression + " where id = $1"
	_ = "update " + table + " t set body = " + expression + " where id = $1" // want `projectionwrites.RuntimeTableSites says it sets.*and the rule reads it setting.*body`
	_ = "update " + table + " t set " + expression + " where id = $1"        // want `projectionwrites.RuntimeTableSites says it sets.*which the rule cannot read` `update comments .*which no store write reaches` `main.refreshCopiedProtection makes, unmakes or sets a projected column of a comments row`
}

func staleProtection(table string) { // want `projectionwrites.RuntimeTableSites names.*main.staleProtection.*and no statement whose table is built at run time stands there any longer`
	_ = "update " + table + " set copied_project_keys = $1 where id = $2"
}
