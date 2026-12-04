package auth

type CallbackError struct{ Description string }

func (e *CallbackError) Error() string { return e.Description }
