package mergebotstore_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// loneCRText is a form of free text that a store converts, GitHub's text a reason can hold or a
// build's log line, and the text a store keeps of it.
type loneCRText struct {
	name, text, stored string
}

// loneCRTexts are the forms of free text a reason or a log line can hold: each lone carriage
// return is stored as a line feed, one that the 512-rune cut of an answer's body
// (githubapp.StatusText) splits from its line feed among them, and every other form as given.
func loneCRTexts() []loneCRText {
	body := strings.Repeat("a", 511) + "\r\nb"
	return []loneCRText{
		{"interior lone CR", "Required status check \"pr-title\"\ris failing.", "Required status check \"pr-title\"\nis failing."},
		{"lone CR among CRLF and LF", "Required status check \"pr-title\"\r\nis failing.\rRead its run.\n", "Required status check \"pr-title\"\r\nis failing.\nRead its run.\n"},
		{"CRLF split by the cut", githubapp.StatusText(http.StatusMethodNotAllowed, body), "status 405: " + strings.Repeat("a", 511) + "\n… (514 bytes)"},
		{"ordinary", `Required status check "pr-title" is failing.`, `Required status check "pr-title" is failing.`},
		{"LF", "Required status check \"pr-title\"\nis failing.", "Required status check \"pr-title\"\nis failing."},
		{"CRLF", "Required status check \"pr-title\"\r\nis failing.", "Required status check \"pr-title\"\r\nis failing."},
		{"mixed LF and CRLF", "Required status check \"pr-title\"\r\nis failing.\nRead its run.", "Required status check \"pr-title\"\r\nis failing.\nRead its run."},
		{"literal backslash r", `Required status check "pr-title"\ris failing.`, `Required status check "pr-title"\ris failing.`},
	}
}

// landingStaging is a staging land started on repo, in flight.
func landingStaging(t *testing.T, s *mergebotstore.Store, repo string) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	return g
}

// stagingText is the column of g's row, "" where it is null.
func stagingText(t *testing.T, p *store.Pool, g mergebot.Staging, column string) string {
	t.Helper()
	var text string
	if err := p.QueryRow(t.Context(), `select coalesce(`+column+`,'') from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

// DiscardStaging stores its reason, which can hold GitHub's text, with each lone carriage return a
// line feed, and every other form of the text as given.
func TestDiscardStagingStoresEachLoneCRAsALineFeed(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, text := range loneCRTexts() {
		t.Run(text.name, func(t *testing.T) {
			g := landingStaging(t, s, fmt.Sprintf("acme/discard-%d", i))
			if ok, err := s.DiscardStaging(t.Context(), g.Repo, g.ID, text.text); !ok || err != nil {
				t.Fatalf("DiscardStaging = %v, %v", ok, err)
			}
			if got := stagingText(t, p, g, "discard_reason"); got != text.stored {
				t.Errorf("discard_reason = %q, want %q", got, text.stored)
			}
		})
	}
}

// FailLanding records a landing's failure once. A failure stored earlier with a lone carriage
// return, and the discard stored with it, stay byte for byte through a second failure.
func TestFailLandingKeepsAFailureStoredEarlierByteForByte(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	const earlier = "GitHub refused the merge of #1: status 405: Required status check \"pr-title\"\ris failing."
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set landing_failure=$3,discarded_at=now(),discard_reason=$3 where repo=$1 and id=$2`, g.Repo, g.ID, earlier); err != nil {
		t.Fatal(err)
	}
	if err := s.FailLanding(t.Context(), g.Repo, g.ID, "GitHub refused the merge of #2: Pull Request\ris not mergeable"); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"landing_failure", "discard_reason"} {
		if got := stagingText(t, p, g, column); got != earlier {
			t.Errorf("%s = %q, want %q as stored", column, got, earlier)
		}
	}
}

// RefuseMerge records one refusal on a journal row: a retry of the same refusal takes the row
// again, and another refusal does not. The guard reads a refusal stored with a lone carriage return
// as that carriage return a line feed, as RefuseMerge stores a refusal, so a refusal that differs
// from the stored one only in a lone carriage return against a line feed takes the row too, and the
// row then holds the refusal with the line feed.
func TestRefuseMergeTakesARefusalThatDiffersOnlyInALoneCR(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	const (
		withCR = "status 405: Required status check \"pr-title\"\ris failing."
		withLF = "status 405: Required status check \"pr-title\"\nis failing."
	)
	for i, row := range []struct{ name, stored, retry string }{
		{"the same refusal over one stored with a lone CR", withCR, withCR},
		{"a line feed over a lone CR stored", withCR, withLF},
		{"a lone CR over a line feed stored", withLF, withCR},
		{"the same refusal over one stored with a line feed", withLF, withLF},
	} {
		t.Run(row.name, func(t *testing.T) {
			var id int64
			layers := fmt.Sprintf(`[{"number":%d,"head":"head-%d","commit":""}]`, i+1, i+1)
			if err := p.QueryRow(t.Context(), `insert into merge_bot_merges(repo,staging,action,layers,refused_reason) values($1,$2,'success_posted',$3::jsonb,$4) returning id`,
				g.Repo, g.ID, layers, row.stored).Scan(&id); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.RefuseMerge(t.Context(), id, row.retry); err != nil {
					t.Fatalf("RefuseMerge(%q) over %q = %v; want it recorded", row.retry, row.stored, err)
				}
				var refused string
				if err := p.QueryRow(t.Context(), `select refused_reason from merge_bot_merges where id=$1`, id).Scan(&refused); err != nil {
					t.Fatal(err)
				}
				if refused != withLF {
					t.Fatalf("refused_reason = %q after RefuseMerge(%q) over %q, want %q", refused, row.retry, row.stored, withLF)
				}
			}
			if err := s.RefuseMerge(t.Context(), id, "status 405: Pull Request is not mergeable"); err == nil {
				t.Fatalf("another refusal was recorded over %q", withLF)
			}
		})
	}
}

// EndStaging stores each departure's test as the staging gave it: a failed target, cancelled works
// or a conflict's file paths, each an exact copy of a name, so a lone carriage return in a
// conflicting path stays one.
func TestEndStagingStoresAConflictingPathByteForByte(t *testing.T) {
	t.Parallel()
	s, p, g := stagingFixture(t)
	const files = "pkg/a\rb.go, pkg/c.go"
	left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftConflict, Test: files}}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingConflict, left, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	var test string
	if err := p.QueryRow(t.Context(), `select test from merge_bot_staging_left where repo=$1 and staging=$2 and number=1`, g.Repo, g.ID).Scan(&test); err != nil {
		t.Fatal(err)
	}
	if test != files {
		t.Errorf("merge_bot_staging_left.test = %q, want %q as given", test, files)
	}
}

// departureLog is the log line of g's departure of #1 as merge_bot_staging_left stores it, and as
// UntoldLeft reads it back for R8's comment.
func departureLog(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) (stored, untold string) {
	t.Helper()
	if err := p.QueryRow(t.Context(), `select log from merge_bot_staging_left where repo=$1 and staging=$2 and number=1`, g.Repo, g.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	left, err := s.UntoldLeft(t.Context(), g.Repo, 10)
	if err != nil || len(left) != 1 {
		t.Fatalf("UntoldLeft = %+v, %v; want the one departure", left, err)
	}
	return stored, left[0].Log
}

// RecordLandingDeparture stores a departure's log line, a build's free text, with each lone
// carriage return a line feed, and every other form of the line as given.
func TestRecordLandingDepartureStoresEachLoneCRInItsLogLineAsALineFeed(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, text := range loneCRTexts() {
		t.Run(text.name, func(t *testing.T) {
			g := landingStaging(t, s, fmt.Sprintf("acme/landing-log-%d", i))
			left := mergebot.StagingLeft{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 401, Test: "//pkg:x_test", Log: text.text}
			if err := s.RecordLandingDeparture(t.Context(), left); err != nil {
				t.Fatal(err)
			}
			if stored, untold := departureLog(t, s, p, g); stored != text.stored || untold != text.stored {
				t.Errorf("log = %q, UntoldLeft's Log = %q; want %q", stored, untold, text.stored)
			}
		})
	}
}

// EndStaging stores each departure's log line, a build's free text, with each lone carriage return
// a line feed, and every other form of the line as given.
func TestEndStagingStoresEachLoneCRInALogLineAsALineFeed(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, text := range loneCRTexts() {
		t.Run(text.name, func(t *testing.T) {
			g := landingStaging(t, s, fmt.Sprintf("acme/staging-log-%d", i))
			left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Test: "//pkg:x_test", Log: text.text}}
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
			if stored, untold := departureLog(t, s, p, g); stored != text.stored || untold != text.stored {
				t.Errorf("log = %q, UntoldLeft's Log = %q; want %q", stored, untold, text.stored)
			}
		})
	}
}
