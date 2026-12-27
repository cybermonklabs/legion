package legion

//lockwaits:exempt ["store.go", "writeSetting", "select state_url from legion_settings where project = $1 for update", "a row lock whose answer its caller reads"]
