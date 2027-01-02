package mergestate

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	readCountsLine  = regexp.MustCompile(`msg="merge state read counts" .*`)
	readCountsSince = regexp.MustCompile(` since=(\S+)`)
	readCountsUntil = regexp.MustCompile(` until=(\S+)`)
	readCountsTop   = regexp.MustCompile(` top="([^"]*)"`)
	readCountsTotal = regexp.MustCompile(` queries=(\d+) reads=(\d+) `)
)

// readCounts answers the reader's first read-count line, the time its window ended, and the
// queries the rig answered before then.
func readCounts(t *testing.T, r *pacedRig) (line string, until time.Time, asked map[PullRequest]int, queries int) {
	t.Helper()
	line = readCountsLine.FindString(r.logs.String())
	if line == "" {
		t.Fatalf("the reader logged no line \"merge state read counts\" in %s; its log:\n%s", r.at(), r.logs.String())
	}
	m := readCountsUntil.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("the read-count line names no end of its window: %s", line)
	}
	until, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		t.Fatal(err)
	}
	asked = map[PullRequest]int{}
	for _, q := range r.queries {
		if r.began.Add(q.at).Before(until) {
			queries++
			for _, p := range q.pulls {
				asked[p]++
			}
		}
	}
	return line, until, asked, queries
}

func entry(p PullRequest, reads int, classes string) string {
	return fmt.Sprintf("%s/%s#%s reads=%d %s", p.Owner, p.Repo, p.Number, reads, classes)
}

// At its first query sent to GitHub 10 minutes or more after its window began, the reader logs how
// often it asked GitHub for each record and what GitHub answered, so an hour's reads can be split by
// record and by answer. A query refused before it was sent is not counted. The count asks GitHub
// nothing.
func TestTheReaderLogsItsReadsOfEachRecordByAnswer(t *testing.T) {
	t.Parallel()
	t.Run("each class of answer", func(t *testing.T) {
		t.Parallel()
		pulls := pullsOf("acme", 6)
		clean, computing, unanswered, overtaken, conflicting, closed := pulls[0], pulls[1], pulls[2], pulls[3], pulls[4], pulls[5]
		r := newPacedRig(t, pulls...)
		owedAgain := false
		r.answer = func(asked []PullRequest) (Read, error) {
			read := r.all(asked, Mergeable)
			for _, p := range asked {
				a := read.Answers[p]
				switch p {
				case computing:
					a.Mergeable = Unknown
				case unanswered:
					a = Answer{PullRequest: p, Err: errors.New("GitHub answered no merge state: it gave no reason")}
				case overtaken:
					if !owedAgain {
						owedAgain = true
						r.owe(p)
					}
				case conflicting:
					a.Mergeable = Conflicting
				case closed:
					a.State = "CLOSED"
				}
				read.Answers[p] = a
			}
			return read, nil
		}
		r.runUntil(9*time.Minute, nil)
		if line := readCountsLine.FindString(r.logs.String()); line != "" {
			t.Fatalf("the reader logged its read counts before 10 minutes: %s", line)
		}
		r.runUntil(UnknownWait+3*time.Minute, nil)
		line, until, asked, queries := readCounts(t, r)
		top := readCountsTop.FindStringSubmatch(line)
		if top == nil {
			t.Fatalf("the read-count line names no record: %s", line)
		}
		for _, want := range []string{
			entry(clean, 1, "mergeable=1"),
			entry(computing, asked[computing], "unknown="+strconv.Itoa(asked[computing])),
			entry(unanswered, asked[unanswered], "unanswered="+strconv.Itoa(asked[unanswered])),
			entry(overtaken, 2, "mergeable=2"),
			entry(conflicting, 2, "conflicting=2"),
			entry(closed, 1, "closed=1"),
		} {
			if !strings.Contains(top[1]+";", want+";") {
				t.Errorf("the read counts up to %s do not hold %q: %s", until.Format(time.RFC3339), want, line)
			}
		}
		reads := 0
		for _, n := range asked {
			reads += n
		}
		if asked[computing] != UnknownRereads+1 || asked[unanswered] != FailedMost {
			t.Errorf("control: the rig asked for the UNKNOWN record %d times and the unanswered one %d times before the count, want %d and %d: each read up to its wait",
				asked[computing], asked[unanswered], UnknownRereads+1, FailedMost)
		}
		if m := readCountsTotal.FindStringSubmatch(line); m == nil || m[1] != strconv.Itoa(queries) || m[2] != strconv.Itoa(reads) {
			t.Errorf("the read-count line's totals are not the %d queries and %d reads the rig answered in its window: %s", queries, reads, line)
		}
	})
	t.Run("the count asks GitHub nothing", func(t *testing.T) {
		t.Parallel()
		p := pullsOf("acme", 1)[0]
		r := newPacedRig(t, p)
		r.runUntil(10*time.Minute+30*time.Second, nil)
		r.owe(p)
		r.runUntil(11*time.Minute, nil)
		line, _, _, _ := readCounts(t, r)
		if len(r.queries) != 2 || !strings.Contains(line, " queries=1 reads=1 ") || !strings.Contains(line, entry(p, 1, "mergeable=1")) {
			t.Errorf("the rig answered %d queries for one clean record owed twice over 11 minutes, want 2, and the line to count the first: %s", len(r.queries), line)
		}
	})
	t.Run("only queries sent to GitHub count", func(t *testing.T) {
		t.Parallel()
		p := pullsOf("acme", 1)[0]
		r := newPacedRig(t, p)
		r.answer = func(asked []PullRequest) (Read, error) {
			switch len(r.queries) {
			case 1:
				return Read{}, errors.New("no installation token: the request was refused before it was sent")
			case 2:
				return Read{Sent: true}, errors.New("GitHub answered 502 Bad Gateway")
			}
			return r.all(asked, Mergeable), nil
		}
		r.runUntil(10*time.Minute+40*time.Second, nil)
		if len(r.queries) != 3 {
			t.Fatalf("control: the rig answered %d queries before the record was owed again, want 3: one refused before it was sent, one that failed whole, one clean", len(r.queries))
		}
		r.owe(p)
		r.runUntil(11*time.Minute+30*time.Second, nil)
		line := readCountsLine.FindString(r.logs.String())
		if line == "" {
			t.Fatalf("the reader logged no line \"merge state read counts\" in %s; its log:\n%s", r.at(), r.logs.String())
		}
		firstSent := r.began.Add(r.queries[1].at)
		var since time.Time
		if m := readCountsSince.FindStringSubmatch(line); m != nil {
			since, _ = time.Parse(time.RFC3339, m[1])
		}
		if !since.Equal(firstSent) {
			t.Errorf("the read counts' window starts at %s, want the first query sent to GitHub, at %s: a query refused before it was sent opens no window: %s", since, firstSent, line)
		}
		if len(r.queries) != 4 || !strings.Contains(line, " queries=2 reads=2 ") || !strings.Contains(line, entry(p, 2, "mergeable=1 unanswered=1")) {
			t.Errorf("the rig answered %d queries, want 4, and the line to count the two sent before it, one failed whole and one clean, and not the one refused before it was sent: %s", len(r.queries), line)
		}
	})
}
