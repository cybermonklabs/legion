package apirefusal

type ErrorBody struct {
	Code  string
	Error string
}

func newBody(name, message string) ErrorBody {
	return ErrorBody{Code: name, Error: message}
}

func internalBody() ErrorBody {
	return ErrorBody{Code: "INTERNAL", Error: "internal server error"} // want "a refusal body built outside apirefusal's newBody"
}
