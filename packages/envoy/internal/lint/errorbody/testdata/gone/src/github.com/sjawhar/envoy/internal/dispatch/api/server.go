// Package api has lost its writer.
package api // want `^errorbody: writeVersionedError holds 0 errorBody literals, want the one it writes`

type errorBody struct{ Code, Error string }

func writeError(code string) string { return code }
