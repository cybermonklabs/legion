package api

// listeningLine is a raw read in a file the build ships: the rule reads non-test files too.
const listeningLine = `msg="dispatch: listening"` // want `internal/dispatch/api/api.go reads the server's text form raw \("msg=\\"dispatch: listening\\""\)`
