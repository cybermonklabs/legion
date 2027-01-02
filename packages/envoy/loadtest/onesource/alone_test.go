package onesource_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

func TestEachRequestThatNoLoadSendsIsJudgedByItsOwnNumbers(t *testing.T) {
	t.Parallel()
	const declined, moved = "a declined question", "a status that an agent writes"
	item := func(subject string, runs int, pages, median, request float64) onesource.Item {
		return onesource.Item{Subject: subject, Item: "open issue #1", Write: true, Runs: runs, Pages: pages, Median: median, Request: request}
	}
	was := []onesource.Item{item("a comment by a person", 30, 10, 1, 2), item(moved, 30, 100, 20, 40), item(declined, 30, 100, 20, 40)}
	for name, c := range map[string]struct {
		is                []onesource.Item
		pass, open, timed bool
		why               onesource.Word
		pages             float64
	}{
		"as before":                       {[]onesource.Item{item(declined, 30, 109, 21, 44)}, true, false, true, "", 109},
		"more pages":                      {[]onesource.Item{item(declined, 30, 130, 20, 40)}, false, false, false, "it reads over a tenth and over ten pages more", 130},
		"longer statements":               {[]onesource.Item{item(declined, 30, 100, 30, 40)}, false, false, true, "its median is over a tenth and over 5 ms longer", 100},
		"no result":                       {nil, false, true, true, "one of the two builds has no result for it", 0},
		"refused by one of the builds":    {[]onesource.Item{item(declined, 0, 0, 0, 0)}, false, true, true, "one of the two builds has no result for it", 0},
		"stopped after some of its turns": {[]onesource.Item{item(declined, 10, 100, 20, 40)}, false, true, true, "the two builds ran it another number of times", 100},
	} {
		verdicts := onesource.JudgeSingles(was, append(c.is, item("a comment by a person", 30, 900, 90, 90), item(moved, 30, 100, 20, 40)))
		if len(verdicts) != 2 {
			t.Errorf("%s: %d verdicts, %+v; want one for each of the two requests and none for the comment", name, len(verdicts), verdicts)
			continue
		}
		other, one := verdicts[0], verdicts[1]
		if !other.Pass || other.Number != moved+", alone" {
			t.Errorf("%s: the other request is judged %+v", name, other)
		}
		if one.Number != declined+", alone" || one.Pass != c.pass || one.Open != c.open || one.Timed != c.timed || one.Why != c.why || one.Beside || len(one.Requests) != 1 || one.Requests[0].PagesOriginal != 100 || one.Requests[0].PagesHead != c.pages {
			t.Errorf("%s: the verdict is %+v", name, one)
		}
	}
}

func TestARequestAloneCountsNothingOfItsPreparationAndFailsByItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, _ := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	var pages float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	light := onesource.Call{Method: http.MethodPost, Path: "/light"}
	prepared := func(name onesource.Word, refuses int) onesource.Write {
		made := 0
		return onesource.Write{Name: name, Alone: "all", Make: func(_ context.Context, _ *onesource.Shop, n int) ([]onesource.Call, error) {
			return slices.Repeat([]onesource.Call{{Ready: func(ctx context.Context) (onesource.Call, error) {
				if made++; made == refuses {
					return onesource.Call{}, onesource.Refuse("the copy has nothing for it")
				}
				_, err := bench.Client.Do(ctx, onesource.Call{Method: http.MethodPost, Path: "/heavy"})
				return light, err
			}}}, n), nil
		}}
	}
	refused := onesource.Write{Name: "refused at once", Alone: "all", Make: func(context.Context, *onesource.Shop, int) ([]onesource.Call, error) {
		return nil, onesource.Refuse("the server has no such thing")
	}}
	var out bytes.Buffer
	log := onesource.NewLog(&out, time.Now)
	items, err := bench.Singles(ctx, log, &onesource.Shop{Session: "s"}, []onesource.Write{refused, prepared("prepared", 0), prepared("refused later", 5)}, onesource.Pass{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("%d items; want one for each request", len(items))
	}
	if items[0].Runs != 0 || items[1].Runs != 3 || items[2].Runs != 1 {
		t.Errorf("the requests ran %d, %d and %d times; want 0, 3 and 1", items[0].Runs, items[1].Runs, items[2].Runs)
	}
	if items[1].Pages == 0 || items[1].Pages > pages/10 || items[1].Subject != "prepared" || items[1].Item != "all" || !items[1].Largest {
		t.Errorf("the item is %+v; want few of the %v pages that its preparation reads", items[1], pages)
	}
	for _, says := range []string{"the server has no such thing", "the copy has nothing for it"} {
		if !strings.Contains(out.String(), says) {
			t.Errorf("the log does not say %q: %s", says, out.String())
		}
	}
	bench.Client.Base = "http://127.0.0.1:1"
	if _, err := bench.Singles(ctx, log, &onesource.Shop{Session: "s"}, []onesource.Write{rowFor("light")}, onesource.Pass{}); err == nil {
		t.Error("a server that is gone is a result of the request; want the end of the step")
	}
}

type everyProof struct{ rfc9449.DPoPReplayStorage }

func (everyProof) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	return false, nil
}

func TestTheServersOwnCheckTakesTheTokensOfTheStandIn(t *testing.T) {
	t.Parallel()
	tokens, err := onesource.OpenTokens(t.Context(), t.TempDir(), "writer@here.invalid")
	if err != nil {
		t.Fatal(err)
	}
	defer tokens.Close()
	settings := map[string]string{}
	for _, one := range tokens.Settings() {
		name, value, _ := strings.Cut(one, "=")
		settings[name] = value
	}
	var verifier *ciphertoken.Verifier
	var caller ciphertoken.Caller
	var refused error
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, refused = verifier.Verify(r.Context(), r)
	}))
	defer server.Close()
	if verifier, err = ciphertoken.New(ciphertoken.Options{
		BrokerURL: settings["DISPATCH_AGENT_SECRETS_URL"], Account: ciphertoken.NewAccountToken("", settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]),
		Origins: []string{server.URL}, Replay: everyProof{}, Address: func(r *http.Request) string { return r.RemoteAddr },
	}); err != nil {
		t.Fatal(err)
	}
	client := onesource.NewClient(server.URL, "", &signin.People{})
	for name, c := range map[string]struct {
		token, session, scope string
		projects              []string
	}{
		"a session": {tokens.Session("a-session"), "a-session", "person", nil},
		"a daemon":  {tokens.Daemon("ONE"), "legion-daemon:ONE", "named", []string{"ONE"}},
		"nobody":    {"another", "", "", nil},
	} {
		caller, refused = ciphertoken.Caller{}, nil
		if _, err := client.Do(t.Context(), onesource.Call{Method: http.MethodPost, Path: "/api/v1/x?of=1", Token: c.token, By: tokens}); err != nil {
			t.Fatal(err)
		}
		if (refused != nil) != (c.session == "") || caller.Session != c.session || caller.ProjectScope != c.scope || !slices.Equal(caller.Projects, c.projects) || c.session != "" && caller.Person != "writer@here.invalid" {
			t.Errorf("%s: the server takes %+v, %v", name, caller, refused)
		}
	}
	if file, err := os.Stat(settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]); err != nil || file.Mode().Perm() != 0o600 {
		t.Errorf("the file of the stand-in: %v, %v; want one that its owner alone reads", file, err)
	}
}

func TestTheRequestsAloneTakeAwayWhatTheyMakeAsWhoMadeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tokens, err := onesource.OpenTokens(ctx, t.TempDir(), "writer@here.invalid")
	if err != nil {
		t.Fatal(err)
	}
	defer tokens.Close()
	b := &board{}
	shop := shopOn(t, b)
	const most = "follows many"
	shop.Tokens, shop.Follower = tokens, most
	b.messages = map[string]string{}
	ran := 0
	for _, write := range onesource.Writes() {
		if !slices.Contains([]onesource.Word{"a reply to a message", "a declined question", "a comment by a person, by its later address", "a follow of a thread", "an unfollow of a thread", "a deleted message", "a changed message",
			"a follow by the session with the most follows", "an unfollow by the session with the most follows", "a comment by the session with the most follows"}, write.Name) {
			continue
		}
		ran++
		calls, err := write.Make(ctx, shop.Newcomer(), 2)
		if err != nil {
			t.Fatalf("%s: %v", write.Name, err)
		}
		for _, call := range calls {
			answer, err := shop.Client.Do(ctx, call)
			if err != nil {
				t.Fatalf("%s: %v", write.Name, err)
			}
			shop.Made(call, answer)
			said, _ := call.Body.(map[string]any)
			actor, _ := said["actor"].(map[string]string)
			if named := strings.HasSuffix(call.Path, "/followers/follows%20many") || actor["id"] == most && said["ask_id"] != nil; named != strings.Contains(string(write.Name), "the most follows") {
				t.Errorf("%s: names the session with the most follows: %t", write.Name, named)
			}
		}
	}
	shop.Follower = ""
	for _, write := range onesource.Writes() {
		if !strings.Contains(string(write.Name), "the most follows") {
			continue
		}
		if _, err := write.Make(ctx, shop, 1); err == nil {
			t.Errorf("%s: a copy without a follow has it", write.Name)
		}
	}
	if ran != 10 || b.replies != 2 || len(b.messages) == 0 || len(b.comments) == 0 {
		t.Fatalf("%d requests made %d replies, and %d messages and %d comments stand; the test shows nothing", ran, b.replies, len(b.messages), len(b.comments))
	}
	if left, err := shop.Clean(ctx); err != nil || left != 0 || len(b.messages)+len(b.comments)+len(b.open) != 0 {
		t.Errorf("the clean leaves %d, %v: %d messages, %d comments, %d questions", left, err, len(b.messages), len(b.comments), len(b.open))
	}
}
