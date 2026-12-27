package apirefusal

type ErrorBody struct {
	Code  string
	Error string
}

func newBody(name, message string) ErrorBody { // want "newBody holds 2 ErrorBody literals, want the one it writes"
	if message == "" {
		return ErrorBody{Code: name}
	}
	return ErrorBody{Code: name, Error: message}
}
