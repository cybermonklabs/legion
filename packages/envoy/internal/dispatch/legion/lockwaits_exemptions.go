package legion

//lockwaits:exempt ["cursor.go", "lockedCursorQuery", "from legion_event_cursors where project = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["cursor.go", "readPosition", "select state_url from legion_settings where project = $1 for share", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["cursor.go", "readPosition", "from legion_event_cursors where project = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["cursor.go", "resetCursor", "from legion_event_cursors where project = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["store.go", "writeSetting", "select state_url from legion_settings where project = $1 for update", "a row lock whose answer its caller reads"]
