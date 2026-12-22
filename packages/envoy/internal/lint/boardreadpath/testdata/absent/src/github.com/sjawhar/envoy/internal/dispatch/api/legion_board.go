package api // want `^boardreadpath: package api declares no type server struct with a field, so the rule reads nothing the process keeps between requests$`

// legionBoard is a read with no server to hold anything.
func legionBoard() {}
