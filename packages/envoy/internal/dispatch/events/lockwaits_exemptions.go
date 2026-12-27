package events

//lockwaits:exempt ["broker.go", "lockEventOwner", "from projects where key = $1 for no key update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["broker.go", "lockEventOwner", "from artifacts where id = $1 and issue_key is null for no key update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["broker.go", "lockEventOwner", "from issues where key = $1 for no key update", "a row lock whose answer its caller reads"]
