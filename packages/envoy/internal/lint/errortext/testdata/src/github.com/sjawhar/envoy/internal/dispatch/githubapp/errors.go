package githubapp

type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Message() string { return "decoded status message" }

type RateLimitError struct {
	Status int
	Body   string
}

func (e *RateLimitError) Message() string { return "decoded rate limit message" }
