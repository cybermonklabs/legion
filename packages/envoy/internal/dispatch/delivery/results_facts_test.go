package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// factShare is the results shares of a test: it admits every send until refusing is set, and
// keeps the share and installation of each permit it is asked for.
type factShare struct {
	refusing error
	asked    atomic.Int64
	mu       sync.Mutex
	asks     []shareAsk
}

type shareAsk struct {
	share        string
	installation int64
}

func (s *factShare) Permit(_ context.Context, share string, installation int64) error {
	s.asked.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks = append(s.asks, shareAsk{share: share, installation: installation})
	return s.refusing
}

func (s *factShare) permits() []shareAsk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asks)
}

// factGitHub is a GitHub that mints installation 7's token and answers each other request with
// an empty object, or, where stalling is set, only once the request's own context ends.
type factGitHub struct {
	stalling atomic.Bool
	arrived  chan struct{}
	once     sync.Once
	sent     atomic.Int64
}

func (g *factGitHub) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/app/installations/7":
		_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		return
	case "/app/installations/7/access_tokens":
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_fact_7","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return
	}
	g.sent.Add(1)
	if g.stalling.Load() {
		g.once.Do(func() { close(g.arrived) })
		<-r.Context().Done()
		return
	}
	_, _ = fmt.Fprint(w, `{}`)
}

type factLine struct {
	Msg      string `json:"msg"`
	Kind     string `json:"kind"`
	Repo     string `json:"repo"`
	Subject  string `json:"subject"`
	Issue    string `json:"issue"`
	Asker    string `json:"asker"`
	Attempt  string `json:"attempt"`
	ReadOnly string `json:"read_only"`
	Sends    int64  `json:"sends"`
	Outcome  string `json:"outcome"`
}

func factLines(t *testing.T, logged *bytes.Buffer) []factLine {
	t.Helper()
	var lines []factLine
	for _, raw := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if raw == "" {
			continue
		}
		var line factLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("read a log line %q: %v", raw, err)
		}
		if line.Msg == ResultsFactReadMessage {
			lines = append(lines, line)
		}
	}
	return lines
}

// Each limit a results read meets leaves the one line of the missing fact it kept from GitHub,
// with the limit's name as its outcome and the line's other fields as a read's: the hour's share
// (send_limit), the read's time limit before a REST send, during it and before a GraphQL query
// (time_limit), and the installation's floor (installation_floor). The controls: a read no limit
// meets writes outcome read with its one send, and a fact found stored, which sends nothing and
// meets no limit, writes no line.
func TestEachLimitLeavesTheLineOfTheMissingFactItKeptFromGitHub(t *testing.T) {
	t.Parallel()
	type setup struct {
		share     *factShare
		remaining int
		stop      context.Context
		endStop   context.CancelCauseFunc
	}
	ended := func(s *setup) {
		s.endStop(ErrResultsTimeLimit)
	}
	rows := []struct {
		name    string
		arrange func(*setup, *factGitHub)
		ask     func(ctx context.Context, client *githubapp.Client, token string) error
		outcome string
		sends   int64
		sent    int64
		noLine  bool
	}{
		{name: "the hour's share is spent", arrange: func(s *setup, _ *factGitHub) {
			s.share.refusing = &AllowanceSpentError{Name: ResultsFactShare, FreeAt: time.Now().Add(time.Minute)}
		}, outcome: outcomeSendLimit},
		{name: "the read's time limit passed before the send", arrange: func(s *setup, _ *factGitHub) { ended(s) },
			outcome: outcomeTimeLimit},
		{name: "the read's time limit passes during the send", arrange: func(s *setup, g *factGitHub) {
			g.stalling.Store(true)
			go func() {
				<-g.arrived
				ended(s)
			}()
		}, outcome: outcomeTimeLimit, sends: 1, sent: 1},
		{name: "the read's time limit passed before a GraphQL query", arrange: func(s *setup, _ *factGitHub) { ended(s) },
			ask: func(ctx context.Context, client *githubapp.Client, token string) error {
				_, _, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
				return err
			}, outcome: outcomeTimeLimit},
		{name: "the installation is below the floor", arrange: func(s *setup, _ *factGitHub) {
			s.remaining = ResultsInstallationFloor - 1
		}, outcome: outcomeInstallFloor},
		{name: "control: no limit", outcome: outcomeRead, sends: 1, sent: 1},
		{name: "control: a fact found stored", ask: func(context.Context, *githubapp.Client, string) error { return nil }, noLine: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &factGitHub{arrived: make(chan struct{})}
			client := newAppClient(t, githubtest.Spec{Handle: fake.serve})
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatalf("mint installation 7's token: %v", err)
			}
			stop, endStop := context.WithCancelCause(context.Background())
			t.Cleanup(func() { endStop(nil) })
			s := &setup{share: &factShare{}, remaining: ResultsInstallationFloor, stop: stop, endStop: endStop}
			if row.arrange != nil {
				row.arrange(s, fake)
			}
			var logged bytes.Buffer
			read := &ResultsRead{Issue: "INFRA-1", AskerKind: "session", Asker: "s-1", Log: slog.New(slog.NewJSONHandler(&logged, nil)),
				Meters: RegisterResultsFactMeters(metrics.New())}
			permit := &ResultsPermit{Shares: s.share, Stop: stop,
				Remaining: func(id int64) (int, bool) { return s.remaining, id == 7 }}
			ctx := WithResultsRead(t.Context(), read, permit)
			ask := row.ask
			if ask == nil {
				ask = func(ctx context.Context, client *githubapp.Client, token string) error {
					_, _, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1")
					return err
				}
			}
			_ = ReadFact(ctx, FactMergeState, "Acme/Web", "#1", func(ctx context.Context) error {
				return ask(ctx, client, token)
			})
			lines := factLines(t, &logged)
			if row.noLine {
				if len(lines) != 0 {
					t.Fatalf("a fact found stored wrote %d lines, want none: %+v", len(lines), lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("the read wrote %d lines of a missing fact, want 1: %+v", len(lines), lines)
			}
			want := factLine{Msg: ResultsFactReadMessage, Kind: string(FactMergeState), Repo: "acme/web", Subject: "#1", Issue: "INFRA-1",
				Asker: "s-1", Attempt: attemptFirst, ReadOnly: "false", Sends: row.sends, Outcome: row.outcome}
			if lines[0] != want {
				t.Fatalf("the line is %+v, want %+v", lines[0], want)
			}
			if got := fake.sent.Load(); got != row.sent {
				t.Fatalf("GitHub was sent %d requests besides the token, want %d", got, row.sent)
			}
			for _, ask := range s.share.permits() {
				if ask != (shareAsk{share: ResultsFactShare, installation: 7}) {
					t.Fatalf("the read asked a permit of %+v, want only installation 7's facts share, the installation of the send's token", ask)
				}
			}
			counted := 0
			for _, sample := range read.Meters.Reads.Samples() {
				for _, label := range sample.Labels {
					if label == [2]string{"outcome", row.outcome} {
						counted += int(sample.Value)
					}
				}
			}
			if counted != 1 {
				t.Fatalf("%s counts %d reads with outcome %s, want 1", ResultsFactReadsMetric, counted, row.outcome)
			}
		})
	}
}

// A read of a fact whose last read in the process a limit kept from GitHub is logged after_limit,
// and one after a read GitHub did not answer after_failure; a read then answered starts over.
func TestTheAttemptOfAFactReadNamesHowItsLastReadEnded(t *testing.T) {
	t.Parallel()
	meters := RegisterResultsFactMeters(nil)
	steps := []struct{ ended, want string }{
		{outcomeTimeLimit, attemptFirst},
		{outcomeReadFailed, "after_limit"},
		{"", "after_failure"},
		{"", attemptFirst},
	}
	for index, step := range steps {
		if got := meters.attemptOf("merge_state\x00acme/web\x00#1", step.ended); got != step.want {
			t.Fatalf("read %d is %s, want %s", index+1, got, step.want)
		}
	}
}

// A read of a repository's default branch that a results limit kept from GitHub is held already
// stale: the next reader that takes the held answer without asking a failed read again
// (readCommitOnBranch at the default branch, as the close and the merge gate read it) asks GitHub
// and reads the branch, and is not answered the refused read for BranchCommitStaleAfter.
func TestADefaultBranchReadALimitKeptIsAskedAgainByTheNextReader(t *testing.T) {
	t.Parallel()
	var repositories atomic.Int64
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case "/app/installations/7":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_branch_7","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/repos/acme/web":
			repositories.Add(1)
			_, _ = fmt.Fprint(w, `{"id":1,"full_name":"acme/web","default_branch":"main"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}})
	share := &factShare{refusing: &AllowanceSpentError{Name: ResultsFactShare, FreeAt: time.Now().Add(time.Minute)}}
	stop, endStop := context.WithCancelCause(context.Background())
	t.Cleanup(func() { endStop(nil) })
	read := &ResultsRead{Issue: "INFRA-1", AskerKind: "session", Asker: "s-1", Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	limited := WithResultsRead(t.Context(), read, &ResultsPermit{Shares: share, Stop: stop})
	var branches Branches
	now := time.Now()
	if branch, got := branches.DefaultBranchOf(limited, client, nil, "acme/web", now); branch != "" || got != RepositoryReadFailed {
		t.Fatalf("the results read the spent share refused read the default branch %q (%s), want none (%s)", branch, got, RepositoryReadFailed)
	}
	if got := repositories.Load(); got != 0 {
		t.Fatalf("the refused results read sent %d reads of the repository, want none", got)
	}
	if share.asked.Load() == 0 {
		t.Fatal("the results read asked its share for no permit, so the share could not have refused it")
	}
	branch, got := branches.branchOf(t.Context(), client, nil, nil, "acme/web", now, false)
	if branch != "main" || got != RepositoryReadable || repositories.Load() != 1 {
		t.Fatalf("the next reader read the default branch %q (%s) after %d reads of the repository, want main (%s) after one",
			branch, got, repositories.Load(), RepositoryReadable)
	}
}

// The App's lookup of a repository's installation, which its JWT signs and which names no
// installation, takes a permit of the lookup share; the token mint that follows, which names the
// installation the lookup answered, takes one of that installation's facts share.
func TestTheAppsLookupOfARepositorysInstallationTakesTheLookupShare(t *testing.T) {
	t.Parallel()
	var lookups atomic.Int64
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			lookups.Add(1)
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case "/app/installations/7":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_lookup_7","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}})
	shares := &factShare{}
	read := &ResultsRead{Issue: "INFRA-1", AskerKind: "session", Asker: "s-1", Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	ctx := WithResultsRead(t.Context(), read, &ResultsPermit{Shares: shares})
	if _, err := client.RepositoryToken(ctx, "acme", "web"); err != nil {
		t.Fatalf("the results read's token of acme/web: %v", err)
	}
	if lookups.Load() != 1 {
		t.Fatalf("the read looked up acme/web's installation %d times, want once", lookups.Load())
	}
	asks := shares.permits()
	lookup, installation := 0, 0
	for _, ask := range asks {
		switch ask {
		case shareAsk{share: ResultsLookupShare}:
			lookup++
		case shareAsk{share: ResultsFactShare, installation: 7}:
			installation++
		default:
			t.Fatalf("the read asked a permit of %+v, want only the lookup share and installation 7's facts share; all: %+v", ask, asks)
		}
	}
	if lookup != 1 || installation == 0 {
		t.Fatalf("the read asked %d permits of the lookup share and %d of installation 7's facts share, want 1 and at least the mint's; all: %+v",
			lookup, installation, asks)
	}
}
