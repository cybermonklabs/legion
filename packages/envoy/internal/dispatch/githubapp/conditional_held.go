package githubapp

// Held is the bytes the conditional reads keep now, which GET /metrics shows; 0 for nil.
func (r *ConditionalReads) Held() int64 {
	if r == nil {
		return 0
	}
	return r.kept.Held()
}
