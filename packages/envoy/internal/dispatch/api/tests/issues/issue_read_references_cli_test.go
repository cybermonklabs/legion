//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

const (
	referencesReadBefore = "testdata/dispatch-read-before-reference-summary.txt"
	summaryRefused       = "the issue's reference closure ran past its 2s bound, so no reference was read; try again later"
)

var (
	uuidInText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	timeInText = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z`)
)

type referencesReadCLI struct {
	rig                     testserver.ReasoningRig
	source, child, blocked  string
	pointer, blockedLine    string
	childLine, pointerLine  string
	mu                      sync.Mutex
	summary                 func(http.ResponseWriter, *http.Request)
	summaryReads, listReads int
}

func newReferencesReadCLI(t *testing.T) *referencesReadCLI {
	t.Helper()
	read := &referencesReadCLI{rig: testserver.NewReasoningRig(t)}
	create := func(title string, more map[string]any) string {
		t.Helper()
		body := map[string]any{"project": "RSN", "title": title, "spec": title + ".\n", "force": true}
		for member, value := range more {
			body[member] = value
		}
		return apitest.CreateIssue(t, read.rig.Handler, body, "alice").Key
	}
	read.source = create("Another plan", nil)
	read.blocked = create("It waits", map[string]any{"blocked_by": []string{read.rig.Issue}})
	read.child = create("A part of the work", map[string]any{"parent": read.rig.Issue})
	checks := apitest.UploadDocument(t, read.rig.Handler, "/api/v1/issues/"+read.child, "checks.md", apitest.CheckServing("k3", read.rig.Requirement))
	read.pointer = "dispatch://" + read.child + "/artifact/" + checks.Artifact.Slug
	read.blockedLine = "- blocks issue dispatch://" + read.blocked + " "
	read.childLine = "- parent of issue dispatch://" + read.child + " "
	read.pointerLine = "- serves from artifact " + read.pointer + " "
	return read
}

func (c *referencesReadCLI) run(t *testing.T, args ...string) apitest.CliRun {
	t.Helper()
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		summary := c.summary
		isSummary := strings.HasSuffix(r.URL.Path, "/reference-summary")
		if isSummary {
			c.summaryReads++
		}
		if r.URL.Path == "/api/v1/issues/"+c.rig.Issue+"/references" {
			c.listReads++
		}
		c.mu.Unlock()
		if isSummary && summary != nil {
			summary(w, r)
			return
		}
		c.rig.Handler.ServeHTTP(w, r)
	}))
	defer served.Close()
	run := apitest.RunDispatchCLI(t, served.URL, args...)
	run.Stdout = strings.ReplaceAll(run.Stdout, served.URL, "<server>")
	return run
}

func refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, code, message)
}

func withoutSummary(w http.ResponseWriter, r *http.Request) {
	refuse(w, http.StatusNotFound, "NO_ROUTE", "no route for GET "+r.URL.Path)
}

func (c *referencesReadCLI) requireLine(t *testing.T, run apitest.CliRun, start string) {
	t.Helper()
	if !strings.Contains(run.Stdout, "\n"+start) {
		t.Errorf("dispatch read prints no line that starts %q: %s", start, run)
	}
}

func (c *referencesReadCLI) mentionAndLens(t *testing.T) string {
	t.Helper()
	issue, source := "dispatch://"+c.rig.Issue, "dispatch://"+c.source
	notes := apitest.UploadDocument(t, c.rig.Handler, "/api/v1/issues/"+c.source, "notes.md", "Notes.\n")
	cited := apitest.CreateReferenceAPIComment(t, c.rig.Handler, c.source, "A comment.")
	for _, target := range []string{source + "/artifact/" + notes.Artifact.Slug, source + "/comment/" + cited.ID, source} {
		apitest.CreateReferenceAPIComment(t, c.rig.Handler, c.rig.Issue, "See "+target+".")
	}
	apitest.UploadDocument(t, c.rig.Handler, "/api/v1/issues/"+c.source, "plan.md", "It follows "+issue+".\n")
	apitest.CreateReferenceAPIAsk(t, c.rig.Handler, c.source, "Is "+issue+" done?")
	apitest.CreateReferenceAPIComment(t, c.rig.Handler, c.source, "It follows "+issue+".")
	lens := c.rig.Invoke(issue, graphstore.LensKindPreMortem, "alice", nil)
	return "- part_of from lens " + lens.Address + " "
}

func withoutWhatDiffersByRun(text string) string {
	numbers := map[string]int{}
	text = uuidInText.ReplaceAllStringFunc(text, func(id string) string {
		if numbers[id] == 0 {
			numbers[id] = len(numbers) + 1
		}
		return fmt.Sprintf("<id %d>", numbers[id])
	})
	lines := strings.Split(strings.TrimRight(timeInText.ReplaceAllString(text, "<time>"), "\n"), "\n")
	fromArtifact := func(line string) bool { return strings.Contains(line, " from artifact ") }
	if first := slices.IndexFunc(lines, fromArtifact); first >= 0 {
		end := first
		for end < len(lines) && fromArtifact(lines[end]) {
			end++
		}
		slices.Sort(lines[first:end])
	}
	return strings.Join(lines, "\n") + "\n"
}

func requireTheReadBefore(t *testing.T, run apitest.CliRun, stdout string) {
	t.Helper()
	want, err := os.ReadFile(referencesReadBefore)
	if err != nil {
		t.Fatal(err)
	}
	if got := withoutWhatDiffersByRun(stdout); run.Code != 0 || got != string(want) {
		t.Errorf("dispatch read exits %d and prints\n%s\nwant what the command printed before it read the reference summary:\n%s", run.Code, got, want)
	}
}

// TestDispatchReadPrintsEveryLinkSetOnPurpose reads an issue with the built dispatch command. A link
// set on purpose to the issue is printed whatever the number of newer mentions, a refused summary
// asks for no whole list, and an issue with few mentions, or a server with no summary, prints what
// the command printed before.
func TestDispatchReadPrintsEveryLinkSetOnPurpose(t *testing.T) {
	t.Parallel()
	t.Run("older than 200 mentions", func(t *testing.T) {
		t.Parallel()
		read := newReferencesReadCLI(t)
		var mentions []string
		for range 200 {
			comment := apitest.CreateReferenceAPIComment(t, read.rig.Handler, read.source, "It waits for dispatch://"+read.rig.Issue+".")
			mentions = append(mentions, "- mentions from comment dispatch://"+read.source+"/comment/"+comment.ID+" · to issue "+read.rig.Issue)
		}
		slices.Reverse(mentions)
		mentionLines := func(run apitest.CliRun) (lines []string) {
			for line := range strings.Lines(run.Stdout) {
				if strings.HasPrefix(line, "- mentions from comment ") {
					lines = append(lines, strings.TrimSuffix(line, "\n"))
				}
			}
			return lines
		}

		run := read.run(t, "read", "--issue", read.rig.Issue)
		if run.Code != 0 {
			t.Fatalf("read the issue: %s", run)
		}
		for _, line := range []string{read.blockedLine, read.childLine, read.pointerLine} {
			read.requireLine(t, run, line)
		}
		if got := mentionLines(run); !slices.Equal(got, mentions[:50]) {
			t.Errorf("the read lists %d mentions, want the 50 newest, newest first:\n%s", len(got), run)
		}
		page := run
		for _, next := range []struct {
			after       string
			first, last int
		}{
			{"- mentions: 50 of 200 listed here, newest first. The rest: dispatch ", 51, 150},
			{"- the rest: dispatch ", 151, 200},
		} {
			_, rest, found := strings.Cut(page.Stdout, next.after)
			if !found {
				t.Fatalf("the read before mention %d prints no line %q with the command for the rest: %s", next.first, next.after, page)
			}
			command, _, _ := strings.Cut(rest, "\n")
			page = read.run(t, strings.Fields(command)...)
			if got := mentionLines(page); page.Code != 0 || !slices.Equal(got, mentions[next.first-1:next.last]) {
				t.Errorf("dispatch %s lists %d mentions, want %d to %d, newest first: %s", command, len(got), next.first, next.last, page)
			}
		}
		if strings.Contains(page.Stdout, "the rest") {
			t.Errorf("the last page names a command for more: %s", page)
		}
		if read.listReads != 0 {
			t.Errorf("the reads asked for the whole list %d times, want none", read.listReads)
		}
	})

	t.Run("beside few mentions", func(t *testing.T) {
		t.Parallel()
		read := newReferencesReadCLI(t)
		lens := read.mentionAndLens(t)
		run := read.run(t, "read", "--issue", read.rig.Issue)
		before, after, found := strings.Cut(run.Stdout, "\n"+lens)
		if !found {
			t.Fatalf("the read prints no line that starts %q: %s", lens, run)
		}
		_, after, _ = strings.Cut(after, "\n")
		requireTheReadBefore(t, run, before+"\n"+after)
		if read.summaryReads != 1 || read.listReads != 0 {
			t.Errorf("the read asked for the summary %d times and for the whole list %d times, want once and never", read.summaryReads, read.listReads)
		}
		read.summary = withoutSummary
		if whole := read.run(t, "read", "--issue", read.rig.Issue); whole.Stdout != before+"\n"+after {
			t.Errorf("the read of the summary prints\n%s\nwant, beside the lens, the lines and the order of the whole list:\n%s", run.Stdout, whole.Stdout)
		}
	})

	t.Run("while the summary is refused", func(t *testing.T) {
		t.Parallel()
		read := newReferencesReadCLI(t)
		read.summary = func(w http.ResponseWriter, _ *http.Request) {
			refuse(w, http.StatusServiceUnavailable, "REFERENCES_TIMEOUT", summaryRefused)
		}
		run := read.run(t, "read", "--issue", read.rig.Issue)
		read.requireLine(t, run, "- unavailable: REFERENCES_TIMEOUT: "+summaryRefused+"\n")
		read.requireLine(t, run, read.blockedLine)
		if read.summaryReads == 0 || read.listReads != 0 {
			t.Errorf("the read asked for the summary %d times and for the whole list %d times, want at least once and never", read.summaryReads, read.listReads)
		}
	})

	t.Run("on a server without the summary", func(t *testing.T) {
		t.Parallel()
		read := newReferencesReadCLI(t)
		read.mentionAndLens(t)
		read.summary = withoutSummary
		run := read.run(t, "read", "--issue", read.rig.Issue)
		requireTheReadBefore(t, run, run.Stdout)
		if read.summaryReads != 1 || read.listReads != 1 {
			t.Errorf("the read asked for the summary %d times and for the whole list %d times, want once each", read.summaryReads, read.listReads)
		}
	})
}
