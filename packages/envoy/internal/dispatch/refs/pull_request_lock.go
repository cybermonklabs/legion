package refs

func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")
