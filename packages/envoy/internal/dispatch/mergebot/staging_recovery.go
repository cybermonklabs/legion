package mergebot

// Recovery names cancelled work that needs a new push of the same staging commit.
type Recovery struct {
	Restart bool
	Works   []string // sorted job names
}

func recoveryOf(jobs []RunJob) Recovery { return Recovery{} }
