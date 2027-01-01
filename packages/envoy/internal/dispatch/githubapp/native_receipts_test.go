package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/githubreceipts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

type nativeAnswerTransport struct {
	body      string
	status    int
	err       error
	bodyError bool
}

func (f nativeAnswerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(request.URL.Path, "/graphql") {
		return http.DefaultTransport.RoundTrip(request)
	}
	if f.err != nil {
		return nil, f.err
	}
	var body io.ReadCloser = io.NopCloser(strings.NewReader(f.body))
	if f.bodyError {
		body = &nativeErrorBody{Reader: strings.NewReader(f.body)}
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: body, Header: http.Header{"X-Ratelimit-Resource": {"graphql"}}}, nil
}

var errNativeBodyTransfer = errors.New("body transfer ended after the received JSON")

type nativeErrorBody struct {
	io.Reader
	failed bool
}

func (b *nativeErrorBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF && !b.failed {
		b.failed = true
		return n, errNativeBodyTransfer
	}
	return n, err
}
func (*nativeErrorBody) Close() error { return nil }

func TestNativeReceiptClientRetainsAnswersAndAttemptCounts(t *testing.T) {
	for _, row := range []struct {
		name      string
		transport nativeAnswerTransport
		unknown   bool
		user      bool
		price     bool
		outcome   string
	}{
		{"priced_answer", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7},"private":"not logged"}}`}, false, false, true, "priced"},
		{"user_token", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`}, false, true, true, "priced"},
		{"priced_body_and_error", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`, bodyError: true}, false, false, true, "priced"},
		{"priced_refusal_body_and_error", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`, bodyError: true, status: http.StatusForbidden}, false, false, true, "priced"},
		{"priced_oversized_body", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}` + strings.Repeat(" ", responseLimit)}, false, false, true, "priced"},
		{"unpriced_answer", nativeAnswerTransport{body: `{"data":{}}`}, false, false, false, "unpriced"},
		{"unknown_installation", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`}, true, false, true, "priced"},
		{"unanswered", nativeAnswerTransport{err: errors.New("connection lost")}, false, false, false, "transport"},
		{"timeout", nativeAnswerTransport{err: context.DeadlineExceeded}, false, false, false, "timeout"},
		{"priced_timeout", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}},"errors":[{"type":"TIMEOUT","message":"query timed out"}]}`}, false, false, true, "timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "test-instance", Revision: "fixture-revision"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: row.transport}))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			if row.unknown {
				token = "ghs_unknown_invented"
			}
			var calls RequestCounter
			ctx := calls.Observe(githubrate.WithCaller(t.Context(), "merge_window"), "acme/widgets")
			as := InstallationCredential(token)
			if row.user {
				token = "ghu_user_invented"
				as = UserCredential(token, 77)
			}
			body, status, header, _, err := client.graphQLAs(ctx, as, "query { rateLimit { cost } }", nil, responseLimit, GraphQLTargeted)
			if row.transport.bodyError && (!errors.Is(err, errNativeBodyTransfer) || string(body) != row.transport.body ||
				status != max(row.transport.status, http.StatusOK) || header.Get("X-RateLimit-Resource") != "graphql") {
				t.Fatalf("received priced body or its error was lost: body %q, status %d, header %v, error %v", body, status, header, err)
			}
			if int64(len(row.transport.body)) > responseLimit {
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &tooLarge) || tooLarge.Limit != responseLimit || int64(len(body)) != responseLimit+1 {
					t.Fatalf("oversized priced body: bytes %d, error %v", len(body), err)
				}
			}
			stream.Close()
			counts := calls.Counts()
			if len(counts) != 1 || counts[0].Count != 1 || counts[0].Endpoint != "POST /graphql" {
				t.Fatalf("HTTP attempts stopped being counts: %+v", counts)
			}
			var start, terminal githubrate.Receipt
			for _, line := range logtest.JSONLines(t, out.String()) {
				encoded, _ := json.Marshal(line)
				var receipt githubrate.Receipt
				if err := json.Unmarshal(encoded, &receipt); err != nil {
					t.Fatal(err)
				}
				if receipt.Kind == "attempt" && receipt.API == "graphql" {
					start = receipt
				}
				if receipt.Kind == "price" || receipt.Kind == "unanswered" {
					terminal = receipt
				}
			}
			if start.Attempt == 0 || terminal.Attempt != start.Attempt || terminal.Outcome != row.outcome ||
				row.price && (terminal.Amount == nil || *terminal.Amount != 7) || !row.price && terminal.Amount != nil {
				t.Fatalf("native evidence: start %+v terminal %+v\n%s", start, terminal, out.String())
			}
			wantInstallation, wantCredential := "7", "installation"
			switch {
			case row.user:
				wantInstallation, wantCredential = "", "user"
			case row.unknown:
				wantInstallation, wantCredential = "", "unknown"
			}
			if start.Installation != wantInstallation || start.Credential != wantCredential {
				t.Fatalf("installation evidence = %+v, want installation %q credential %q", start, wantInstallation, wantCredential)
			}
			if strings.Contains(out.String(), token) || strings.Contains(out.String(), "not logged") {
				t.Fatal("receipt contains a credential or private response")
			}
		})
	}
}

type askedCostTransport struct{ cost int64 }

func (f askedCostTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(request.URL.Path, "/graphql") {
		return http.DefaultTransport.RoundTrip(request)
	}
	var sent struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(request.Body).Decode(&sent); err != nil {
		return nil, err
	}
	body := `{"data":{"repository":{"object":{"status":{"context":{"context":"ci/marked","state":"SUCCESS",` +
		`"description":"ok","targetUrl":null,"createdAt":"2026-12-18T10:00:00Z"}}}}`
	if strings.Contains(strings.Join(strings.Fields(sent.Query), ""), "rateLimit{cost}") {
		body += `,"rateLimit":{"cost":` + strconv.FormatInt(f.cost, 10) + `}`
	}
	body += `}}`
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"X-Ratelimit-Resource": {"graphql"}}}, nil
}

// The CI repair's status query is priced from its own answer: it asks for rateLimit { cost }, so its
// receipt carries the cost GitHub names for that query, which a drain test records against the
// GraphQL window. The fake names the cost only to a query that asks for it, as GitHub does, and
// names 7 points, so a flat charge of one point for the query does not pass. The control: the
// query without rateLimit { cost } leaves its receipt unpriced.
func TestTheStatusQuerysReceiptIsPricedFromItsOwnAnswer(t *testing.T) {
	variables := map[string]any{"owner": "acme", "name": "widgets", "oid": checkRunCommit, "context": "ci/marked"}
	for _, row := range []struct {
		name   string
		query  func(ctx context.Context, client *Client, token string) error
		priced bool
	}{
		{"the status query", func(ctx context.Context, client *Client, token string) error {
			_, status, err := client.StatusContextJSON(ctx, token, "acme", "widgets", checkRunCommit, "ci/marked")
			if err == nil && status != http.StatusOK {
				return fmt.Errorf("StatusContextJSON answered %d", status)
			}
			return err
		}, true},
		{"the query without rateLimit { cost }", func(ctx context.Context, client *Client, token string) error {
			_, _, _, err := client.GraphQL(ctx, token, strings.Replace(statusContextQuery, "rateLimit{cost}", "", 1), variables)
			return err
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "test-instance", Revision: "fixture-revision"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: askedCostTransport{cost: 7}}))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			if err := row.query(githubrate.WithCaller(t.Context(), "ci_repair"), client, token); err != nil {
				t.Fatal(err)
			}
			stream.Close()
			var start, price githubrate.Receipt
			for _, line := range logtest.JSONLines(t, out.String()) {
				encoded, _ := json.Marshal(line)
				var receipt githubrate.Receipt
				if err := json.Unmarshal(encoded, &receipt); err != nil {
					t.Fatal(err)
				}
				switch {
				case receipt.Kind == "attempt" && receipt.API == "graphql":
					start = receipt
				case receipt.Kind == "price":
					price = receipt
				}
			}
			switch {
			case start.Attempt == 0 || price.Attempt != start.Attempt:
				t.Fatalf("the query's receipts: attempt %+v, price %+v, want a price for the attempt\n%s", start, price, out.String())
			case row.priced && (price.Outcome != "priced" || price.Amount == nil || *price.Amount != 7):
				t.Fatalf("the status query's price %+v, want the attempt priced at the 7 points its answer names\n%s", price, out.String())
			case !row.priced && (price.Outcome != "unpriced" || price.Amount != nil):
				t.Fatalf("the query without its cost's price %+v, want it unpriced\n%s", price, out.String())
			}
		})
	}
}

type nativeCheckingBody struct {
	io.ReadCloser
	check func()
}

func (b *nativeCheckingBody) Read(p []byte) (int, error) {
	if b.check != nil {
		b.check()
		b.check = nil
	}
	return b.ReadCloser.Read(p)
}

func TestNativeRESTReceiptAndObserverPrecedeBodyReads(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Instance: "rest-body"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
			defer stream.Close()
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			var calls RequestCounter
			read := false
			transport := roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(request.URL.Path, "/repos/acme/widgets/pulls/1") {
					return http.DefaultTransport.RoundTrip(request)
				}
				body := &nativeCheckingBody{ReadCloser: io.NopCloser(strings.NewReader(`{"id":1}`)), check: func() {
					read = true
					if counts := calls.Counts(); len(counts) != 1 || counts[0].Count != 1 {
						t.Errorf("body read before the HTTP attempt was observed: %+v", counts)
					}
					lines := logtest.JSONLines(t, out.String())
					last := lines[len(lines)-1]
					if last["kind"] != "answer" || last["status"] != float64(status) || last["amount"] != float64(1) {
						t.Errorf("body read before its native answer receipt: %+v", last)
					}
				}}
				return &http.Response{StatusCode: status, Body: body, Header: http.Header{
					"X-Ratelimit-Resource": {"core"},
				}}, nil
			})
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: transport}))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			ctx := calls.Observe(githubrate.WithCaller(t.Context(), "api"), "acme/widgets")
			body, gotStatus, _, err := client.Read(ctx, token, "/repos/acme/widgets/pulls/1")
			if err != nil || gotStatus != status || string(body) != `{"id":1}` || !read {
				t.Fatalf("REST answer: status %d, body %q, read %v, error %v", gotStatus, body, read, err)
			}
		})
	}
}

type tokenAnswerTransport struct{ userToken string }

func (f tokenAnswerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(request.URL.Path, "/graphql") {
		return http.DefaultTransport.RoundTrip(request)
	}
	body := `{"data":{"rateLimit":{"cost":7},"repository":null}}`
	if request.Header.Get("Authorization") == "Bearer "+f.userToken {
		body = `{"data":{"repository":null}}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"X-Ratelimit-Resource": {"graphql"}}}, nil
}

func TestNativeCostCountsALinkedUsersReadsAsNoInstallations(t *testing.T) {
	for _, row := range []struct {
		name    string
		user    bool
		verdict string
	}{{"user_credential", true, "PASS"}, {"unregistered_bearer", false, "UNKNOWN"}} {
		t.Run(row.name, func(t *testing.T) {
			const userToken, judged, other = "ghu_linked_reader_invented", "merge_window", "api"
			var mu sync.Mutex
			now := time.Now().UTC()
			clock := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}
			advance := func(by time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				now = now.Add(by)
			}
			identity := githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "test-instance", Revision: "fixture-revision"}
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(identity, slog.New(slog.NewJSONHandler(&out, nil)), clock)
			counter := githubrate.NewCounterWithClock(clock)
			counter.SetReceiptStream(stream)
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: tokenAnswerTransport{userToken}}))
			start := clock()
			ctx := githubrate.WithCaller(t.Context(), judged)
			token, err := client.Token(ctx, 7)
			if err != nil {
				t.Fatal(err)
			}
			if _, status, _, err := client.Read(ctx, token, "/repos/acme/widgets/pulls/1"); err != nil || status != http.StatusOK {
				t.Fatalf("installation REST read: status %d, %v", status, err)
			}
			if _, status, _, err := client.GraphQL(ctx, token, "query { rateLimit { cost } }", nil); err != nil || status != http.StatusOK {
				t.Fatalf("installation GraphQL read: status %d, %v", status, err)
			}
			as := InstallationCredential(userToken)
			if row.user {
				as = UserCredential(userToken, 77)
			}
			for _, caller := range []string{judged, other} {
				ctx := githubrate.WithCaller(t.Context(), caller)
				_, _ = client.RepositoryAuthorityREST(ctx, as, "acme", "widgets")
				_, _ = client.FileAtRefs(ctx, as, "acme", "widgets", []RefFile{{Ref: "main", Path: "a.go"}})
			}
			advance(3 * time.Hour)
			_, _ = client.RepositoryAuthorityREST(ctx, as, "acme", "widgets")
			advance(time.Millisecond)
			end := clock()
			advance(time.Millisecond)
			stream.Close()
			if strings.Contains(out.String(), userToken) {
				t.Fatal("a receipt holds the user token")
			}

			dir := t.ArtifactDir()
			write := func(name string, value any) {
				t.Helper()
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			limit := func(n int64) *int64 { return &n }
			write("manifest.json", githubreceipts.NativeManifest{
				Schema: githubreceipts.ManifestSchema, Registration: "Invented prospective approval of this test's interval",
				ApprovedAt: start.Add(-time.Hour), Start: start, End: end, Revision: identity.Revision, App: "4242",
				Caller: judged, Repositories: []string{"acme/widgets"}, Installations: []string{"7"},
				Population: "test-senders", Membership: "membership.json", Receipts: []string{"receipts.jsonl"},
				Budgets: []githubreceipts.NativeBudget{
					{Installation: "7", API: "rest", Unit: githubrate.RESTRequests, Limit: limit(1)},
					{Installation: "7", API: "graphql", Unit: githubrate.GraphQLPoints, Limit: limit(7)},
				},
			})
			write("membership.json", githubreceipts.NativeMembership{
				Schema: githubreceipts.MembershipSchema, Evidence: "Invented census of this test's one process", Population: "test-senders",
				Start: start.Add(-time.Minute), End: end.Add(time.Minute),
				Participants: []githubreceipts.NativeParticipant{{ProcessIdentity: identity, Joined: start.Add(-time.Minute)}},
			})
			if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte(out.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			result := githubreceipts.ReadNativeCost(filepath.Join(dir, "manifest.json"))
			if result.Verdict != row.verdict || result.Complete != row.user {
				t.Fatalf("verdict %s complete %v, want %s: %+v\n%s", result.Verdict, result.Complete, row.verdict, result, out.String())
			}
			credential := "unknown"
			if row.user {
				credential = "user"
			}
			apart := map[string]int64{}
			for _, total := range result.Totals {
				switch {
				case total.Credential == credential:
					if total.Installation != "" {
						t.Fatalf("%s reads totalled under an installation: %+v", credential, total)
					}
					apart[total.Caller+" "+total.API] += total.Attempts
				case total.Credential == "installation":
					if total.Installation != "7" || total.Caller != judged || total.Attempts != 1 || row.user && (total.Upper == nil || total.Lower != *total.Upper) {
						t.Fatalf("installation charge holds another call: %+v", total)
					}
				}
			}
			want := map[string]int64{judged + " rest": 2, judged + " graphql": 1, other + " rest": 1, other + " graphql": 1}
			if fmt.Sprint(apart) != fmt.Sprint(want) {
				t.Fatalf("%s reads totalled %v, want %v: %+v", credential, apart, want, result.Totals)
			}
			if !row.user {
				return
			}
			for _, budget := range result.Budgets {
				if budget.Verdict != "PASS" || budget.Upper == nil || *budget.Upper != *budget.Limit {
					t.Fatalf("a user read moved an installation budget: %+v", result.Budgets)
				}
			}
		})
	}
}
