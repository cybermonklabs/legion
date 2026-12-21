package mergebotgithub_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// GitHub's text in an error is cut at 512 runes, and a credential the answer repeats across that
// cut leaves none of itself in the error: neither the part before the cut of a server error's
// text, nor any of a refusal's reason, whose credentials are taken out before the body is cut.
// The control: the cut fell inside the placeholder, so its start is what a plain replace would
// have left.
func TestLandWriteErrorsLeaveNoPartOfACredentialAtACut(t *testing.T) {
	placeholder := placeholder(brokertokens.GITHUB_MERGE_BOT_LAND)
	body := `{"message":"` + strings.Repeat("x", 512-len(`{"message":"`)-12) + placeholder + `"}`
	if cut := []rune(body)[:512]; !strings.HasSuffix(string(cut), placeholder[:12]) {
		t.Fatalf("control: the cut at 512 runes ends %q; want the placeholder's first 12 bytes", string(cut[len(cut)-20:]))
	}
	status := http.StatusBadGateway
	writes := mergebotgithub.NewLandWrites(landClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}), nil, &brokerGrants{})
	_, err := writes.SquashMerge(t.Context(), repo, 7, head, false)
	var refusal *mergebot.MergeRefusal
	if err == nil || errors.As(err, &refusal) || strings.Contains(err.Error(), placeholder[:4]) || !strings.Contains(err.Error(), "[redacted]…") {
		t.Fatalf("a 502 repeating the placeholder across the cut answered %v; want an error of unknown outcome ending [redacted]… with no part of the placeholder", err)
	}
	status = http.StatusUnprocessableEntity
	_, err = writes.SquashMerge(t.Context(), repo, 7, head, false)
	if !errors.As(err, &refusal) || strings.Contains(refusal.Reason, placeholder[:4]) || !strings.Contains(refusal.Reason, "[redacted]") {
		t.Fatalf("a 422 repeating the placeholder across the cut answered %v; want a refusal whose reason holds no part of the placeholder", err)
	}
}

// A merge GitHub refuses with a 4xx answer is refused with the answer's body as the App client words
// it (githubapp.StatusText), each carriage return in it as GitHub wrote it: a CRLF pair the
// 512-rune cut splits leaves a lone carriage return right before the cut's marker. The landing's
// stores, not the client, turn a lone carriage return into a line feed.
func TestALandWriteRefusalKeepsGitHubsCarriageReturnsAsTheCutLeavesThem(t *testing.T) {
	for _, row := range []struct{ name, body, reason string }{
		{"interior lone CR", "Required status check \"pr-title\"\ris failing.", "status 405: Required status check \"pr-title\"\ris failing."},
		{"lone CR among CRLF and LF", "Required status check \"pr-title\"\r\nis failing.\rRead its run.\n", "status 405: Required status check \"pr-title\"\r\nis failing.\rRead its run.\n"},
		{"CRLF split by the cut", strings.Repeat("a", 511) + "\r\nb", "status 405: " + strings.Repeat("a", 511) + "\r… (514 bytes)"},
		{"ordinary", `Required status check "pr-title" is failing.`, `status 405: Required status check "pr-title" is failing.`},
		{"LF", "Required status check \"pr-title\"\nis failing.", "status 405: Required status check \"pr-title\"\nis failing."},
		{"CRLF", "Required status check \"pr-title\"\r\nis failing.", "status 405: Required status check \"pr-title\"\r\nis failing."},
		{"mixed LF and CRLF", "Required status check \"pr-title\"\r\nis failing.\nRead its run.", "status 405: Required status check \"pr-title\"\r\nis failing.\nRead its run."},
		{"literal backslash r", `Required status check "pr-title"\ris failing.`, `status 405: Required status check "pr-title"\ris failing.`},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes := mergebotgithub.NewLandWrites(landClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusMethodNotAllowed)
				_, _ = fmt.Fprint(w, row.body)
			}), nil, &brokerGrants{})
			_, err := writes.SquashMerge(t.Context(), repo, 7, head, false)
			var refusal *mergebot.MergeRefusal
			if !errors.As(err, &refusal) || refusal.Reason != row.reason {
				t.Fatalf("a 405 with body %q answered %v; want a refusal whose reason is %q", row.body, err, row.reason)
			}
		})
	}
}
