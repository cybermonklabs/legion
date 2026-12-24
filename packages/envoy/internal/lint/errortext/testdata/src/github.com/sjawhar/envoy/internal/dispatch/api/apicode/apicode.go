package apicode

// Code is a refusal's code.
type Code string

const (
	AuthParamsInvalid Code = "AUTH_PARAMS_INVALID"
	Refused           Code = "REFUSED"
)
