package githubauthority

import (
	"testing"
	"time"
)

// TestGitHubSnippetAuthorityDeadlines holds the bounds of the evidence a GitHub snippet read
// stands on to their exact instants, equality included: a repository's visibility decision
// stands for twenty-four hours, a private reader's proof for one hour and never past the access
// token it was made with, and a definitive denial or null answer is asked again after one minute.
// A grant stands strictly before its deadline and not at it, and the validity the snippet route
// sends a browser (X-Dispatch-Snippet-Validity-Ms) is what remains, rounded down to whole
// milliseconds, never a fresh lifetime. The real-process lifetime rows of
// e2e/github-snippet-cache.multiprocess.e2e.ts prove the bounds end to end; this is the
// supporting record of each boundary.
func TestGitHubSnippetAuthorityDeadlines(t *testing.T) {
	t.Parallel()
	if VisibilityLifetime != 24*time.Hour || ProofLifetime != time.Hour || DenialRetry != time.Minute {
		t.Fatalf("lifetimes %v, %v, %v; want 24h, 1h and 1m", VisibilityLifetime, ProofLifetime, DenialRetry)
	}
	decided := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	const ms = time.Millisecond
	day := decided.Add(24 * time.Hour)
	hour := decided.Add(time.Hour)
	rows := []struct {
		name     string
		grant    Grant
		now      time.Time
		deadline time.Time
		validity time.Duration
	}{
		{
			name:     "a PUBLIC decision a millisecond before its twenty-four hours",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      day.Add(-ms),
			deadline: day,
			validity: ms,
		},
		{
			name:     "a PUBLIC decision at exactly twenty-four hours",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      day,
			deadline: day,
			validity: 0,
		},
		{
			name:     "a PUBLIC decision a millisecond past twenty-four hours",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      day.Add(ms),
			deadline: day,
			validity: 0,
		},
		{
			name:     "a PUBLIC decision twenty-three hours old has its last hour left, not another day",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      decided.Add(23 * time.Hour),
			deadline: day,
			validity: time.Hour,
		},
		{
			name:     "a private proof a millisecond before its hour",
			grant:    Grant{ProofMadeAt: decided, VisibilityDecidedAt: decided},
			now:      hour.Add(-ms),
			deadline: hour,
			validity: ms,
		},
		{
			name:     "a private proof at exactly its hour",
			grant:    Grant{ProofMadeAt: decided, VisibilityDecidedAt: decided},
			now:      hour,
			deadline: hour,
			validity: 0,
		},
		{
			name:     "a token expiring before the proof's hour bounds the proof",
			grant:    Grant{ProofMadeAt: decided, TokenExpiresAt: decided.Add(30 * time.Minute), VisibilityDecidedAt: decided},
			now:      decided.Add(30*time.Minute - ms),
			deadline: decided.Add(30 * time.Minute),
			validity: ms,
		},
		{
			name:     "a proof at its token's exact expiry no longer stands",
			grant:    Grant{ProofMadeAt: decided, TokenExpiresAt: decided.Add(30 * time.Minute), VisibilityDecidedAt: decided},
			now:      decided.Add(30 * time.Minute),
			deadline: decided.Add(30 * time.Minute),
			validity: 0,
		},
		{
			name:     "a token expiring exactly at the proof's hour",
			grant:    Grant{ProofMadeAt: decided, TokenExpiresAt: hour, VisibilityDecidedAt: decided},
			now:      hour,
			deadline: hour,
			validity: 0,
		},
		{
			name:     "a token expiring after the proof's hour leaves the hour as the bound",
			grant:    Grant{ProofMadeAt: decided, TokenExpiresAt: decided.Add(2 * time.Hour), VisibilityDecidedAt: decided},
			now:      decided.Add(59 * time.Minute),
			deadline: hour,
			validity: time.Minute,
		},
		{
			name:     "a non-expiring token never bounds a proof",
			grant:    Grant{ProofMadeAt: decided, VisibilityDecidedAt: decided},
			now:      decided.Add(10 * time.Minute),
			deadline: hour,
			validity: 50 * time.Minute,
		},
		{
			name:     "a visibility decision ending before a fresher proof bounds the grant",
			grant:    Grant{ProofMadeAt: decided.Add(23*time.Hour + 30*time.Minute), VisibilityDecidedAt: decided},
			now:      day.Add(-ms),
			deadline: day,
			validity: ms,
		},
		{
			name:     "remaining validity rounds down to whole milliseconds",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      day.Add(-1500 * time.Microsecond),
			deadline: day,
			validity: ms,
		},
		{
			name:     "less than a millisecond left sends none",
			grant:    Grant{VisibilityDecidedAt: decided},
			now:      day.Add(-500 * time.Microsecond),
			deadline: day,
			validity: 0,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.grant.Deadline(); !got.Equal(row.deadline) {
				t.Errorf("Deadline() = %v, want %v", got, row.deadline)
			}
			if got := row.grant.Validity(row.now); got != row.validity {
				t.Errorf("Validity(%v) = %v, want %v", row.now, got, row.validity)
			}
			if got, want := row.grant.Stands(row.now), row.now.Before(row.deadline); got != want {
				t.Errorf("Stands(%v) = %v, want %v", row.now, got, want)
			}
		})
	}

	retries := []struct {
		name string
		now  time.Time
		due  bool
	}{
		{name: "a denial a millisecond before its minute is not asked again", now: decided.Add(time.Minute - ms), due: false},
		{name: "a denial at exactly its minute is asked again", now: decided.Add(time.Minute), due: true},
		{name: "a denial past its minute is asked again", now: decided.Add(time.Minute + ms), due: true},
	}
	for _, row := range retries {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := RetryDue(decided, row.now); got != row.due {
				t.Errorf("RetryDue(%v, %v) = %v, want %v", decided, row.now, got, row.due)
			}
		})
	}
}
