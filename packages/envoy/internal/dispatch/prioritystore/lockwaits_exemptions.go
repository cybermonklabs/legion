package prioritystore

//lockwaits:exempt ["read.go", "ReadForWrite", "from priority_nodes where kind = 'priority' and id = $1 and state = 'live' for update", "a row lock whose answer its caller reads"]
