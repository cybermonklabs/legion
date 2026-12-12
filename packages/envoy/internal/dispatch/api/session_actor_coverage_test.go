package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// sessionActorSite is one place an answer of an OpenAPI document holds an Actor, an ActorAct or an
// IssueClaim: the document's version, the route and its status, the JSON path from the answer's
// root ($, with [] for each element of an array and {} for each value of an object), what it is,
// and the component that holds it, which names its typed family.
type sessionActorSite struct {
	version                     apiVersion
	method, route, status, path string
	target, holder              string
}

// sessionActorSites is every site of the committed document of version, each once.
func sessionActorSites(t *testing.T, version apiVersion) []sessionActorSite {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
		t.Fatalf("read the committed /api/v%d document: %v", version, err)
	}
	components := document["components"].(map[string]any)
	schemas := components["schemas"].(map[string]any)
	responses, _ := components["responses"].(map[string]any)
	found := map[sessionActorSite]bool{}
	var walk func(schema map[string]any, path string, stack []string, holder string, add func(path, target, holder string))
	walk = func(schema map[string]any, path string, stack []string, holder string, add func(path, target, holder string)) {
		if ref, ok := schema["$ref"].(string); ok {
			name := ref[strings.LastIndex(ref, "/")+1:]
			switch name {
			case "Actor":
				add(path, "Actor", holder)
				add(path+".act", "ActorAct", "Actor")
				return
			case "ActorAct":
				add(path, "ActorAct", holder)
				return
			case "IssueClaim":
				add(path, "IssueClaim", holder)
				add(path+".actor", "Actor", "IssueClaim")
				add(path+".actor.act", "ActorAct", "Actor")
				return
			}
			if slices.Contains(stack, name) {
				return
			}
			if next, ok := schemas[name].(map[string]any); ok {
				walk(next, path, append(slices.Clip(stack), name), name, add)
			}
			return
		}
		for _, key := range []string{"allOf", "anyOf", "oneOf"} {
			parts, _ := schema[key].([]any)
			for _, part := range parts {
				if next, ok := part.(map[string]any); ok {
					walk(next, path, stack, holder, add)
				}
			}
		}
		properties, _ := schema["properties"].(map[string]any)
		for name, property := range properties {
			if next, ok := property.(map[string]any); ok {
				walk(next, path+"."+name, stack, holder, add)
			}
		}
		if items, ok := schema["items"].(map[string]any); ok {
			walk(items, path+"[]", stack, holder, add)
		}
		if extra, ok := schema["additionalProperties"].(map[string]any); ok {
			walk(extra, path+"{}", stack, holder, add)
		}
	}
	paths := document["paths"].(map[string]any)
	for route, item := range paths {
		operations, _ := item.(map[string]any)
		for method, operation := range operations {
			op, ok := operation.(map[string]any)
			if !ok {
				continue
			}
			answers, _ := op["responses"].(map[string]any)
			for status, answer := range answers {
				response, _ := answer.(map[string]any)
				if ref, ok := response["$ref"].(string); ok {
					response, _ = responses[ref[strings.LastIndex(ref, "/")+1:]].(map[string]any)
				}
				content, _ := response["content"].(map[string]any)
				for _, media := range content {
					schema, _ := media.(map[string]any)["schema"].(map[string]any)
					if schema == nil {
						continue
					}
					walk(schema, "$", nil, "", func(path, target, holder string) {
						found[sessionActorSite{version, strings.ToUpper(method), route, status, path, target, holder}] = true
					})
				}
			}
		}
	}
	sites := make([]sessionActorSite, 0, len(found))
	for site := range found {
		sites = append(sites, site)
	}
	return sites
}

// actorAnswerCover is one exact occurrence in the committed contracts and the row that
// exercises it, or a reason the occurrence cannot name a different session.
type actorAnswerCover struct {
	Document string `json:"document"`
	Method   string `json:"method"`
	Route    string `json:"route"`
	Status   string `json:"status"`
	Path     string `json:"path"`
	Target   string `json:"target"`
	Holder   string `json:"holder"`
	Probe    string `json:"probe,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func (site sessionActorSite) coverKey() string {
	return fmt.Sprintf("v%d %s %s %s %s %s %s", site.version, site.method, site.route, site.status, site.path, site.target, site.holder)
}

func (row actorAnswerCover) site() sessionActorSite {
	version := apiV1
	if row.Document == "dispatch-openapi-v2.json" {
		version = apiV2
	}
	return sessionActorSite{version, row.Method, row.Route, row.Status, row.Path, row.Target, row.Holder}
}

func actorAnswerCoverage(t *testing.T) []actorAnswerCover {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "session-actor-answers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []actorAnswerCover
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row actorAnswerCover
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatalf("coverage row %d: %v", len(rows)+1, err)
		}
		if row.Document != "dispatch-openapi.json" && row.Document != "dispatch-openapi-v2.json" {
			t.Fatalf("coverage row %d names unknown document %q", len(rows)+1, row.Document)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestEverySessionActorAnswerIsCovered compares exact occurrences, not component families:
// a new use of an existing component therefore needs a table entry too.
func TestEverySessionActorAnswerIsCovered(t *testing.T) {
	t.Parallel()
	var sites []sessionActorSite
	for _, version := range []apiVersion{apiV1, apiV2} {
		sites = append(sites, sessionActorSites(t, version)...)
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].coverKey() < sites[j].coverKey() })
	rows := actorAnswerCoverage(t)
	t.Run("every_contract_occurrence_has_a_row", func(t *testing.T) {
		want := map[sessionActorSite]bool{}
		for _, site := range sites {
			want[site] = true
		}
		seen := map[sessionActorSite]bool{}
		for _, row := range rows {
			site := row.site()
			if seen[site] {
				t.Errorf("duplicate coverage row: %s", site.coverKey())
			}
			seen[site] = true
			if !want[site] {
				t.Errorf("stale coverage row: %s", site.coverKey())
			}
		}
		for _, site := range sites {
			if !seen[site] {
				t.Errorf("missing coverage row: %s", site.coverKey())
			}
		}
		for _, version := range []apiVersion{apiV1, apiV2} {
			count := 0
			for _, site := range sites {
				if site.version == version {
					count++
				}
			}
			t.Logf("v%d: %d exact actor occurrences", version, count)
		}
	})
	t.Run("every_row_has_a_probe_or_a_sourced_reason", func(t *testing.T) {
		for _, row := range rows {
			key := row.site().coverKey()
			if (row.Probe == "") == (row.Reason == "") {
				t.Errorf("%s: name exactly one probe or reason", key)
				continue
			}
			if row.Probe != "" && row.Probe != "GET" && row.Probe != "WRITE" {
				t.Errorf("%s: unknown probe %q", key, row.Probe)
			}
			if (row.Probe == "GET" && row.Method != http.MethodGet) || (row.Probe == "WRITE" && row.Method == http.MethodGet) {
				t.Errorf("%s: probe %q does not send this method", key, row.Probe)
			}
			if row.Reason != "" && !strings.Contains(row.Reason, ".go:") {
				t.Errorf("%s: reason has no source line: %s", key, row.Reason)
			}
		}
	})
	t.Run("every_event_payload_site_has_a_row", requireActorEventCoverage)
	t.Run("every_frame_session_title_has_a_row", requireActorFrameCoverage)
	witnessed := actorWitnesses{}
	excluded := actorAnswerExclusions()
	absent := actorWitnesses{}
	gateSites := actorAnswerGateReviewers()
	gateWitnessed := actorWitnesses{}
	t.Run("selected_exclusions_keep_their_sourced_disposition", func(t *testing.T) {
		covered := map[sessionActorSite]actorAnswerCover{}
		for _, row := range rows {
			covered[row.site()] = row
		}
		for _, site := range append(slices.Clone(excluded), gateSites...) {
			row, found := covered[site]
			if !found || row.Reason == "" || row.Probe != "" {
				t.Errorf("%s: want the exact excluded occurrence with its sourced reason", site.coverKey())
			}
		}
	})
	t.Run("GET", func(t *testing.T) {
		w := newActorAnswerWorld(t)
		w.seedGETActors(t)
		routes := map[string][]sessionActorSite{}
		for _, site := range sites {
			if site.method == http.MethodGet {
				routes[site.route] = append(routes[site.route], site)
			}
		}
		public := map[string][]byte{}
		for _, route := range slices.Sorted(maps.Keys(routes)) {
			for index, target := range w.targets(t, route, rlsOwner) {
				body := w.asOK(t, rlsOwner, http.MethodGet, target, nil, http.StatusOK).Body.Bytes()
				requireWholeSearchPage(t, route, "the public baseline ("+rlsOwner+")", body)
				public[fmt.Sprintf("%s#%d", route, index)] = body
			}
		}
		w.hush(t)
		for _, login := range []string{rlsMember, rlsOwner} {
			agents := decodeBody[[]agentResponse](t, w.asOK(t, login, http.MethodGet, "/api/v1/agents", nil, http.StatusOK))
			seesT := slices.ContainsFunc(agents, func(agent agentResponse) bool { return agent.SessionID == sightHidden })
			if want := login == rlsOwner; seesT != want {
				t.Fatalf("%s's actual GET browser sees T=%t, want %t: the row proves nothing", login, seesT, want)
			}
			var plan any
			if err := json.Unmarshal(w.asOK(t, login, http.MethodGet, "/api/v1/artifacts/"+w.values["gatePlan"], nil, http.StatusOK).Body.Bytes(), &plan); err != nil {
				t.Fatal(err)
			}
			reviewers := objectsAt(plan, "$.approval.by")
			if len(reviewers) != 1 || reviewers[0]["kind"] != "session" || reviewers[0]["id"] != sightHidden {
				t.Fatalf("%s's plan has no real approval by T: the gate exclusion proves nothing", login)
			}
		}
		for _, route := range slices.Sorted(maps.Keys(routes)) {
			t.Run(route, func(t *testing.T) {
				bobTargets, aliceTargets := w.targets(t, route, rlsMember), w.targets(t, route, rlsOwner)
				if len(bobTargets) != len(aliceTargets) {
					t.Fatalf("%s has %d bob and %d alice variants", route, len(bobTargets), len(aliceTargets))
				}
				for index, aliceTarget := range aliceTargets {
					t.Run(fmt.Sprint(index), func(t *testing.T) {
						bobTarget := bobTargets[index]
						if !sendsItsRow(route, aliceTarget) || !sendsItsRow(route, bobTarget) {
							t.Fatalf("%s / %s do not both request %s", bobTarget, aliceTarget, route)
						}
						bob := w.asOK(t, rlsMember, http.MethodGet, bobTarget, nil, http.StatusOK).Body.Bytes()
						alice := w.asOK(t, rlsOwner, http.MethodGet, aliceTarget, nil, http.StatusOK).Body.Bytes()
						requireWholeSearchPage(t, route, rlsMember, bob)
						requireWholeSearchPage(t, route, rlsOwner, alice)
						expected := actorExpectations(actorObjectsOfT(t, public[fmt.Sprintf("%s#%d", route, index)], routes[route]))
						checkActorPair(t, "GET "+aliceTarget, bob, alice, routes[route], expected, witnessed)
						var exclusions []sessionActorSite
						for _, site := range excluded {
							if site.method == http.MethodGet && site.route == route {
								exclusions = append(exclusions, site)
							}
						}
						if len(exclusions) > 0 {
							checkActorExcludedAnswer(t, rlsMember, "first", bob, exclusions, absent)
							checkActorExcludedAnswer(t, rlsOwner, "first", alice, exclusions, absent)
						}
						for _, site := range gateSites {
							if site.route == route {
								checkActorGateReviewers(t, rlsMember, bob, site, gateWitnessed)
								checkActorGateReviewers(t, rlsOwner, alice, site, gateWitnessed)
							}
						}
					})
				}
			})
		}
	})
	t.Run("WRITE", func(t *testing.T) { probeActorWriteAnswers(t, rows, witnessed) })
	t.Run("excluded_WRITE", func(t *testing.T) { probeActorExcludedWriteAnswers(t, excluded, absent) })
	t.Run("every_selected_exclusion_was_absent", func(t *testing.T) {
		for _, site := range excluded {
			attempts := []string{"first"}
			if site.method == http.MethodPut {
				attempts = append(attempts, "repeat")
			}
			for _, login := range []string{rlsMember, rlsOwner} {
				for _, attempt := range attempts {
					if !absent[site.witnessKey()+" "+login+" "+attempt] {
						t.Errorf("no %s %s answer proved the exclusion at %s", login, attempt, site.coverKey())
					}
				}
			}
		}
	})
	t.Run("every_gate_exclusion_had_a_person_reviewer", func(t *testing.T) {
		for _, site := range gateSites {
			for _, login := range []string{rlsMember, rlsOwner} {
				if !gateWitnessed[site.witnessKey()+" "+login] {
					t.Errorf("no %s answer held a person reviewer at %s", login, site.coverKey())
				}
			}
		}
	})
	t.Run("every_probed_occurrence_held_T", func(t *testing.T) {
		missing, probed := 0, 0
		for _, row := range rows {
			if row.Probe == "" {
				continue
			}
			probed++
			site := row.site()
			if site.target == "IssueClaim" {
				// A claim is covered by its actor, the child the contracts declare under it.
				site.path, site.target, site.holder = site.path+".actor", "Actor", "IssueClaim"
			}
			if !witnessed[site.witnessKey()] {
				missing++
				t.Errorf("no %s probe held T at %s", row.Probe, row.site().coverKey())
			}
		}
		t.Logf("%d of %d probed occurrences were never witnessed", missing, probed)
	})
}

// actorAnswerExclusions names the exact reason-backed occurrences whose absence the HTTP
// coverage sweep checks independently of the inventory's wording.
func actorAnswerExclusions() []sessionActorSite {
	var sites []sessionActorSite
	for _, field := range []string{"by", "requested_by"} {
		path := "$.outgoing[].artifact.approval." + field
		sites = append(sites,
			sessionActorSite{apiV1, http.MethodGet, "/api/v1/artifacts/{id}/references", "200", path, "Actor", "ArtifactApproval"},
			sessionActorSite{apiV1, http.MethodGet, "/api/v1/artifacts/{id}/references", "200", path + ".act", "ActorAct", "Actor"})
	}
	for _, version := range []apiVersion{apiV1, apiV2} {
		route := versionPrefix(version) + "/artifacts/{id}/approval-requests"
		for _, status := range []string{"200", "201"} {
			sites = append(sites,
				sessionActorSite{version, http.MethodPost, route, status, "$.ask.answer.act", "ActorAct", "AskAnswerWithTrees"},
				sessionActorSite{version, http.MethodPost, route, status, "$.ask.resolution.actor", "Actor", "AskResolutionWithTrees"},
				sessionActorSite{version, http.MethodPost, route, status, "$.ask.resolution.actor.act", "ActorAct", "Actor"})
		}
		sites = append(sites, sessionActorSite{version, http.MethodPut,
			versionPrefix(version) + "/settings/delivery", "200", "$.updated_by.act", "ActorAct", "Actor"})
	}
	return append(sites, sessionActorSite{apiV1, http.MethodPut,
		"/api/v1/projects/{key}/architecture-sources/{owner}/{repo}", "200", "$.created_by.act", "ActorAct", "Actor"})
}

func actorAnswerGateReviewers() []sessionActorSite {
	return []sessionActorSite{
		{apiV1, http.MethodGet, "/api/v1/inbox", "200", "$[].approval_gate[].approval.by", "Actor", "ArtifactApproval"},
		{apiV1, http.MethodGet, "/api/v1/issues/{key}", "200", "$.approval_gate[].approval.by", "Actor", "ArtifactApproval"},
		{apiV1, http.MethodGet, "/api/v1/me/replies", "200", "$.rows[].approval_gate[].approval.by", "Actor", "ArtifactApproval"},
		{apiV2, http.MethodGet, "/api/v2/me/threads", "200", "$.items[].approval_gate[].approval.by", "Actor", "ArtifactApproval"},
	}
}

func actorGateReviewerError(answer any, site sessionActorSite) error {
	for _, reviewer := range objectsAt(answer, site.path) {
		if reviewer["kind"] != "user" {
			return fmt.Errorf("%s holds a non-person gate reviewer: %v", site.coverKey(), reviewer)
		}
	}
	return nil
}

func checkActorGateReviewers(t *testing.T, login string, raw []byte, site sessionActorSite, witnessed actorWitnesses) {
	t.Helper()
	var answer any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if err := actorGateReviewerError(answer, site); err != nil {
		t.Errorf("%s's gate answer: %v", login, err)
		return
	}
	if len(objectsAt(answer, site.path)) == 0 {
		return
	}
	var control any
	if err := json.Unmarshal(raw, &control); err != nil {
		t.Fatal(err)
	}
	reviewer := objectsAt(control, site.path)[0]
	reviewer["kind"], reviewer["id"] = "session", sightHidden
	if actorGateReviewerError(control, site) == nil {
		t.Errorf("%s: a planted session reviewer passed the gate exclusion", site.coverKey())
		return
	}
	witnessed[site.witnessKey()+" "+login] = true
}

func actorExcludedAnswerError(answer any, site sessionActorSite) error {
	if found := objectsAt(answer, site.path); len(found) > 0 {
		return fmt.Errorf("%s holds an excluded actor or act: %v", site.coverKey(), found)
	}
	return nil
}

// checkActorExcludedAnswer checks the actual answer and plants each excluded path into a copy
// of it. The same predicate must reject the planted hidden actor or act.
func checkActorExcludedAnswer(t *testing.T, login, attempt string, raw []byte, sites []sessionActorSite, witnessed actorWitnesses) {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if sites[0].method == http.MethodGet && len(objectsAt(answer, "$.outgoing[].artifact")) == 0 {
		t.Fatalf("%s's references answer holds no outgoing document: the exclusion proves nothing", login)
	}
	for _, site := range sites {
		if err := actorExcludedAnswerError(answer, site); err != nil {
			t.Errorf("%s's %s answer: %v", login, attempt, err)
			continue
		}
		var planted any = map[string]any{"kind": "session", "id": sightHidden, "title": sightHiddenTitle}
		if site.target == "ActorAct" {
			planted = map[string]any{"session": sightHidden, "token_name": sightHiddenTitle}
		}
		steps := strings.Split(strings.TrimPrefix(site.path, "$."), ".")
		for index := len(steps) - 1; index >= 0; index-- {
			name := strings.TrimSuffix(steps[index], "[]")
			if name != steps[index] {
				planted = []any{planted}
			}
			planted = map[string]any{name: planted}
		}
		control := maps.Clone(answer)
		maps.Copy(control, planted.(map[string]any))
		if actorExcludedAnswerError(control, site) == nil {
			t.Errorf("%s: a planted excluded path passed the absence check", site.coverKey())
			continue
		}
		witnessed[site.witnessKey()+" "+login+" "+attempt] = true
	}
}

// requireWholeSearchPage fails t unless raw, viewer's answer to a route of searchHitRoutes, holds
// on its page every hit its total counts: results on /api/v1, items on /api/v2. The probe inspects
// every hit, whatever its rank or its place in the order, so it reads each such route on one page
// (actorAnswerWorld.target), and a world whose hits outgrow that page fails here rather than
// leaving a hit unread. It checks nothing on any other route.
func requireWholeSearchPage(t *testing.T, route, viewer string, raw []byte) {
	t.Helper()
	if !searchHitRoutes[route] {
		return
	}
	var answer struct {
		Results []json.RawMessage `json:"results"`
		Items   []json.RawMessage `json:"items"`
		Total   int               `json:"total"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("GET %s as %s: decode the search answer: %v", route, viewer, err)
	}
	held := len(answer.Results)
	if strings.HasPrefix(route, "/api/v2/") {
		held = len(answer.Items)
	}
	if held != answer.Total {
		t.Fatalf("GET %s as %s: the page holds %d hits, the total counts %d; the probe reads every hit, on one page of at most %d (searchMaxLimit)",
			route, viewer, held, answer.Total, searchMaxLimit)
	}
}

// actorWitnesses is each exact occurrence, method route status path and target, at which
// alice's answer held T whole and bob's answer held it reduced.
type actorWitnesses map[string]bool

// witnessKey retains the full contract occurrence, including a schema holder when
// the same JSON path is reached through two declared response alternatives.
func (site sessionActorSite) witnessKey() string {
	return site.coverKey()
}

// actorExpectations holds the whole actors or acts a real provisioning write, public read,
// or stored row supplied for each exact path of one answer. Each value is canonical JSON.
type actorExpectations map[string][]string

// checkActorPair checks every declared actor and act for bob. A path is witnessed only when
// alice's complete multiset at that path equals its real-object expectations and bob's
// corresponding site is reduced. Under a hidden Actor, act is absent with that Actor's other
// metadata; under every other container and at a standalone act site it is {"session":T}.
func checkActorPair(t *testing.T, what string, bobRaw, aliceRaw []byte, sites []sessionActorSite, expected actorExpectations, witnessed actorWitnesses) {
	t.Helper()
	var bob, alice any
	if err := json.Unmarshal(bobRaw, &bob); err != nil {
		t.Fatalf("bob's %s: %v", what, err)
	}
	if err := json.Unmarshal(aliceRaw, &alice); err != nil {
		t.Fatalf("alice's %s: %v", what, err)
	}
	if strings.Contains(string(bobRaw), sightHiddenTitle) {
		t.Errorf("bob's %s carries T's title: %s", what, cutBody(string(bobRaw)))
	}
	bare := map[string]any{"kind": "session", "id": sightHidden}
	bareAct := map[string]any{"session": sightHidden}
	checked := map[string]bool{}
	for _, site := range sites {
		key := site.witnessKey()
		if site.target == "IssueClaim" || checked[key] {
			continue
		}
		checked[key] = true
		ok := true
		var whole []string
		for _, value := range actorsAt(alice, site.path, sightHidden) {
			if (site.target == "Actor" && value["kind"] == "session" && value["id"] == sightHidden) ||
				(site.target == "ActorAct" && value["session"] == sightHidden) {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				whole = append(whole, string(raw))
			}
		}
		slices.Sort(whole)
		want := slices.Clone(expected[site.path])
		slices.Sort(want)
		// An unregistered path can still fail for a leak, but cannot count as covered.
		if len(want) > 0 && !slices.Equal(whole, want) {
			ok = false
			t.Errorf("alice's %s at %s differs from that probe's whole real object:\ngot %v\nwant %v", what, site.path, whole, want)
		}
		switch {
		case site.target == "Actor":
			kept := 0
			for _, actor := range actorsAt(bob, site.path, sightHidden) {
				if actor["id"] != sightHidden {
					continue
				}
				kept++
				if !reflect.DeepEqual(actor, bare) {
					ok = false
					t.Errorf("bob's %s at %s = %v, want exactly %v", what, site.path, actor, bare)
				}
			}
			if len(whole) > 0 && kept == 0 {
				ok = false
				t.Errorf("bob's %s holds no actor of T at %s, where alice reads one", what, site.path)
			}
		case site.holder != "Actor":
			kept := 0
			for _, act := range actorsAt(bob, site.path, sightHidden) {
				if act["session"] != sightHidden {
					continue
				}
				kept++
				if !reflect.DeepEqual(act, bareAct) {
					ok = false
					t.Errorf("bob's %s at %s = %v, want exactly %v", what, site.path, act, bareAct)
				}
			}
			if len(whole) > 0 && kept == 0 {
				ok = false
				t.Errorf("bob's %s holds no act of T at %s, where alice reads one", what, site.path)
			}
		default:
			container := strings.TrimSuffix(site.path, ".act")
			var aliceSelf, aliceOther, bobSelf, bobOther int
			for _, actor := range objectsAt(alice, container) {
				act, _ := actor["act"].(map[string]any)
				if act == nil || act["session"] != sightHidden {
					continue
				}
				if actor["kind"] == "session" && actor["id"] == sightHidden {
					aliceSelf++
				} else {
					aliceOther++
				}
			}
			for _, actor := range objectsAt(bob, container) {
				act, hasAct := actor["act"].(map[string]any)
				switch {
				case actor["kind"] == "session" && actor["id"] == sightHidden:
					if !reflect.DeepEqual(actor, bare) {
						ok = false
						t.Errorf("bob's %s at %s = %v, want the hidden container as %v with no act", what, container, actor, bare)
					} else {
						bobSelf++
					}
				case hasAct && act["session"] == sightHidden:
					if !reflect.DeepEqual(act, bareAct) {
						ok = false
						t.Errorf("bob's %s at %s = %v, want exactly %v", what, site.path, act, bareAct)
					} else {
						bobOther++
					}
				}
			}
			if aliceSelf > 0 && bobSelf == 0 {
				ok = false
				t.Errorf("bob's %s has no bare T container at %s for alice's act of T", what, container)
			}
			if aliceOther > 0 && bobOther == 0 {
				ok = false
				t.Errorf("bob's %s has no session-only act at %s under a non-T container", what, site.path)
			}
		}
		if len(want) > 0 && len(whole) > 0 && ok {
			witnessed[key] = true
		}
	}
}

func objectsAt(answer any, path string) []map[string]any {
	// actorsAt walks both actor and act paths; an empty session selects every object.
	return actorsAt(answer, path, "")
}

// actorObjectsOfT records each full actor or act at its declared path. Comparing
// these records holds alice's answer to every field, not just the title's presence.
func actorObjectsOfT(t *testing.T, raw []byte, sites []sessionActorSite) map[string][]string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	seen := map[string]bool{}
	for _, site := range sites {
		if site.target == "IssueClaim" || seen[site.path] {
			continue
		}
		seen[site.path] = true
		for _, actor := range actorsAt(answer, site.path, sightHidden) {
			encoded, err := json.Marshal(actor)
			if err != nil {
				t.Fatal(err)
			}
			found[site.path] = append(found[site.path], string(encoded))
		}
		slices.Sort(found[site.path])
	}
	return found
}

// actorsAt is each actor of session at path in answer, a decoded answer.
func actorsAt(answer any, path, session string) []map[string]any {
	steps := strings.Split(strings.TrimPrefix(path, "$"), ".")
	var found []map[string]any
	var walk func(node any, steps []string)
	walk = func(node any, steps []string) {
		if len(steps) == 0 {
			if actor, ok := node.(map[string]any); ok && (session == "" || actor["id"] == session || actor["session"] == session) {
				found = append(found, actor)
			}
			return
		}
		step := steps[0]
		if step == "" {
			walk(node, steps[1:])
			return
		}
		name := strings.TrimRight(step, "[]{}")
		value := node
		if name != "" {
			object, ok := node.(map[string]any)
			if !ok {
				return
			}
			value = object[name]
		}
		suffix := step[len(name):]
		var expand func(node any, suffix string)
		expand = func(node any, suffix string) {
			switch {
			case suffix == "":
				walk(node, steps[1:])
			case strings.HasPrefix(suffix, "[]"):
				items, _ := node.([]any)
				for _, item := range items {
					expand(item, suffix[2:])
				}
			case strings.HasPrefix(suffix, "{}"):
				values, _ := node.(map[string]any)
				for _, item := range values {
					expand(item, suffix[2:])
				}
			}
		}
		expand(value, suffix)
	}
	walk(answer, steps)
	return found
}
