//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const undeclaredMember = "zz_undeclared"

var membersTakenAsTheyCome = map[string][]string{
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {"inputs"},
}

var uploadsThatKeepARefusal = []string{
	"POST /api/v2/agents/{session_id}/artifacts",
	"POST /api/v2/issues/{key}/artifacts",
	"POST /api/v2/projects/{key}/artifacts",
}

func askStrictly(sending *http.Request) {
	sending.Header.Add("Prefer", routing.StrictReadingPreference)
}

func readStrictly(response *httptest.ResponseRecorder) bool {
	return slices.Contains(response.Header().Values("Preference-Applied"), routing.StrictReadingPreference)
}

func requireReadStrictly(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if !readStrictly(response) {
		t.Errorf("the answer %d says Preference-Applied %q, want %q there", response.Code,
			response.Header().Values("Preference-Applied"), routing.StrictReadingPreference)
	}
}

type walkedWrite struct {
	name   string
	route  core.ApiRouteForTest
	status int
	setup  func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, preparedWrite)
}

type preparedWrite struct {
	as          testserver.TourCaller
	request     func(t *testing.T, key string) *http.Request
	body        []byte
	contentType string
}

func (walked walkedWrite) answers(code int) bool {
	return code == walked.status || walked.status == 0 && code/100 == 2
}

func (walked walkedWrite) prepare(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, preparedWrite) {
	t.Helper()
	tour, write := walked.setup(t, tour)
	sending := write.request(t, "")
	var err error
	if write.body, err = io.ReadAll(sending.Body); err != nil {
		t.Fatal(err)
	}
	write.contentType = sending.Header.Get("Content-Type")
	return tour, write
}

func (write preparedWrite) sending(t *testing.T, route core.ApiRouteForTest, body []byte, contentType string) *http.Request {
	t.Helper()
	key := ""
	if usecases.KeyedMethodForTest(route) {
		key = uuid.NewString()
	}
	return write.sendingUnder(t, key, body, contentType)
}

func (write preparedWrite) sendingUnder(t *testing.T, key string, body []byte, contentType string) *http.Request {
	t.Helper()
	sending := write.request(t, key)
	sending.Body, sending.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	sending.Header.Set("Content-Type", contentType)
	return sending
}

func walkedWrites(t *testing.T, table []core.ApiRouteForTest) []walkedWrite {
	t.Helper()
	var writes []walkedWrite
	routes, stepped := map[string]core.ApiRouteForTest{}, map[string]bool{}
	for _, route := range table {
		routes[route.Method+" "+route.Pattern] = route
	}
	for _, step := range testserver.TourSteps() {
		if step.Method == http.MethodGet {
			continue
		}
		route, mounted := routes[step.Route()]
		if !mounted {
			t.Fatalf("the table mounts no %s", step.Route())
		}
		stepped[step.Route()] = true
		writes = append(writes, walkedWrite{name: step.NameMethod(), route: route, status: step.Status,
			setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, preparedWrite) {
				tour, request := step.SetupMethod(t, tour)
				return tour, preparedWrite{as: request.As, request: func(t *testing.T, key string) *http.Request {
					return tour.Request(t, route, request, key)
				}}
			}})
	}
	prepared, sends := preparedFirstCommitWrites(), callerfixture.CallerWriteSends()
	for name, route := range routes {
		if !route.ReadsStrictly() || route.AtSecondAddress() || stepped[name] || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		writes = append(writes, walkedWrite{name: name, route: route,
			setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, preparedWrite) {
				tour, write, known := knownFirstCommitWrite(t, tour, name, prepared, sends)
				if !known {
					t.Fatalf("%s is no step of the tour and nothing here sends it: give it a step, or a request in callerfixture.CallerWriteSends", name)
				}
				return tour, preparedWrite{as: write.as, request: write.request}
			}})
	}
	slices.SortStableFunc(writes, func(a, b walkedWrite) int { return strings.Compare(a.name, b.name) })
	return writes
}

func writeNamed(t *testing.T, table []core.ApiRouteForTest, name string) walkedWrite {
	t.Helper()
	writes := walkedWrites(t, table)
	at := slices.IndexFunc(writes, func(write walkedWrite) bool { return write.name == name })
	if at < 0 {
		t.Fatalf("no walked write is named %s", name)
	}
	return writes[at]
}

type refusedMember struct {
	sentence string
	member   string
	place    string
	status   int
	code     string
}

const (
	bodyWith = "a body with "
	itemOf   = "an item of "
)

var alwaysRefusesSentence = regexp.MustCompile(`This route always refuses (?:an undeclared member|the member (\S+)) of (.+?), with (\d+) ([A-Z_]+)\.`)

func membersAlwaysRefused(t *testing.T, name, description string) []refusedMember {
	t.Helper()
	var refused []refusedMember
	for _, read := range alwaysRefusesSentence.FindAllStringSubmatch(description, -1) {
		status, err := strconv.Atoi(read[3])
		if err != nil {
			t.Fatal(err)
		}
		member := read[1]
		if member == "" {
			member = undeclaredMember
		}
		refused = append(refused, refusedMember{sentence: read[0], member: member, place: read[2], status: status, code: read[4]})
	}
	if said := strings.Count(description, "always refuses"); said != len(refused) {
		t.Fatalf("the description of %s says %d times what the route always refuses, and %d of them read as routing.AlwaysRefuses writes them: %s",
			name, said, len(refused), description)
	}
	return refused
}

func (refused refusedMember) byTheRoute(t *testing.T, response *httptest.ResponseRecorder) bool {
	t.Helper()
	code, text := testserver.RefusalOf(t, response)
	return response.Code == refused.status && code == refused.code && strings.Contains(text, refused.member) &&
		!strings.Contains(response.Body.String(), `"undeclared":`)
}

func (refused refusedMember) in(body map[string]any) (map[string]any, bool) {
	if refused.place == "the body" {
		return body, true
	}
	if member, whole := strings.CutPrefix(refused.place, bodyWith); whole {
		_, held := body[member]
		return body, held
	}
	if member, named := strings.CutPrefix(refused.place, itemOf); named {
		items, _ := body[member].(map[string]any)
		for _, item := range items {
			if object, _ := item.(map[string]any); object != nil {
				return object, true
			}
		}
		return nil, false
	}
	if operation, list, listed := strings.Cut(strings.TrimPrefix(refused.place, "a "), " in "); listed {
		items, _ := body[list].([]any)
		for _, item := range items {
			if object, _ := item.(map[string]any); object["op"] == operation {
				return object, true
			}
		}
		return nil, false
	}
	object, held := body[refused.place].(map[string]any)
	if !held {
		object = map[string]any{}
		body[refused.place] = object
	}
	return object, true
}

func jsonBody(t *testing.T, sent []byte) map[string]any {
	t.Helper()
	body := map[string]any{}
	if len(sent) == 0 {
		return body
	}
	decoder := json.NewDecoder(bytes.NewReader(sent))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("the write's body %s is no JSON object to add a member to: %v", sent, err)
	}
	if body == nil {
		return map[string]any{}
	}
	return body
}

func encodedBody(t *testing.T, body any) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func withMemberInEachObject(value any, path string) []string {
	var paths []string
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			paths = append(paths, withMemberInEachObject(value[name], strings.TrimPrefix(path+"."+name, "."))...)
		}
		value[undeclaredMember] = nil
		paths = append(paths, strings.TrimPrefix(path+"."+undeclaredMember, "."))
	case []any:
		for index, item := range value {
			paths = append(paths, withMemberInEachObject(item, fmt.Sprintf("%s[%d]", path, index))...)
		}
	}
	return paths
}

var indexInPath = regexp.MustCompile(`\[\d+\]`)

func takenAsItComes(name, path string) bool {
	object := strings.TrimSuffix(indexInPath.ReplaceAllString(path, "[]"), "."+undeclaredMember)
	return slices.ContainsFunc(membersTakenAsTheyCome[name], func(taken string) bool {
		return object == taken || strings.HasPrefix(object, taken+".") || strings.HasPrefix(object, taken+"[]")
	})
}

func withFieldAfterTheFile(t *testing.T, sent []byte, contentType string) ([]byte, string) {
	t.Helper()
	_, parameters, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	var with bytes.Buffer
	reader, writer := multipart.NewReader(bytes.NewReader(sent), parameters["boundary"]), multipart.NewWriter(&with)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		copied, err := writer.CreatePart(part.Header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(copied, part); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.WriteField(undeclaredMember, "1"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return with.Bytes(), writer.FormDataContentType()
}

func isUpload(contentType string) bool { return strings.HasPrefix(contentType, "multipart/") }

func requireUndeclaredRefused(t *testing.T, response *httptest.ResponseRecorder, want []string) {
	t.Helper()
	refusal := apitest.DecodeBody[routing.UndeclaredMembersBody](t, response)
	got := slices.Sorted(slices.Values(refusal.Undeclared))
	slices.Sort(want)
	if response.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidInput.Name() || !slices.Equal(got, want) {
		t.Fatalf("read strictly: want 400 INVALID_INPUT that names %q, answered %d %s", want, response.Code, response.Body.String())
	}
	for _, path := range want {
		if !strings.Contains(refusal.Error, path) {
			t.Errorf("the refusal's text %q does not name %s", refusal.Error, path)
		}
	}
	requireReadStrictly(t, response)
}

func descriptionsOfV2(t *testing.T) map[string]string {
	t.Helper()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	descriptions := map[string]string{}
	paths, _ := tree.(map[string]any)["paths"].(map[string]any)
	for pattern, item := range paths {
		for method, operation := range item.(map[string]any) {
			if operation, ok := operation.(map[string]any); ok {
				descriptions[strings.ToUpper(method)+" "+pattern], _ = operation["description"].(string)
			}
		}
	}
	return descriptions
}

const undeclaredWalkGroups = 3

func testUndeclaredMembers(t *testing.T, table []core.ApiRouteForTest) {
	writes, descriptions := walkedWrites(t, table), descriptionsOfV2(t)
	var mutex sync.Mutex
	refusedAt := map[string]bool{}
	testcleanup.Add(t, func() {
		for name, description := range descriptions {
			for _, refused := range membersAlwaysRefused(t, name, description) {
				if !refusedAt[name+refused.sentence] {
					t.Errorf("no write of the walk sends %s a member at %s, which its description says is always refused: give it a step that does", name, refused.place)
				}
			}
		}
	})
	for group := range undeclaredWalkGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, undeclaredWalkGroups), func(t *testing.T) {
			t.Parallel()
			walked := witnessedTour(t)
			testserver.EnsureRelayBeside(t, walked.Database)
			for index := group; index < len(writes); index += undeclaredWalkGroups {
				write := writes[index]
				t.Run(write.name, func(t *testing.T) {
					name := write.route.Method + " " + write.route.Pattern
					description, described := descriptions[name]
					if !described {
						t.Fatalf("the /api/v2 document describes no %s", name)
					}
					tour, prepared := write.prepare(t, walked)
					tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/me"}}),
						testserver.TourRequest{As: prepared.as}, ""))
					refuse := func(sending *http.Request, body []byte, what string, hold func(*httptest.ResponseRecorder), kept ...string) {
						t.Helper()
						testserver.AwaitQuietDatabase(t, tour.Database, false)
						before := tour.TablesBeforeRefusal(t)
						hold(tour.Serve(sending))
						asked := testserver.TourRequest{As: prepared.as}
						if !isUpload(sending.Header.Get("Content-Type")) && len(body) > 0 {
							asked.Body = json.RawMessage(body)
						}
						before.HoldAfterRefusal(t, tour, asked, sending, write.name+" "+what, kept...)
					}
					always := membersAlwaysRefused(t, name, description)
					if write.status < http.StatusMultipleChoices {
						body, contentType := prepared.body, prepared.contentType
						want := []string{undeclaredMember}
						if isUpload(contentType) {
							body, contentType = withFieldAfterTheFile(t, body, contentType)
						} else {
							object := jsonBody(t, body)
							want = slices.DeleteFunc(withMemberInEachObject(object, ""), func(path string) bool { return takenAsItComes(name, path) })
							object[undeclaredMember] = map[string]any{"deep": []int{1}}
							body, contentType = encodedBody(t, object), "application/json"
						}
						sending := prepared.sending(t, write.route, body, contentType)
						askStrictly(sending)
						var kept []string
						if slices.Contains(uploadsThatKeepARefusal, name) {
							kept = append(kept, "request_keys")
						}
						refuse(sending, body, "read strictly", func(response *httptest.ResponseRecorder) {
							if !slices.ContainsFunc(always, func(refused refusedMember) bool {
								return refused.member == undeclaredMember && refused.byTheRoute(t, response)
							}) {
								requireUndeclaredRefused(t, response, want)
							}
						}, kept...)
					}
					inTheBody := false
					for _, refused := range always {
						object := jsonBody(t, prepared.body)
						place, held := refused.in(object)
						if !held {
							continue
						}
						place[refused.member] = "1"
						body := encodedBody(t, object)
						what := "with " + refused.member + " in " + refused.place
						refuse(prepared.sendingUnder(t, "", body, "application/json"), body, what, func(response *httptest.ResponseRecorder) {
							if !refused.byTheRoute(t, response) {
								t.Fatalf("%s: answered %d %s, want %d %s that names it, as the description says",
									what, response.Code, response.Body.String(), refused.status, refused.code)
							}
						})
						strictly := prepared.sendingUnder(t, "", body, "application/json")
						askStrictly(strictly)
						refuse(strictly, body, what+", read strictly", func(response *httptest.ResponseRecorder) {
							code, text := testserver.RefusalOf(t, response)
							if !refused.byTheRoute(t, response) && (response.Code != http.StatusBadRequest || code != apicode.InvalidInput.Name() || !strings.Contains(text, refused.member)) {
								t.Fatalf("%s, read strictly: answered %d %s, want a 400 that names it", what, response.Code, response.Body.String())
							}
						})
						mutex.Lock()
						refusedAt[name+refused.sentence] = true
						mutex.Unlock()
						inTheBody = inTheBody || refused.member == undeclaredMember && (refused.place == "the body" || strings.HasPrefix(refused.place, bodyWith))
					}
					if inTheBody {
						return
					}
					body, contentType := prepared.body, prepared.contentType
					if isUpload(contentType) {
						body, contentType = withFieldAfterTheFile(t, body, contentType)
					} else {
						object := jsonBody(t, body)
						object[undeclaredMember] = map[string]any{"deep": []int{1}}
						body, contentType = encodedBody(t, object), "application/json"
					}
					response := tour.Serve(prepared.sending(t, write.route, body, contentType))
					if !write.answers(response.Code) {
						t.Fatalf("with a member the route does not declare: answered %d %s, want %d as without it",
							response.Code, response.Body.String(), write.status)
					}
					if readStrictly(response) {
						t.Errorf("a write that did not ask for the strict reading is told that it was read strictly")
					}
					if write.status == 0 {
						tour, prepared := write.prepare(t, walked)
						sending := prepared.sending(t, write.route, prepared.body, prepared.contentType)
						askStrictly(sending)
						response := tour.Serve(sending)
						if !write.answers(response.Code) {
							t.Fatalf("with its declared members alone, read strictly: answered %d %s, want a success", response.Code, response.Body.String())
						}
						requireReadStrictly(t, response)
					}
				})
			}
		})
	}
}

func undeclaredTour(t *testing.T) (*testserver.RouteTour, []core.ApiRouteForTest) {
	t.Helper()
	return testserver.NewRouteTourServing(t, apptest.RegisterModules), apptest.ReadOnlyTable()
}

const (
	nodeOperationsWrite = "POST /api/v2/issues/{key}/node-operations"
	issueFileWrite      = "POST /api/v2/issues/{key}/artifacts"
	unfollowWrite       = "DELETE /api/v2/asks/{id}/followers/{session_id}"
)

// A write that asks for the strict reading is told of a member inside one of its operations by that
// member's path, and stores none of its operations. The same body without the word is stored.
func TestAStrictWriteNamesAMemberInsideOneOperation(t *testing.T) {
	t.Parallel()
	tour, table := undeclaredTour(t)
	write := writeNamed(t, table, nodeOperationsWrite)
	tour, prepared := write.prepare(t, tour)
	object := jsonBody(t, prepared.body)
	first := object["ops"].([]any)[0].(map[string]any)
	ops := make([]any, 3)
	for index := range ops {
		op := maps.Clone(first)
		op["text"] = fmt.Sprintf("Writes keep their order, part %d.", index+1)
		ops[index] = op
	}
	ops[2].(map[string]any)["titel"] = "Order"
	body := encodedBody(t, map[string]any{"ops": ops})

	sending := prepared.sending(t, write.route, body, "application/json")
	askStrictly(sending)
	before := tour.TablesBeforeRefusal(t)
	requireUndeclaredRefused(t, tour.Serve(sending), []string{"ops[2].titel"})
	before.HoldAfterRefusal(t, tour, testserver.TourRequest{As: prepared.as}, sending, "a strict write with a member inside one operation")

	if response := tour.Serve(prepared.sending(t, write.route, body, "application/json")); response.Code != http.StatusOK || readStrictly(response) {
		t.Fatalf("without the word: answered %d %s %v, want 200 and no word", response.Code, response.Body.String(), response.Header())
	}
}

// A request that asks for the strict reading and for the recipients of its write is told of both. The
// write has no body of its own to answer, since only such an answer is changed by the second word.
func TestBothPreferencesOfAWriteAreApplied(t *testing.T) {
	t.Parallel()
	tour, table := undeclaredTour(t)
	write := writeNamed(t, table, unfollowWrite)
	for _, key := range []string{"", uuid.NewString()} {
		tour, prepared := write.prepare(t, tour)
		sending := prepared.sendingUnder(t, key, prepared.body, prepared.contentType)
		sending.Header.Set("Prefer", routing.RecipientPreference+", "+routing.StrictReadingPreference)
		response := tour.Serve(sending)
		applied := slices.Sorted(slices.Values(response.Header().Values("Preference-Applied")))
		want := slices.Sorted(slices.Values([]string{routing.RecipientPreference, routing.StrictReadingPreference}))
		if response.Code != http.StatusOK || !slices.Equal(applied, want) || !strings.Contains(response.Body.String(), `"write_recipients"`) {
			t.Errorf("under the key %q: answered with Preference-Applied %q, want 200 with the recipients and %q: %d %s",
				key, applied, want, response.Code, response.Body.String())
		}
	}
}

// A key that a strict refusal answered takes the corrected body as it does after the decoder's own
// refusal: a JSON body runs, and an upload, whose refusal is kept, is told that the key is used.
func TestAKeyAfterAStrictRefusalIsAsAfterARefusalOfTheDecoder(t *testing.T) {
	t.Parallel()
	tour, table := undeclaredTour(t)
	for _, name := range []string{nodeOperationsWrite, issueFileWrite} {
		t.Run(name, func(t *testing.T) {
			write := writeNamed(t, table, name)
			corrected := func(refuse func(t *testing.T, prepared preparedWrite) ([]byte, string)) string {
				t.Helper()
				tour, prepared := write.prepare(t, tour)
				key := uuid.NewString()
				body, contentType := refuse(t, prepared)
				sending := prepared.sendingUnder(t, key, body, contentType)
				askStrictly(sending)
				before := tour.TablesBeforeRefusal(t)
				if refused := tour.Serve(sending); refused.Code != http.StatusBadRequest {
					t.Fatalf("the first body answered %d %s, want 400", refused.Code, refused.Body.String())
				}
				if name == nodeOperationsWrite {
					before.HoldAfterRefusal(t, tour, testserver.TourRequest{As: prepared.as}, sending, "the refused body")
				}
				again := prepared.sendingUnder(t, key, prepared.body, prepared.contentType)
				askStrictly(again)
				response := tour.Serve(again)
				if response.Code < http.StatusMultipleChoices {
					requireReadStrictly(t, response)
					return strconv.Itoa(response.Code)
				}
				code, _ := testserver.RefusalOf(t, response)
				return strconv.Itoa(response.Code) + " " + code
			}
			undeclared := corrected(func(t *testing.T, prepared preparedWrite) ([]byte, string) {
				if isUpload(prepared.contentType) {
					return withFieldAfterTheFile(t, prepared.body, prepared.contentType)
				}
				object := jsonBody(t, prepared.body)
				object[undeclaredMember] = 1
				return encodedBody(t, object), prepared.contentType
			})
			broken := corrected(func(_ *testing.T, prepared preparedWrite) ([]byte, string) {
				return prepared.body[:len(prepared.body)-8], prepared.contentType
			})
			if undeclared != broken {
				t.Errorf("the corrected body is answered %s after a strict refusal and %s after a refusal of the decoder", undeclared, broken)
			}
			if want := map[string]string{nodeOperationsWrite: "200", issueFileWrite: "422 KEY_REUSED"}[name]; undeclared != want {
				t.Errorf("the corrected body is answered %s, want %s", undeclared, want)
			}
		})
	}
}

// A repeat gets the answer that its key keeps, also where it asks for the strict reading of a body
// that would be refused.
func TestAKeptAnswerComesBeforeTheStrictReading(t *testing.T) {
	t.Parallel()
	tour, table := undeclaredTour(t)
	write := writeNamed(t, table, nodeOperationsWrite)
	tour, prepared := write.prepare(t, tour)
	object, key := jsonBody(t, prepared.body), uuid.NewString()
	object[undeclaredMember] = 1
	body := encodedBody(t, object)
	first := tour.Serve(prepared.sendingUnder(t, key, body, prepared.contentType))
	again := prepared.sendingUnder(t, key, body, prepared.contentType)
	askStrictly(again)
	response := tour.Serve(again)
	if first.Code != http.StatusOK || response.Code != first.Code || !apitest.Replayed(response) || response.Body.String() != first.Body.String() {
		t.Fatalf("the repeat answered %d %s (replayed %v), want the kept %d %s",
			response.Code, response.Body.String(), apitest.Replayed(response), first.Code, first.Body.String())
	}
	if readStrictly(response) {
		t.Error("a kept answer says that the repeat was read strictly")
	}
}

// A body that is too large, no JSON or of a wrong type is answered as it is without the word, whether
// the decoder reads it, the route's handler does or neither: what answers a large body that a handler
// leaves unread counts the bytes that are left, so the strict reading must not read past the limit.
func TestABodyThatCannotBeReadIsAnsweredAsWithoutTheWord(t *testing.T) {
	t.Parallel()
	const daemonRemoval = "DELETE /api/v2/projects/{key}/legion/daemon"
	tour, table := undeclaredTour(t)
	for _, name := range []string{
		nodeOperationsWrite, "PUT /api/v2/settings/delivery", "PUT /api/v2/projects/{key}/legion/daemon",
		daemonRemoval, "POST /api/v2/session-moves",
	} {
		t.Run(name, func(t *testing.T) {
			write := writeNamed(t, table, name)
			_, sample := write.prepare(t, tour)
			object := jsonBody(t, sample.body)
			if len(object) == 0 {
				object["actor"] = nil
			}
			object[undeclaredMember] = 1
			whole := encodedBody(t, object)
			mistyped := map[string]any{}
			for member := range object {
				mistyped[member] = 7
			}
			for what, sent := range map[string]struct {
				body        []byte
				contentType string
			}{
				"a body that is too large":     {append(slices.Clone(whole), bytes.Repeat([]byte(" "), int(write.route.BodyLimit.Bytes))...), "application/json"},
				"a body that ends early":       {whole[:len(whole)-1], "application/json"},
				"a body with more after it":    {append(slices.Clone(whole), " {}"...), "application/json"},
				"a list":                       {[]byte(`[{"zz_undeclared":1}]`), "application/json"},
				"members of a wrong type":      {encodedBody(t, mistyped), "application/json"},
				"a body of another media type": {whole, "text/plain"},
			} {
				answers := make([]*httptest.ResponseRecorder, 2)
				for strict := range answers {
					tour, prepared := write.prepare(t, tour)
					sending := prepared.sending(t, write.route, sent.body, sent.contentType)
					if strict == 1 {
						askStrictly(sending)
					}
					answers[strict] = tour.Serve(sending)
				}
				without, with := answers[0], answers[1]
				if without.Code < http.StatusBadRequest && name != daemonRemoval {
					t.Errorf("%s is answered %d without the word, so it shows nothing of a refusal", what, without.Code)
				}
				if with.Code != without.Code || with.Body.String() != without.Body.String() || readStrictly(with) {
					t.Errorf("%s: answered %d %q %q with the word, want %d %q and no word as without it", what,
						with.Code, with.Body.String(), with.Header().Values("Preference-Applied"), without.Code, without.Body.String())
				}
			}
		})
	}
}

// A second address of a row reads a body as the row's public one does.
func TestASecondAddressReadsABodyStrictly(t *testing.T) {
	t.Parallel()
	tour, table := undeclaredTour(t)
	sent := 0
	for _, route := range table {
		if !route.ReadsStrictly() || !route.AtSecondAddress() {
			continue
		}
		method, pattern := route.KeyedAddress()
		for _, step := range testserver.TourSteps() {
			if step.Route() != method+" "+pattern {
				continue
			}
			sent++
			t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
				tour, request := step.SetupMethod(t, tour)
				body := jsonBody(t, encodedBody(t, request.Body))
				body[undeclaredMember] = 1
				request.Body = body
				sending := tour.Request(t, route, request, "")
				askStrictly(sending)
				requireUndeclaredRefused(t, tour.Serve(sending), []string{undeclaredMember})
			})
			break
		}
	}
	if sent == 0 {
		t.Fatal("no step of the tour sends a write that has a second address, so this test shows nothing")
	}
}

// At a route with cases the member that chooses the case, the one that names the target and a null
// member of another case are declared, and the strict reading names the member that no case declares.
func TestAStrictWriteAtARouteWithCasesNamesWhatNoCaseDeclares(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	post := func(members string) *httptest.ResponseRecorder {
		sending := httptest.NewRequest(http.MethodPost, "/api/v2/results", strings.NewReader(rig.check(members)))
		sending.Header.Set("Content-Type", "application/json")
		askStrictly(sending)
		return rig.Serve(apitest.WithPerson(sending, apitest.BrokerTestPerson))
	}
	requireUndeclaredRefused(t, post(`,"carried_from":null,"colour":"red"`), []string{"colour"})
	if written := rig.written(t); written != "0 results, 0 events" {
		t.Errorf("after the refusal the store holds %s", written)
	}
	answer := post(`,"carried_from":null`)
	if answer.Code != http.StatusCreated {
		t.Fatalf("with declared members alone: answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	requireReadStrictly(t, answer)
}

type undeclaredLeaf struct {
	Name  string          `json:"name"`
	Free  json.RawMessage `json:"free"`
	Any   any             `json:"any"`
	Bytes []byte          `json:"bytes"`
}

type undeclaredBase struct {
	Base string `json:"base"`
}

type undeclaredTree struct {
	undeclaredBase
	Leaf    undeclaredLeaf            `json:"leaf"`
	Pointer *undeclaredLeaf           `json:"pointer"`
	List    []undeclaredLeaf          `json:"list"`
	Map     map[string]undeclaredLeaf `json:"map"`
	hidden  string
}

// The strict reading names a member by its path at each depth, in the order of the body and once, and
// takes a name in another case as the decoder does. It names none under a value of free JSON.
func TestTheStrictReadingNamesEachMemberByItsPath(t *testing.T) {
	t.Parallel()
	typ := undeclaredTree{hidden: ""}
	for sent, want := range map[string][]string{
		`{"base":"b","leaf":{"name":"n"},"pointer":null,"list":null,"map":null}`: nil,
		`{"BASE":"b","Leaf":{"NAME":"n"}}`:                                       nil,
		`{"b":1,"a":2,"b":3}`:                                                    {"b", "a"},
		`{"hidden":"h","undeclaredBase":{}}`:                                     {"hidden", "undeclaredBase"},
		`{"leaf":{"nam":"n"},"pointer":{"x":{"y":1}}}`:                           {"leaf.nam", "pointer.x"},
		`{"list":[{},{"name":"n"},{"titel":"t"}]}`:                               {"list[2].titel"},
		`{"map":{"one":{"x":1},"two":{"name":"n"}}}`:                             {"map.one.x"},
		`{"leaf":{"free":{"x":1},"any":{"x":[{"y":1}]},"bytes":"eA=="}}`:         nil,
		`null`: nil,
		``:     nil,
	} {
		if got := api.UndeclaredMembersForTest(typ, []byte(sent)); !slices.Equal(got, want) {
			t.Errorf("%s: named %q, want %q", sent, got, want)
		}
	}
}

// A type that decodes itself may take members that its fields do not show, so each that a body of
// /api/v2 holds is listed here with whether the strict reading names an undeclared member of it. An
// item of inbox.MarkItemV2 says by its kind which members it has, so none is named where it has no kind.
func TestEachBodyTypeThatDecodesItselfIsReadAsListed(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"core.fenceEpoch": false, "inbox.MarkItemV2": false, "issues.parentApprovalLink": false, "issues.parentApprovalLinks": false,
		"issues.parentApprovalVersion": false, "issues.putNewIssueSettingsInput": true, "model.EditAttributes": false,
	}
	got, seen := map[string]bool{}, map[reflect.Type]bool{}
	var walk func(typ reflect.Type)
	walk = func(typ reflect.Type) {
		if typ == nil || seen[typ] {
			return
		}
		seen[typ] = true
		decodes := typ.Kind() != reflect.Pointer && typ != reflect.TypeFor[json.RawMessage]() && typ != reflect.TypeFor[time.Time]()
		if decodes && (reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]())) {
			got[typ.String()] = len(api.UndeclaredMembersForTest(reflect.New(typ).Elem().Interface(), []byte(`{"zz_undeclared":null}`))) > 0
		}
		switch typ.Kind() {
		case reflect.Struct:
			for _, field := range reflect.VisibleFields(typ) {
				if field.IsExported() && field.Tag.Get("json") != "-" {
					walk(field.Type)
				}
			}
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			walk(typ.Elem())
		}
	}
	for _, route := range apptest.ReadOnlyTable() {
		if !route.ReadsStrictly() {
			continue
		}
		walk(reflect.TypeOf(route.Body.Type))
		for _, arm := range route.Body.Arms {
			walk(arm)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the types that decode themselves are read as %v, want %v: give each new one its place here", got, want)
	}
}
