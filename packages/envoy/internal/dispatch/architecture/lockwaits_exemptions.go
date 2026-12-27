package architecture

//lockwaits:exempt ["ci_checks_map.go", "lockCIChecksMapHead", "select map_id, read_seq from ci_check_map_heads where repo = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["importer.go", "lockProjectSources", "from architecture_sources where project_key = $1 order by id for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["importer.go", "lockSourceRow", "from architecture_sources where project_key = $1 and id = $2 for update", "a row lock whose answer its caller reads"]
