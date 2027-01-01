package wirecheck_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/wirecheck"
)

var fixtureOwners = wirecheck.Owners{Packages: []string{"fixture/wire"}}

const wireSource = `package wire

type Body struct {
	Message string ` + "`json:\"message\"`" + `
	Payload string ` + "`json:\"payload\"`" + `
	Detail  *string ` + "`json:\"detail\"`" + `
}

type Row struct {
	SessionID string ` + "`json:\"session_id\"`" + `
}

type Failure struct {
	Error string ` + "`json:\"error\"`" + `
}
`

const otherSource = `package other

type Row struct {
	SessionID string ` + "`json:\"session_id\"`" + `
}
`

func fixtureModule(t testing.TB, client string) string {
	t.Helper()
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod":             "module fixture\n\ngo 1.27\n",
		"wire/wire.go":       wireSource,
		"other/other.go":     otherSource,
		"fixture/fixture.go": client,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func check(t *testing.T, client string, transport ...string) []wirecheck.Finding {
	t.Helper()
	return wirecheck.Check(t, wirecheck.Config{Dir: fixtureModule(t, client), Packages: []string{"./fixture"}, Owners: fixtureOwners, Transport: transport})
}

type failures struct {
	testing.TB
	messages []string
}

func (f *failures) Helper() {}

func (f *failures) Fatalf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

func (f *failures) Errorf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

func (f *failures) Fatal(args ...any) { f.messages = append(f.messages, fmt.Sprint(args...)) }

func (f *failures) Error(args ...any) { f.messages = append(f.messages, fmt.Sprint(args...)) }

func want(t *testing.T, findings []wirecheck.Finding, call string, types ...string) {
	t.Helper()
	if len(findings) != len(types) {
		t.Fatalf("findings = %v, want %d naming %v", findings, len(types), types)
	}
	for i, finding := range findings {
		if finding.Type != types[i] || finding.Call != call {
			t.Errorf("finding %d = %+v, want type %q passed to %q", i, finding, types[i], call)
		}
		if !strings.HasSuffix(finding.Pos.Filename, filepath.Join("fixture", "fixture.go")) || finding.Pos.Line == 0 {
			t.Errorf("finding %d is at %v, want a line of fixture/fixture.go", i, finding.Pos)
		}
	}
}

const sendFixture = `package fixture

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"fixture/wire"
)

type sendBody struct {
	Message string ` + "`json:\"message\"`" + `
}

func Send(ctx context.Context, url string) error {
	body, err := json.Marshal(sendBody{Message: "hello"})
	if err != nil {
		return err
	}
	return post(ctx, url, body)
}

func SendWire(ctx context.Context, url string) error {
	body, err := json.Marshal(wire.Body{Message: "hello"})
	if err != nil {
		return err
	}
	return post(ctx, url, body)
}

func post(ctx context.Context, url string, body []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
`

func TestCheckFindsACopiedBody(t *testing.T) {
	want(t, check(t, sendFixture, "fixture/fixture.post"), "encoding/json.Marshal", "fixture.sendBody")
}

func TestCheckFindsAnAnonymousStruct(t *testing.T) {
	source := strings.Replace(sendFixture, `json.Marshal(sendBody{Message: "hello"})`,
		"json.Marshal(struct {\n\t\tMessage string `json:\"message\"`\n\t}{Message: \"hello\"})", 1)
	findings := check(t, source, "fixture/fixture.post")
	if len(findings) != 1 || !strings.HasPrefix(findings[0].Type, "struct{Message string") {
		t.Fatalf("findings = %v, want one naming the anonymous struct", findings)
	}
}

func TestCheckFindsAMap(t *testing.T) {
	source := strings.Replace(sendFixture, `json.Marshal(sendBody{Message: "hello"})`,
		`json.Marshal(map[string]string{"message": "hello"})`, 1)
	want(t, check(t, source, "fixture/fixture.post"), "encoding/json.Marshal", "map[string]string")
}

func TestCheckIgnoresAPayloadString(t *testing.T) {
	source := strings.Replace(sendFixture, `body, err := json.Marshal(sendBody{Message: "hello"})`,
		`payload, err := json.Marshal(sendBody{Message: "hello"})
	if err != nil {
		return err
	}
	body, err := json.Marshal(wire.Body{Message: "hello", Payload: string(payload)})`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none for a payload carried as a string", findings)
	}

	sentWhole := strings.Replace(source, `return post(ctx, url, body)
}

func SendWire`, `return post(ctx, url, append(body, payload...))
}

func SendWire`, 1)
	want(t, check(t, sentWhole, "fixture/fixture.post"), "encoding/json.Marshal", "fixture.sendBody")
}

func TestCheckFindsAMarshalIndentBody(t *testing.T) {
	source := strings.Replace(sendFixture, `json.Marshal(sendBody{Message: "hello"})`,
		`json.MarshalIndent(sendBody{Message: "hello"}, "", "  ")`, 1)
	want(t, check(t, source, "fixture/fixture.post"), "encoding/json.MarshalIndent", "fixture.sendBody")
}

func TestCheckFindsABodySentAsAString(t *testing.T) {
	source := strings.Replace(sendFixture, `return post(ctx, url, body)
}

func SendWire`, `return post(ctx, url, []byte(string(body)))
}

func SendWire`, 1)
	want(t, check(t, source, "fixture/fixture.post"), "encoding/json.Marshal", "fixture.sendBody")
}

func TestCheckIgnoresAPayloadCarriedThroughAVariable(t *testing.T) {
	source := strings.Replace(sendFixture, `body, err := json.Marshal(sendBody{Message: "hello"})`,
		`payload, err := json.Marshal(sendBody{Message: "hello"})
	if err != nil {
		return err
	}
	text := string(payload)
	detail := string(payload)
	outer := wire.Body{Message: text}
	outer.Payload = string(payload)
	outer.Detail = &detail
	body, err := json.Marshal(outer)`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none for a payload carried through a variable", findings)
	}
}

func TestCheckIgnoresAPayloadAssignedToADeclaredVariable(t *testing.T) {
	source := strings.Replace(sendFixture, `body, err := json.Marshal(sendBody{Message: "hello"})`,
		`var payload []byte
	var err error
	payload, err = json.Marshal(sendBody{Message: "hello"})
	if err != nil {
		return err
	}
	var text string
	text = string(payload)
	body, err := json.Marshal(wire.Body{Message: "hello", Payload: text})`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none for a payload assigned to a declared variable", findings)
	}
}

func TestCheckIgnoresAPayloadHeldByOneOfSeveralVariables(t *testing.T) {
	source := strings.Replace(sendFixture, `body, err := json.Marshal(sendBody{Message: "hello"})`,
		`payload, err := json.Marshal(sendBody{Message: "hello"})
	if err != nil {
		return err
	}
	text, count := string(payload), 1
	var detail, other = string(payload), 2
	body, err := json.Marshal(wire.Body{Message: text, Payload: detail})
	_ = count + other`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none for a payload held by one of several variables", findings)
	}
}

func TestCheckIgnoresAMarshalIndentPayload(t *testing.T) {
	source := strings.Replace(sendFixture, `body, err := json.Marshal(sendBody{Message: "hello"})`,
		`payload, err := json.MarshalIndent(sendBody{Message: "hello"}, "", "  ")
	if err != nil {
		return err
	}
	body, err := json.Marshal(wire.Body{Message: "hello", Payload: string(payload)})`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none for a MarshalIndent payload", findings)
	}
}

func TestCheckFindsABodySentThroughAValueOfItsOwn(t *testing.T) {
	for name, carrier := range map[string]string{
		"a map": `held := map[string]string{"body": string(body)}
	return post(ctx, url, []byte(held["body"]))`,
		"a struct of its own": `held := request{body: string(body)}
	return post(ctx, url, []byte(held.body))`,
		"an anonymous struct": `var held struct{ body string }
	held.body = string(body)
	return post(ctx, url, []byte(held.body))`,
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(sendFixture, `return post(ctx, url, body)
}

func SendWire`, carrier+`
}

type request struct{ body string }

func SendWire`, 1)
			want(t, check(t, source, "fixture/fixture.post"), "encoding/json.Marshal", "fixture.sendBody")
		})
	}
}

func TestCheckTakesAStringInAWireFieldAsAPayloadWhateverFollows(t *testing.T) {
	source := strings.Replace(sendFixture, `return post(ctx, url, body)
}

func SendWire`, `held := wire.Body{Payload: string(body)}
	return post(ctx, url, []byte(held.Payload))
}

func SendWire`, 1)
	if findings := check(t, source, "fixture/fixture.post"); len(findings) != 0 {
		t.Fatalf("findings = %v, want none: a string in a wire type's field is a payload, whatever is done with the field after", findings)
	}
}

const answerFixture = `package fixture

import (
	"context"
	"encoding/json"
	"net/http"

	"fixture/wire"
)

type Client struct{ base string }

type row struct {
	SessionID string ` + "`json:\"session_id\"`" + `
}

func (c *Client) get(ctx context.Context, route string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+route, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(request)
}

func (c *Client) Rows(ctx context.Context) ([]row, error) {
	response, err := c.get(ctx, "/rows")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, refusal(response)
	}
	var rows []row
	err = json.NewDecoder(response.Body).Decode(&rows)
	return rows, err
}

func (c *Client) WireRows(ctx context.Context) ([]wire.Row, error) {
	response, err := c.get(ctx, "/rows")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var rows []wire.Row
	err = json.NewDecoder(response.Body).Decode(&rows)
	return rows, err
}

func refusal(response *http.Response) error {
	var body struct {
		Error string ` + "`json:\"error\"`" + `
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return err
	}
	var failure wire.Failure
	_ = json.NewDecoder(response.Body).Decode(&failure)
	return nil
}

// Format marshals a row for a log line. It makes no call and reads no answer, so its marshal is
// none of the check's business.
func Format(r row) string {
	text, _ := json.Marshal(r)
	return string(text) + "."
}
`

func TestCheckFindsACopiedAnswer(t *testing.T) {
	findings := check(t, answerFixture)
	if len(findings) != 2 {
		t.Fatalf("findings = %v, want the copied row and the anonymous error body", findings)
	}
	if findings[0].Type != "fixture.row" || findings[0].Call != "(*encoding/json.Decoder).Decode" {
		t.Errorf("finding 0 = %+v, want fixture.row passed to (*encoding/json.Decoder).Decode", findings[0])
	}
	if !strings.HasPrefix(findings[1].Type, "struct{Error string") {
		t.Errorf("finding 1 = %+v, want the anonymous error body", findings[1])
	}
}

const bodyReaderFixture = `package fixture

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"fixture/wire"
)

type refusal struct {
	Error string ` + "`json:\"error\"`" + `
}

func Send(ctx context.Context, url string, body []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	return readRefusal(answer)
}

// readRefusal decodes the answer bytes a party call hands it.
func readRefusal(answer []byte) error {
	var body refusal
	if err := json.Unmarshal(answer, &body); err != nil {
		return err
	}
	var failure wire.Failure
	return json.NewDecoder(bytes.NewReader(answer)).Decode(&failure)
}

// parseConfig decodes bytes nothing of the other party's handed it.
func parseConfig(data []byte) (refusal, error) {
	var config refusal
	err := json.Unmarshal(data, &config)
	return config, err
}

func Load(path string) (refusal, error) {
	return parseConfig([]byte(path))
}
`

func TestCheckReadsABodyAPartyCallHandsAHelper(t *testing.T) {
	want(t, check(t, bodyReaderFixture), "encoding/json.Unmarshal", "fixture.refusal")
}

const noPartyFixture = `package fixture

import "encoding/json"

type row struct{ ID string }

func Format(r row) string {
	text, _ := json.Marshal(r)
	return string(text) + "."
}
`

func TestCheckWithNoTransportIsUnknown(t *testing.T) {
	recorded := &failures{TB: t}
	findings := wirecheck.Check(recorded, wirecheck.Config{Dir: fixtureModule(t, noPartyFixture), Packages: []string{"./fixture"}, Owners: fixtureOwners})
	if len(findings) != 0 {
		t.Errorf("findings = %v, want none from a check that failed", findings)
	}
	if len(recorded.messages) == 0 || !strings.Contains(strings.Join(recorded.messages, "\n"), "UNKNOWN") ||
		!strings.Contains(strings.Join(recorded.messages, "\n"), "fixture/fixture") {
		t.Fatalf("Check failed with %q, want UNKNOWN naming fixture/fixture", recorded.messages)
	}
}

func TestCheckRefusesATransportThatNamesNoFunction(t *testing.T) {
	recorded := &failures{TB: t}
	wirecheck.Check(recorded, wirecheck.Config{Dir: fixtureModule(t, sendFixture), Packages: []string{"./fixture"}, Owners: fixtureOwners, Transport: []string{"fixture/fixture.psot"}})
	if !strings.Contains(strings.Join(recorded.messages, "\n"), "fixture/fixture.psot") {
		t.Fatalf("Check failed with %q, want a failure naming the transport fixture/fixture.psot", recorded.messages)
	}
}

const helperFixture = `package fixture

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"fixture/wire"
)

type B struct{ client *http.Client }

type reply struct {
	Lease string ` + "`json:\"lease\"`" + `
}

func (b *B) do(req *http.Request, out any) error {
	response, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (b *B) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://cipher"+path, nil)
	if err != nil {
		return err
	}
	return b.do(req, out)
}

func (b *B) Lease(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://cipher/lease", nil)
	if err != nil {
		return "", err
	}
	var out reply
	if err := b.do(req, &out); err != nil {
		return "", err
	}
	return out.Lease, nil
}

func (b *B) WireRow(ctx context.Context) (wire.Row, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://cipher/row", nil)
	if err != nil {
		return wire.Row{}, err
	}
	var out wire.Row
	err = b.do(req, &out)
	return out, err
}
`

func TestCheckFollowsAnyThroughATransportHelper(t *testing.T) {
	want(t, check(t, helperFixture), "(*fixture/fixture.B).do", "fixture.reply")
}

func TestCheckFollowsNestedHelpers(t *testing.T) {
	source := helperFixture + `
func (b *B) Nested(ctx context.Context) (string, error) {
	var out reply
	err := b.get(ctx, "/nested", &out)
	return out.Lease, err
}
`
	findings := check(t, source)
	if len(findings) != 2 {
		t.Fatalf("findings = %v, want the direct call's and the nested helper's", findings)
	}
	if findings[1].Type != "fixture.reply" || findings[1].Call != "(*fixture/fixture.B).get" {
		t.Errorf("finding 1 = %+v, want fixture.reply passed to (*fixture/fixture.B).get", findings[1])
	}
}

func TestCheckFindsAnUntypedArgument(t *testing.T) {
	source := strings.Replace(helperFixture, `	var out wire.Row
	err = b.do(req, &out)`, `	var out wire.Row
	var v any = &out
	err = b.do(req, v)`, 1)
	findings := check(t, source)
	if len(findings) != 2 || findings[1].Type != "UNTYPED" {
		t.Fatalf("findings = %v, want the copied reply and then UNTYPED", findings)
	}
}

const routeFixture = `package fixture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"fixture/other"
	"fixture/wire"
)

var _ = other.Row{}

type Client struct {
	base string
	http *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var failure wire.Failure
		_ = json.Unmarshal(data, &failure)
		return errors.New(failure.Error)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *Client) Send(ctx context.Context, id string) (wire.Row, error) {
	body, err := json.Marshal(wire.Body{Message: "hello"})
	if err != nil {
		return wire.Row{}, err
	}
	var row wire.Row
	if err := c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, &row); err != nil {
		return wire.Row{}, errors.New("POST /v1/things/(the id, not printed)/send: " + err.Error())
	}
	return row, nil
}

func (c *Client) Drop(ctx context.Context, id string) error {
	if err := c.do(ctx, http.MethodDelete, c.base+"/v1/things/"+id, nil, nil); err != nil {
		return errors.New("see https://docs.example/api/v1/things/drop: " + err.Error())
	}
	return nil
}
`

func routeOwners() wirecheck.Owners {
	return wirecheck.Owners{
		Packages: []string{"fixture/wire", "fixture/other"},
		Routes: []wirecheck.Route{
			{Method: "POST", Path: "/v1/things/{id}/send", Bodies: []string{"fixture/wire.Body", "fixture/wire.Row"}},
			{Method: "DELETE", Path: "/v1/things/{id}"},
		},
		Unrouted: []string{"fixture/wire.Failure"},
	}
}

func checkRoutes(t testing.TB, client string, owners wirecheck.Owners, overlay map[string][]byte) []wirecheck.Finding {
	t.Helper()
	dir := fixtureModule(t, client)
	return wirecheck.Check(t, wirecheck.Config{Dir: dir, Packages: []string{"./fixture"}, Owners: owners,
		Transport: []string{"(*fixture/fixture.Client).do"}, Overlay: overlay})
}

func mutate(t *testing.T, source, from, to string) string {
	t.Helper()
	if !strings.Contains(source, from) {
		t.Fatalf("the fixture holds no %q to change", from)
	}
	return strings.Replace(source, from, to, 1)
}

func TestRoutesPassTheBodiesTheyDeclare(t *testing.T) {
	if findings := checkRoutes(t, routeFixture, routeOwners(), nil); len(findings) != 0 {
		t.Fatalf("findings = %v, want none: each route passes a type it declares, and the error envelope is unrouted", findings)
	}
}

func TestRoutesFindAnOwnerTypeAnotherRouteDeclares(t *testing.T) {
	source := mutate(t, routeFixture, `	var row wire.Row
	if err := c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, &row); err != nil {`, `	var row wire.Row
	var failure wire.Failure
	if err := c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, &failure); err != nil {`)
	source = mutate(t, source, "\treturn row, nil\n}\n\nfunc (c *Client) Drop", "\t_ = row\n\treturn wire.Row{}, nil\n}\n\nfunc (c *Client) Drop")
	owners := routeOwners()
	owners.Routes[0].Bodies = []string{"fixture/wire.Body", "fixture/wire.Row"}
	recorded := &failures{TB: t}
	findings := checkRoutes(recorded, source, owners, nil)
	if len(findings) != 0 || !strings.Contains(strings.Join(recorded.messages, "\n"), "passes fixture/wire.Row on POST /v1/things/{id}/send") {
		t.Fatalf("findings %v, failures %q; want UNKNOWN: the route's declared answer is passed nowhere", findings, recorded.messages)
	}
	owners.Routes[0].Bodies = []string{"fixture/wire.Body"}
	findings = checkRoutes(t, source, owners, nil)
	if len(findings) != 1 || findings[0].Type != "fixture/wire.Failure" || findings[0].Route != "POST /v1/things/{id}/send" {
		t.Fatalf("findings = %v, want fixture/wire.Failure, which POST /v1/things/{id}/send does not declare", findings)
	}
}

func TestRoutesFindAnEqualTypeOfAnotherOwnerPackage(t *testing.T) {
	source := mutate(t, routeFixture, `	var row wire.Row
	if err := c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, &row); err != nil {`, `	var copied other.Row
	if err := c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, &copied); err != nil {`)
	source = mutate(t, source, "\treturn row, nil\n}", "\treturn wire.Row(copied), nil\n}")
	owners := routeOwners()
	owners.Routes[0].Bodies = []string{"fixture/wire.Body"}
	findings := checkRoutes(t, source, owners, nil)
	if len(findings) != 1 || findings[0].Type != "fixture/other.Row" || findings[0].Route != "POST /v1/things/{id}/send" {
		t.Fatalf("findings = %v, want fixture/other.Row: its fields equal wire.Row's, and its owner is not the route's", findings)
	}
}

func TestRoutesFindACopyThroughTheOverlay(t *testing.T) {
	copied := routeFixture + `
func (c *Client) SendAgain(ctx context.Context, id string) error {
	var row rowCopy
	return c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", nil, &row)
}

type rowCopy struct {
	SessionID string ` + "`json:\"session_id\"`" + `
}
`
	findings := checkRoutes(t, routeFixture, routeOwners(), map[string][]byte{"fixture/fixture.go": []byte(copied)})
	if len(findings) != 1 || findings[0].Type != "fixture.rowCopy" {
		t.Fatalf("findings = %v, want the overlay's fixture.rowCopy, a copy of wire.Row", findings)
	}
}

func TestRoutesFindAnUnroutedTypeOnARoute(t *testing.T) {
	source := mutate(t, routeFixture, `		var failure wire.Failure
		_ = json.Unmarshal(data, &failure)
		return errors.New(failure.Error)`, `		var failure wire.Row
		_ = json.Unmarshal(data, &failure)
		return errors.New(failure.SessionID)`)
	owners := routeOwners()
	owners.Unrouted = nil
	findings := checkRoutes(t, source, owners, nil)
	if len(findings) != 1 || findings[0].Type != "fixture/wire.Row" || findings[0].Route != "a call that names no route" {
		t.Fatalf("findings = %v, want fixture/wire.Row where the transport names no route", findings)
	}
}

func TestRoutesFindAnUndeclaredRoute(t *testing.T) {
	source := routeFixture + `
func (c *Client) Peek(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodGet, "/v1/things/"+id, nil, nil)
}
`
	findings := checkRoutes(t, source, routeOwners(), nil)
	if len(findings) != 1 || findings[0].Type != wirecheck.Undeclared || findings[0].Route != "GET /v1/things/{}" {
		t.Fatalf("findings = %v, want GET /v1/things/{} undeclared: only DELETE is declared on that path", findings)
	}
}

const senderFixture = `
func (c *Client) Post(ctx context.Context, id string, in any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/v1/things/"+id+"/send", body, nil)
}

func Hello(ctx context.Context, c *Client) error {
	return c.Post(ctx, "thing", wire.Body{Message: "hi"})
}
`

func TestRoutesJudgeACallersBodyByTheRouteOfTheFunctionThatSendsIt(t *testing.T) {
	if findings := checkRoutes(t, routeFixture+senderFixture, routeOwners(), nil); len(findings) != 0 {
		t.Fatalf("findings = %v, want none: Hello names no route, and Post sends its wire.Body on POST /v1/things/{id}/send, which declares it", findings)
	}
	source := mutate(t, routeFixture+senderFixture, `wire.Body{Message: "hi"}`, `wire.Failure{Error: "hi"}`)
	findings := checkRoutes(t, source, routeOwners(), nil)
	if len(findings) != 1 || findings[0].Type != "fixture/wire.Failure" || findings[0].Route != "POST /v1/things/{id}/send" {
		t.Fatalf("findings = %v, want fixture/wire.Failure on POST /v1/things/{id}/send, the route of Post, which sends it", findings)
	}
}

func TestRoutesNamedByNoFunctionAreUnknown(t *testing.T) {
	for name, change := range map[string]func(*wirecheck.Owners){
		"a route": func(o *wirecheck.Owners) {
			o.Routes = append(o.Routes, wirecheck.Route{Method: "GET", Path: "/v1/others"})
		},
		"a body":       func(o *wirecheck.Owners) { o.Routes[1].Bodies = []string{"fixture/wire.Row"} },
		"an unrouted":  func(o *wirecheck.Owners) { o.Unrouted = append(o.Unrouted, "fixture/wire.Body") },
		"an outsider":  func(o *wirecheck.Owners) { o.Routes[1].Bodies = []string{"fixture/fixture.Client"} },
		"a repetition": func(o *wirecheck.Owners) { o.Routes = append(o.Routes, o.Routes[1]) },
	} {
		t.Run(name, func(t *testing.T) {
			owners := routeOwners()
			change(&owners)
			recorded := &failures{TB: t}
			findings := checkRoutes(recorded, routeFixture, owners, nil)
			if len(findings) != 0 || len(recorded.messages) == 0 {
				t.Fatalf("findings %v, failures %q; want the check to fail and return nothing", findings, recorded.messages)
			}
		})
	}
}
