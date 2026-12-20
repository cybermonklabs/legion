// Package api writes a refusal's body twice in its writer.
package api

type errorBody struct{ Code, Error string }

func writeVersionedError(code, message string) (errorBody, errorBody) { // want `^errorbody: writeVersionedError holds 2 errorBody literals, want the one it writes: every refusal's body is written there, by the version its route was mounted at$`
	return errorBody{Code: code}, errorBody{Error: message} // allowed: the writer's own, though one too many
}
