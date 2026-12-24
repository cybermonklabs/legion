package apirefusal // want `^errorbody: apirefusal holds 2 ErrorBody literals, want exactly one$`

type ErrorBody struct{ Code, Error string }

func render(code, message string) (ErrorBody, ErrorBody) {
	return ErrorBody{Code: code}, ErrorBody{Error: message}
}
