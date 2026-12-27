package workflowstore

//lockwaits:exempt ["write.go", "putNode", "select attributes, made_by, made_at from workflow_nodes where kind = $1 and id = $2 for update", "a row lock whose answer its caller reads"]
