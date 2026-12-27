package tableowner

//lockwaits:exempt ["locks.go", "distinctAnswers", "select body from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks.go", "distinctAnswers", "select target from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks.go", "duplicateAnswer", "select body from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks.go", "duplicateAnswer", "select body from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks.go", "unknownReason", "select body from messages", "rowLockReadsItsAnswer"]
//lockwaits:exempt ["../api/exempt.go", "readAnswer", "select body from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks_test.go", "testAnswer", "select body from messages", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["locks.go", "distinctAnswers.extra.invalid", "select body from messages", "a row lock whose answer its caller reads"]
