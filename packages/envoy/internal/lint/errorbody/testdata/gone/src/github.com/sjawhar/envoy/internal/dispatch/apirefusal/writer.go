package apirefusal // want `^errorbody: apirefusal holds 0 ErrorBody literals, want exactly one$`

type ErrorBody struct{ Code, Error string }
