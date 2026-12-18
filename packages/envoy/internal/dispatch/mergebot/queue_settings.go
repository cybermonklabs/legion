package mergebot

// QueueSettings is the merge_queue rule of a repository's default branch as the merge window's
// last complete read of the branch's rules recorded it: GitHub builds at most Build merge groups
// at once and merges at most Merge entries together. Zero is a setting that read did not record:
// the rules held no merge_queue rule, or GitHub answered the rule without the setting.
type QueueSettings struct {
	Build, Merge int
}

// read is whether both settings were recorded.
func (q QueueSettings) read() bool {
	return q.Build > 0 && q.Merge > 0
}

// smaller is the most pull requests any group holds under q: the smaller of the two settings.
func (q QueueSettings) smaller() int {
	return min(q.Build, q.Merge)
}
