package push

//lockwaits:exempt ["deliveries.go", "sendOne", "and d.sent_at is null for no key update of s", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["deliveries.go", "sendOne", "select generation from user_sessions where login = $1 for share", "a row lock whose answer its caller reads"]
