package api

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// actorWriteAnswerProbe makes one real write as login, through the HTTP handler, and answers
// its response. site is the exact occurrence the harness asks it to place T at; the callback
// sets up whatever that path needs, and its response must have site's status.
type actorWriteAnswerProbe func(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder

// probeActorWriteAnswers runs each write's callback as bob and then as alice: first for the
// write's first Actor or ActorAct site, and then once more for each probed site no earlier
// pair witnessed. Each pair is checked at every site its route declares for that status
// (checkActorPair), against the actors and acts the database stores once both have answered.
func probeActorWriteAnswers(t *testing.T, rows []actorAnswerCover, witnessed actorWitnesses) {
	probes := actorWriteAnswerProbes()
	declared := map[string][]sessionActorSite{}
	probed := map[string][]sessionActorSite{}
	for _, row := range rows {
		if row.Method == http.MethodGet {
			continue
		}
		name := row.Method + " " + row.Route + " " + row.Status
		declared[name] = append(declared[name], row.site())
		if row.Probe == "WRITE" && row.Target != "IssueClaim" {
			probed[name] = append(probed[name], row.site())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(probed)) {
		if probes[name] == nil {
			t.Errorf("missing real HTTP write probe: %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(probes)) {
		if len(probed[name]) == 0 {
			t.Errorf("stale real HTTP write probe: %s", name)
		}
	}
	if t.Failed() {
		return
	}
	w := newActorAnswerWorld(t)
	w.hush(t)
	for _, name := range slices.Sorted(maps.Keys(probed)) {
		t.Run(name, func(t *testing.T) {
			sites := probed[name]
			slices.SortFunc(sites, func(a, b sessionActorSite) int { return strings.Compare(a.path+" "+a.target, b.path+" "+b.target) })
			status, err := strconv.Atoi(sites[0].status)
			if err != nil {
				t.Fatal(err)
			}
			asked := map[string]bool{}
			for _, site := range sites {
				if witnessed[site.witnessKey()] || asked[site.witnessKey()] {
					continue
				}
				asked[site.witnessKey()] = true
				t.Run(site.path+" "+site.target, func(t *testing.T) {
					answers := map[string][]byte{}
					for _, login := range []string{rlsMember, rlsOwner} {
						w.expected = actorExpectations{}
						answers[login] = wantStatus(t, login+"'s "+name, probes[name](t, w, login, site), status).Body.Bytes()
					}
					if len(w.expected[site.path]) == 0 {
						t.Errorf("%s registered no real-object preservation expectation for %s", name, site.path)
					}
					checkActorPair(t, name, answers[rlsMember], answers[rlsOwner], declared[name], w.expected, witnessed)
				})
			}
		})
	}
}

// probeActorExcludedWriteAnswers reuses the real write drivers without changing a row's
// disposition. The three PUT exclusions also inspect a repeat with the same request key,
// even though their registered routes do not use that key.
func probeActorExcludedWriteAnswers(t *testing.T, excluded []sessionActorSite, witnessed actorWitnesses) {
	t.Helper()
	probes := actorWriteAnswerProbes()
	byRoute := map[string][]sessionActorSite{}
	for _, site := range excluded {
		if site.method != http.MethodGet {
			name := site.method + " " + site.route + " " + site.status
			byRoute[name] = append(byRoute[name], site)
		}
	}
	w := newActorAnswerWorld(t)
	w.hush(t)
	for _, name := range slices.Sorted(maps.Keys(byRoute)) {
		t.Run(name, func(t *testing.T) {
			sites := byRoute[name]
			site := sites[0]
			probe := probes[name]
			if probe == nil {
				t.Fatalf("no real write driver for excluded occurrences: %s", name)
			}
			for _, login := range []string{rlsMember, rlsOwner} {
				t.Run(login, func(t *testing.T) {
					if site.method != http.MethodPut {
						response := wantStatus(t, login+"'s excluded "+name, probe(t, w, login, site), actorWriteStatusCode(t, site))
						var answer struct {
							Ask *struct {
								State string `json:"state"`
							} `json:"ask"`
						}
						if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
							t.Fatal(err)
						}
						if answer.Ask == nil || answer.Ask.State != "open" {
							t.Fatalf("%s holds no open approval ask: the excluded answer/resolution paths prove nothing", name)
						}
						checkActorExcludedAnswer(t, login, "first", response.Body.Bytes(), sites, witnessed)
						return
					}
					if actorWriteUsesKey(t, w, site) {
						t.Fatalf("%s became keyed: the unkeyed exclusion needs a new source proof", name)
					}
					key := uuid.NewString()
					var captured *http.Request
					var body []byte
					routeMux := http.NewServeMux()
					routeMux.HandleFunc(site.method+" "+site.route, func(http.ResponseWriter, *http.Request) {})
					first := func() *httptest.ResponseRecorder {
						handler := w.handler
						defer func() { w.handler = handler }()
						w.handler = http.HandlerFunc(func(answer http.ResponseWriter, request *http.Request) {
							if _, matched := routeMux.Handler(request); matched == site.method+" "+site.route {
								if captured != nil {
									t.Errorf("%s sent more than one initial PUT", name)
								}
								var err error
								body, err = io.ReadAll(request.Body)
								if err != nil {
									t.Errorf("read %s's real request: %v", name, err)
									http.Error(answer, "could not read the test request", http.StatusInternalServerError)
									return
								}
								request.Body = io.NopCloser(bytes.NewReader(body))
								request.Header.Set("Idempotency-Key", key)
								captured = request.Clone(t.Context())
							}
							handler.ServeHTTP(answer, request)
						})
						return probe(t, w, login, site)
					}()
					wantStatus(t, login+"'s first excluded "+name, first, actorWriteStatusCode(t, site))
					if captured == nil || captured.Header.Get("Idempotency-Key") != key || captured.Header.Get("DPoP") != "" {
						t.Fatalf("%s did not capture the real personal-token PUT with its request key", name)
					}
					checkActorExcludedAnswer(t, login, "first", first.Body.Bytes(), sites, witnessed)
					repeat := httptest.NewRequest(captured.Method, captured.URL.String(), bytes.NewReader(body))
					repeat.Header = captured.Header.Clone()
					again := wantStatus(t, login+"'s same-key repeat of "+name, w.serve(t, repeat), actorWriteStatusCode(t, site))
					if replayed(first) || replayed(again) {
						t.Errorf("%s kept an answer for an unkeyed PUT", name)
					}
					checkActorExcludedAnswer(t, login, "repeat", again.Body.Bytes(), sites, witnessed)
				})
			}
		})
	}
}

func TestAKeyedActorAnswerOverOneMiBReducesItsSentBytesWithoutKeepingItsBody(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	parent := titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "The parent whose block the large answer quotes.")
	reply := createThreadComment(t, w.handler, w.issue, map[string]any{"body": "The reply before its correction.", "reply_to": parent, "reply_to_block": "b1"}, rlsMember)
	wantStatus(t, "T deletes the quoted post", w.bearer(t, "agent-token", http.MethodDelete, "/api/v1/comments/"+parent, map[string]any{"actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusOK)
	w.hush(t)
	// Each paragraph is below the text-block bound. The request is below the JSON
	// byte bound, but the answer's Markdown and display tree together exceed 1 MiB.
	body := strings.Repeat(strings.Repeat("x", 8000)+"\n\n", 80)
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/comments/"+reply.ID, map[string]any{"body": body}, "", ""), rlsMember)
		request.Header.Set("Idempotency-Key", key)
		request.Header.Set(displayTreesHeader, "1")
		return w.serve(t, request)
	}
	response := wantStatus(t, "bob's large keyed correction", send(), http.StatusOK)
	if response.Body.Len() <= keyedAnswerKept {
		t.Fatalf("first answer is %d bytes, want over %d: the size row proves nothing", response.Body.Len(), keyedAnswerKept)
	}
	if response.Header().Get("Content-Length") != "" {
		t.Errorf("large reduced answer kept Content-Length %q", response.Header().Get("Content-Length"))
	}
	var got struct {
		Body       string          `json:"body"`
		BodyTree   json.RawMessage `json:"body_tree"`
		ReplyBlock struct {
			DeletedBy json.RawMessage `json:"deleted_by"`
		} `json:"reply_block"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	requireBareActor(t, "the large keyed answer's deleted quote", got.ReplyBlock.DeletedBy, sightHidden)
	if got.Body != body || len(got.BodyTree) == 0 {
		t.Errorf("large answer body has %d bytes and tree %d, want %d unchanged body bytes with its tree", len(got.Body), len(got.BodyTree), len(body))
	}
	again := wantStatus(t, "bob's status-only replay of the large answer", send(), http.StatusOK)
	if code, text := refusalOf(t, again); code != contracts.IdempotencyAnswerNotKept || !replayed(again) || !strings.Contains(text, "answered 200") {
		t.Errorf("large replay: replayed=%v body=%s, want the retained 200 status and %s", replayed(again), again.Body.String(), contracts.IdempotencyAnswerNotKept)
	}
	var status int
	var noBody bool
	if err := w.database.Pool.QueryRow(t.Context(), `select status,response is null from request_keys where idempotency_key=$1`, key).Scan(&status, &noBody); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || !noBody {
		t.Errorf("large key stores status=%d response-is-null=%v, want 200 and true", status, noBody)
	}
}
