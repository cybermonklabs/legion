//go:build testhooks

// access_cases_test.go holds the 13 access cases of the row-security work to a committed ledger
// (testdata/access_cases.tsv). For each row of the ledger the test serves the request as the row's
// reader against the private project's row and against a twin that names a row nobody holds, and
// reads a verdict: hidden where the two answers are one, leaks where they differ, and, for the
// rows whose verdict is read another way - the statements a handler sends, a list that names a
// row, a count, a write that must be refused, the event log's head - what that reading says. The
// test fails when a measured verdict differs from the ledger in either direction, and when a
// control reader - alice, who owns the private project, carol, whom its access list names, or bob
// on the public project - does not get the data.
//
// Each slice of the row-security work flips its cases' rows from leaks to hidden in its own diff, so this
// ledger is the instrument that says what a slice closed and what it did not. The world is
// access_cases_world_test.go's.
package access_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

const (
	accessCaseLedger       = "../../testdata/access_cases.tsv"
	accessCaseObservations = "access-cases.tsv"
)

type accessCaseVerdict string

const (
	accessCaseLeaks    accessCaseVerdict = "leaks"
	accessCaseHidden   accessCaseVerdict = "hidden"
	accessCaseResidual accessCaseVerdict = "residual"
)

const accessCaseDefinition = `{"definitions":[{"words":"way","meaning":"The course the project takes.","links":[]}]}`

const (
	accessCaseDefinitionPost = "POST /api/v2/definitions (the private project's ask by ask_id)"
	accessCaseDefinitionList = "GET /api/v2/me/definitions"
	sessionAnswersRoute      = http.MethodGet + " /api/v1/agents/{session_id}/answers"
	sessionAnswersV2Route    = http.MethodGet + " /api/v2/agents/{session_id}/answers"
)

const accessCaseQuery = "?limit=x&offset=x&cursor=x&since=x&before=x&after=x&from=x&to=x&state=x&sort=x&include_deleted=x&ids=x&depth=x&version=x&kind=x"

type accessCaseReader struct {
	name    string
	request func(t *testing.T, world *accessCaseWorld, method, path, body, key string) *http.Request
	send    func(t *testing.T, world *accessCaseWorld, method, path, body, key string) *httptest.ResponseRecorder
}

func accessCaseBrowser(login string) accessCaseReader {
	build := func(t *testing.T, _ *accessCaseWorld, method, path, body, key string) *http.Request {
		t.Helper()
		request := apitest.RawJSONRequest(method, path, body)
		request.Header.Set("X-Dispatch-User", login)
		if key != "" && method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return request
	}
	return accessCaseReader{
		name:    login,
		request: build,
		send: func(t *testing.T, world *accessCaseWorld, method, path, body, key string) *httptest.ResponseRecorder {
			t.Helper()
			response := httptest.NewRecorder()
			world.Handler.ServeHTTP(response, build(t, world, method, path, body, key))
			return response
		},
	}
}

var (
	accessCaseBob   = accessCaseBrowser(apitest.UnlistedPerson)
	accessCaseAlice = accessCaseBrowser(apitest.BrokerTestPerson)
	accessCaseCarol = accessCaseBrowser(apitest.ListedPerson)
	accessCaseToken = accessCaseReader{
		name: "bob's read-only token",
		send: func(t *testing.T, world *accessCaseWorld, method, path, body, _ string) *httptest.ResponseRecorder {
			t.Helper()
			var sent any
			if body != "" {
				sent = json.RawMessage(body)
			}
			return world.Send(t, accessCaseReadToken, method, path, sent)
		},
	}
)

type accessCaseControl struct {
	reader  accessCaseReader
	place   func(world *accessCaseWorld) accessCasePlace
	pattern string
}

func accessCaseControls(pattern ...string) []accessCaseControl {
	own := ""
	if len(pattern) == 1 {
		own = pattern[0]
	}
	return []accessCaseControl{
		{accessCaseAlice, func(world *accessCaseWorld) accessCasePlace { return world.hidden }, own},
		{accessCaseCarol, func(world *accessCaseWorld) accessCasePlace { return world.hidden }, own},
		{accessCaseBob, func(world *accessCaseWorld) accessCasePlace { return world.shown }, own},
	}
}

type accessCaseObservation struct {
	number, request, reader string
	status                  int
	body                    string
}

type accessCaseNotes struct {
	number, request string
	seen            *[]accessCaseObservation
}

func (notes accessCaseNotes) Take(world *accessCaseWorld, what, reader string, answer *httptest.ResponseRecorder) {
	body := answer.Body.String()
	switch {
	case notes.request == sessionAnswersRoute && answer.Code == http.StatusOK:
		body = accessCaseStableAnswersCursor(body)
	case notes.request == accessCaseDefinitionPost && answer.Code == http.StatusCreated:
		body = accessCaseStableDefinitionElapsed(body, "calls", "", "elapsed_ms")
	case notes.request == accessCaseDefinitionList && answer.Code == http.StatusOK:
		body = accessCaseStableDefinitionElapsed(body, "items", "", "calls", "", "elapsed_ms")
	}
	*notes.seen = append(*notes.seen, accessCaseObservation{
		number: notes.number, request: notes.request + " [" + what + "]", reader: reader,
		status: answer.Code, body: world.markBody(body),
	})
}

type accessCaseRow struct {
	number, request, reader string
	read                    func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict
}

func (row accessCaseRow) key() string {
	return row.number + "\t" + row.request + "\t" + row.reader
}

func accessCaseKey(number, request, reader, what string) string {
	sum := sha256.Sum256([]byte(number + "\x00" + request + "\x00" + reader + "\x00" + what))
	return "access-case-" + hex.EncodeToString(sum[:12])
}

// TestTheAccessCasesReadAsTheLedgerSays measures each row of the ledger on one world and fails
// where a verdict differs from the committed one in either direction, where the ledger names a
// row the table does not measure, or where the table measures a row the ledger does not name. It
// writes the observation table to its undeclared outputs.
func TestTheAccessCasesReadAsTheLedgerSays(t *testing.T) {
	t.Parallel()
	world := newAccessCaseWorld(t)
	seen := []accessCaseObservation{}
	measured := map[string]accessCaseVerdict{}
	order := []string{}
	for _, row := range accessCaseRows() {
		if _, twice := measured[row.key()]; twice {
			t.Fatalf("the table measures %q twice", strings.ReplaceAll(row.key(), "\t", " / "))
		}
		notes := accessCaseNotes{number: row.number, request: row.request, seen: &seen}
		measured[row.key()] = row.read(t, world, notes)
		order = append(order, row.key())
	}
	accessCaseWriteObservations(t, seen)
	ledger := accessCaseReadLedger(t)
	for _, key := range order {
		recorded, named := ledger[key]
		switch {
		case !named:
			t.Errorf("%s: the ledger names no such row; it reads %s", strings.ReplaceAll(key, "\t", " / "), measured[key])
		case recorded != measured[key]:
			t.Errorf("%s: the ledger says %s and it reads %s", strings.ReplaceAll(key, "\t", " / "), recorded, measured[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(ledger)) {
		if _, taken := measured[key]; !taken {
			t.Errorf("%s: the ledger names a row this test does not measure", strings.ReplaceAll(key, "\t", " / "))
		}
	}
	t.Logf("the %d rows of the access-case ledger, as measured:\n%s", len(order), accessCaseLedgerText(order, measured))
}

func accessCaseLedgerText(order []string, measured map[string]accessCaseVerdict) string {
	text := strings.Join(accessCaseLedgerColumns, "\t") + "\n"
	for _, key := range order {
		text += key + "\t" + string(measured[key]) + "\t" + accessCaseSlices[key] + "\n"
	}
	return text
}

var accessCaseLedgerColumns = []string{"case", "request", "reader", "verdict", "slice"}

var accessCaseSlices = map[string]string{}

func accessCaseReadLedger(t *testing.T) map[string]accessCaseVerdict {
	t.Helper()
	text, err := os.ReadFile(accessCaseLedger)
	if err != nil {
		t.Fatalf("read the access-case ledger: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(text), "\n"), "\n")
	if len(lines) == 0 || lines[0] != strings.Join(accessCaseLedgerColumns, "\t") {
		t.Fatalf("the access-case ledger's first line is %q, want the columns %q", lines[0], strings.Join(accessCaseLedgerColumns, "\t"))
	}
	ledger := map[string]accessCaseVerdict{}
	for number, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != len(accessCaseLedgerColumns) {
			t.Fatalf("line %d of the access-case ledger holds %d columns, want %d: %q", number+2, len(fields), len(accessCaseLedgerColumns), line)
		}
		verdict := accessCaseVerdict(fields[3])
		if verdict != accessCaseLeaks && verdict != accessCaseHidden && verdict != accessCaseResidual {
			t.Fatalf("line %d of the access-case ledger reads the verdict %q", number+2, fields[3])
		}
		key := fields[0] + "\t" + fields[1] + "\t" + fields[2]
		if _, twice := ledger[key]; twice {
			t.Fatalf("line %d of the access-case ledger names a row it already names: %q", number+2, line)
		}
		ledger[key], accessCaseSlices[key] = verdict, fields[4]
	}
	return ledger
}

func accessCaseWriteObservations(t *testing.T, seen []accessCaseObservation) {
	t.Helper()
	text := "case\trequest\treader\tstatus\tbody_sha256\n"
	for _, row := range seen {
		text += fmt.Sprintf("%s\t%s\t%s\t%d\t%s\n", row.number, row.request, row.reader, row.status, row.body)
	}
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Logf("no TEST_UNDECLARED_OUTPUTS_DIR: the %d observations of the access cases are not written", len(seen))
		return
	}
	if err := os.WriteFile(filepath.Join(outputs, accessCaseObservations), []byte(text), 0o644); err != nil {
		t.Fatalf("write %s: %v", accessCaseObservations, err)
	}
	t.Logf("wrote %d observations of the access cases to %s", len(seen), accessCaseObservations)
}

var (
	accessCaseFieldTime = regexp.MustCompile(`"([A-Za-z_]+)":"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})"`)
	accessCaseAge       = regexp.MustCompile(`"age_seconds":-?[0-9]+`)
	accessCaseUUID      = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	accessCaseDigest    = regexp.MustCompile(`[0-9a-f]{32,}`)
)

func (world *accessCaseWorld) bodyMark(answer *httptest.ResponseRecorder) string {
	return world.markBody(answer.Body.String())
}

func (world *accessCaseWorld) markBody(body string) string {
	sum := sha256.Sum256([]byte(world.stable(body)))
	return hex.EncodeToString(sum[:])
}

func accessCaseStableAnswersCursor(body string) string {
	if !json.Valid([]byte(body)) {
		return body
	}
	dec := json.NewDecoder(strings.NewReader(body))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return body
	}
	var cursor string
	var start, end int
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return body
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return body
		}
		if key != "cursor" {
			continue
		}
		if end != 0 || json.Unmarshal(value, &cursor) != nil {
			return body
		}
		end = int(dec.InputOffset())
		start = end - len(value)
	}
	position, err := sessionanswers.ParseCursor(cursor)
	if err != nil {
		return body
	}
	snapshotTime := time.UnixMicro(1)
	if !position.CreatedAt.IsZero() {
		position.CreatedAt = snapshotTime
	}
	if !position.Unsettled.IsZero() {
		position.Unsettled = snapshotTime
	}
	return body[:start] + strconv.Quote(position.Cursor()) + body[end:]
}

func accessCaseStableDefinitionElapsed(body string, path ...string) string {
	if !json.Valid([]byte(body)) {
		return body
	}
	start, end := 0, len(body)
	for _, field := range path {
		lo, hi := accessCaseJSONSpan(body[start:end], field)
		if hi == 0 {
			return body
		}
		end = start + hi
		start += lo
	}
	raw := body[start:end]
	elapsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || elapsed < 0 {
		return body
	}
	if raw[0] == '-' {
		mantissa := raw
		if e := strings.IndexAny(raw, "eE"); e >= 0 {
			mantissa = raw[:e]
		}
		if strings.ContainsAny(mantissa, "123456789") {
			return body
		}
	}
	return body[:start] + "0" + body[end:]
}

func accessCaseJSONSpan(body, field string) (int, int) {
	dec := json.NewDecoder(strings.NewReader(body))
	open, err := dec.Token()
	if err != nil {
		return 0, 0
	}
	var value json.RawMessage
	if field == "" {
		if open != json.Delim('[') || !dec.More() || dec.Decode(&value) != nil {
			return 0, 0
		}
		end := int(dec.InputOffset())
		return end - len(value), end
	}
	if open != json.Delim('{') {
		return 0, 0
	}
	var start, end int
	for dec.More() {
		key, err := dec.Token()
		if err != nil || dec.Decode(&value) != nil {
			return 0, 0
		}
		if key == field {
			if end != 0 {
				return 0, 0
			}
			end = int(dec.InputOffset())
			start = end - len(value)
		}
	}
	return start, end
}

func (world *accessCaseWorld) stable(text string) string {
	named := text
	if world.identities != nil {
		named = world.identities.Replace(named)
	}
	named = accessCaseFieldTime.ReplaceAllString(named, `"$1":"<time>"`)
	named = accessCaseAge.ReplaceAllString(named, `"age_seconds":0`)
	named = accessCaseOrdinals(accessCaseUUID, "new", named)
	return accessCaseOrdinals(accessCaseDigest, "hash", named)
}

func accessCaseOrdinals(pattern *regexp.Regexp, kind, text string) string {
	seen := map[string]string{}
	return pattern.ReplaceAllStringFunc(text, func(value string) string {
		if name, held := seen[value]; held {
			return name
		}
		seen[value] = fmt.Sprintf("<%s-%d>", kind, len(seen)+1)
		return seen[value]
	})
}

func accessCaseTwin(number, request, reader string, who accessCaseReader, method, pattern, body string, controls ...accessCaseControl) accessCaseRow {
	return accessCaseTwinWatched(number, request, reader, who, method, pattern, body, nil, controls...)
}

func accessCaseTwinWatched(number, request, reader string, who accessCaseReader, method, pattern, body string,
	watch func(t *testing.T, world *accessCaseWorld) int64, controls ...accessCaseControl,
) accessCaseRow {
	if len(controls) == 0 {
		controls = accessCaseControls()
	}
	return accessCaseRow{number: number, request: request, reader: reader,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			key := func(what string) string { return accessCaseKey(number, request, reader, what) }
			twin := who.send(t, world, method, world.absent.Fill(pattern), world.absent.Fill(body), key("twin"))
			notes.Take(world, "the twin", reader, twin)
			before := int64(0)
			if watch != nil {
				before = watch(t, world)
			}
			own := world.placeOf(world.hidden, reader)
			hidden := who.send(t, world, method, own.Fill(pattern), own.Fill(body), key("hidden"))
			notes.Take(world, "the private project's row", reader, hidden)
			wrote := false
			if watch != nil {
				wrote = watch(t, world) != before
			}
			for _, control := range controls {
				place := world.placeOf(control.place(world), control.reader.name)
				sent := pattern
				if control.pattern != "" {
					sent = control.pattern
				}
				answer := control.reader.send(t, world, method, place.Fill(sent), place.Fill(body), key(control.reader.name))
				notes.Take(world, "the control on "+place.project, control.reader.name, answer)
				as := accessCaseReplacer(world.absent, place, []string{key("twin"), key(control.reader.name)})
				if len(apitest.AnswerDifferences(answer, twin, as)) == 0 {
					t.Errorf("%s / %s: %s is answered for %s's row as for a row nobody holds: %d %s",
						number, request, control.reader.name, place.project, answer.Code, strings.TrimSpace(answer.Body.String()))
				}
			}
			answered := apitest.AnswerDifferences(hidden, twin, accessCaseReplacer(world.absent, own, []string{key("twin"), key("hidden")}))
			if len(answered) == 0 && !wrote {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseNamesRow(number, request, reader string, who accessCaseReader, method, pattern, body string, marks ...string) accessCaseRow {
	return accessCaseRow{number: number, request: request, reader: reader,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			key := func(what string) string { return accessCaseKey(number, request, reader, what) }
			own := world.placeOf(world.hidden, reader)
			hidden := who.send(t, world, method, own.Fill(pattern), own.Fill(body), key("hidden"))
			notes.Take(world, "the private project's rows", reader, hidden)
			for _, control := range accessCaseControls() {
				place := world.placeOf(control.place(world), control.reader.name)
				answer := control.reader.send(t, world, method, place.Fill(pattern), place.Fill(body), key(control.reader.name))
				notes.Take(world, "the control on "+place.project, control.reader.name, answer)
				if answer.Code >= http.StatusBadRequest {
					t.Errorf("%s / %s: %s is refused %d %s for %s's rows",
						number, request, control.reader.name, answer.Code, strings.TrimSpace(answer.Body.String()), place.project)
					continue
				}
				if control.reader.name == apitest.ListedPerson {
					continue
				}
				for _, mark := range marks {
					if !strings.Contains(answer.Body.String(), place.Fill(mark)) {
						t.Errorf("%s / %s: %s's answer for %s's rows does not name %s, so this reading sees nothing: %s",
							number, request, control.reader.name, place.project, place.Fill(mark), strings.TrimSpace(answer.Body.String()))
					}
				}
			}
			for _, mark := range marks {
				if strings.Contains(hidden.Body.String(), own.Fill(mark)) {
					return accessCaseLeaks
				}
			}
			return accessCaseHidden
		}}
}

func accessCaseCountRow(number, request, reader string, who accessCaseReader, pattern string) accessCaseRow {
	return accessCaseRow{number: number, request: request, reader: reader,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			twin := who.send(t, world, http.MethodGet, world.absent.Fill(pattern), "", "")
			notes.Take(world, "a project nobody holds", reader, twin)
			hidden := who.send(t, world, http.MethodGet, world.hidden.Fill(pattern), "", "")
			notes.Take(world, "the private project's rows", reader, hidden)
			for _, control := range accessCaseControls() {
				place := control.place(world)
				answer := control.reader.send(t, world, http.MethodGet, place.Fill(pattern), "", "")
				notes.Take(world, "the control on "+place.project, control.reader.name, answer)
				if control.reader.name == apitest.ListedPerson {
					continue
				}
				if count, counted := accessCaseCountIn(answer); !counted || count == 0 {
					t.Errorf("%s / %s: %s is answered %d %s for %s's rows, want a count above 0, so this count counts nothing under test",
						number, request, control.reader.name, answer.Code, strings.TrimSpace(answer.Body.String()), place.project)
				}
			}
			if count, counted := accessCaseCountIn(hidden); counted {
				if twinCount, twinCounted := accessCaseCountIn(twin); count != 0 || !twinCounted || twinCount != 0 {
					return accessCaseLeaks
				}
			} else if hidden.Code == http.StatusOK {
				t.Errorf("%s / %s: %s is answered 200 with no count: %s; a body this reading cannot read is no evidence either way",
					number, request, reader, strings.TrimSpace(hidden.Body.String()))
				return accessCaseLeaks
			}
			if len(apitest.AnswerDifferences(hidden, twin, accessCaseReplacer(world.absent, world.hidden, nil))) == 0 {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseCountIn(answer *httptest.ResponseRecorder) (int, bool) {
	var counted struct {
		Count *int `json:"count"`
	}
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &counted) != nil || counted.Count == nil {
		return 0, false
	}
	return *counted.Count, true
}

var accessCaseMembershipReads = []string{}

type accessCaseStatementsControl struct {
	path, body func(world *accessCaseWorld) string
	status     int
	code       string
}

func accessCaseStatementsRow(number, request, reader string, who accessCaseReader, method, pattern string,
	path, body func(world *accessCaseWorld) string, control accessCaseStatementsControl,
) accessCaseRow {
	return accessCaseRow{number: number, request: request, reader: reader,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			names := []string{world.hidden.issue, world.hidden.ask, world.hidden.comment, world.hidden.message,
				world.hidden.document, accessCasePrivateLens}
			reads := func(sent []apitest.SentStatement) string {
				for _, statement := range sent {
					if slices.Contains(accessCaseMembershipReads, statement.Sql) {
						continue
					}
					if named, holds := accessCaseNamesHidden(statement, names); holds {
						return named
					}
				}
				return ""
			}
			send := func(sender accessCaseReader, target, sent, what string) (*httptest.ResponseRecorder, []apitest.SentStatement) {
				t.Helper()
				probe := sender.request(t, world, method, target, sent, accessCaseKey(number, request, reader, what))
				return world.handlerReads(t, method, pattern, probe)
			}
			answer, sent := send(who, path(world), body(world), "hidden")
			notes.Take(world, "the private project's row", reader, answer)
			owner, readBack := send(accessCaseAlice, control.path(world), control.body(world), apitest.BrokerTestPerson)
			notes.Take(world, "the control on "+world.hidden.project, apitest.BrokerTestPerson, owner)
			if got := apitest.GateRefusalOf(owner).Code; owner.Code != control.status || (control.code != "" && got != control.code) {
				t.Errorf("%s / %s: alice's control is answered %d %s, want %d %s: the route did not reach the private row, so this reading sees nothing",
					number, request, owner.Code, strings.TrimSpace(owner.Body.String()), control.status, control.code)
			} else if reads(readBack) == "" {
				t.Errorf("%s / %s: alice's control sent %d statements and none beyond a membership read named a row of %s, so this reading sees nothing",
					number, request, len(readBack), world.hidden.project)
			}
			if reads(sent) == "" {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseRows() []accessCaseRow {
	rows := []accessCaseRow{}
	rows = append(rows, accessCaseShortIDRows()...)
	rows = append(rows, accessCaseItemRows()...)
	rows = append(rows, accessCaseGraphRows()...)
	rows = append(rows, accessCaseAskRows()...)
	rows = append(rows, accessCaseInboxRows()...)
	rows = append(rows, accessCaseEventRows()...)
	rows = append(rows, accessCaseNodeRows()...)
	rows = append(rows, accessCaseIssueListRows()...)
	rows = append(rows, accessCaseDocumentKindRows()...)
	return rows
}

func accessCaseShortIDRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	return []accessCaseRow{
		accessCaseTwin("1", "GET /api/v1/asks/{id} (an id written short that the private project's ask alone carries)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/asks/{short_ask}", ""),
		accessCaseTwin("1", "GET /api/v1/comments/{id} (an id written short that the private project's comment alone carries)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/comments/{short_comment}", ""),
		accessCaseTwin("1", "GET /api/v1/messages/{id} (an id written short that the private project's message alone carries)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/messages/{short_message}", ""),
		accessCaseTwin("1", "GET /api/v1/artifacts/{id} (an id written short that the private project's document alone carries)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/artifacts/{short_document}", ""),
		accessCaseSharedPrefixRow(),
		accessCaseTwin("1", "GET /api/v2/comments/{id} (an id written short that a comment on the private project's document alone carries)",
			bob, accessCaseBob, http.MethodGet, "/api/v2/comments/{short_document_comment}", ""),
	}
}

func accessCaseSharedPrefixRow() accessCaseRow {
	const request = "GET /api/v1/references/questions (an id written short that one ask of each project carries)"
	path := func(id string) string { return "/api/v1/references/questions?kind=ask&id=" + id }
	return accessCaseRow{number: "1", request: request, reader: apitest.UnlistedPerson,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			prefix := accessCaseShortKinds[0].shared
			shared := accessCaseBob.send(t, world, http.MethodGet, path(prefix), "", "")
			notes.Take(world, "by the shared prefix", apitest.UnlistedPerson, shared)
			whole := accessCaseBob.send(t, world, http.MethodGet, path(world.shown.sharedAsk), "", "")
			notes.Take(world, "by the public ask's whole id", apitest.UnlistedPerson, whole)
			owner := accessCaseAlice.send(t, world, http.MethodGet, path(prefix), "", "")
			notes.Take(world, "the control, alice, by the shared prefix", apitest.BrokerTestPerson, owner)
			if owner.Code != http.StatusConflict || !strings.Contains(owner.Body.String(), contracts.IDAmbiguous) {
				t.Errorf("1 / %s: alice is answered %d %s by the shared prefix, want 409 %s: the prefix names no ask of %s, so this reading sees nothing",
					request, owner.Code, strings.TrimSpace(owner.Body.String()), contracts.IDAmbiguous, world.hidden.project)
			}
			if whole.Code != http.StatusOK {
				t.Errorf("1 / %s: bob is answered %d %s by the public ask's whole id, want 200",
					request, whole.Code, strings.TrimSpace(whole.Body.String()))
			}
			if shared.Code == whole.Code && shared.Body.String() == whole.Body.String() {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseCommentPostRow(number, request, body, invalidCode string) accessCaseRow {
	const pattern = "/api/v1/issues/{issue}/comments"
	return accessCaseRow{number: number, request: request, reader: apitest.UnlistedPerson,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			send := func(who accessCaseReader, place accessCasePlace, key, observation string, control bool) *httptest.ResponseRecorder {
				answer := who.send(t, world, http.MethodPost, place.Fill(pattern), body,
					accessCaseKey(number, request, apitest.UnlistedPerson, key))
				notes.Take(world, observation, who.name, answer)
				switch {
				case invalidCode != "":
					var refusal struct {
						Code string `json:"code"`
					}
					if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil ||
						answer.Code != http.StatusBadRequest || refusal.Code != invalidCode {
						t.Errorf("%s / %s: %s on %s answered %d %s, want 400 %s before any issue refusal",
							number, request, who.name, place.issue, answer.Code, strings.TrimSpace(answer.Body.String()), invalidCode)
					}
				case control:
					var comment struct {
						ID       string `json:"id"`
						IssueKey string `json:"issue_key"`
						Body     string `json:"body"`
					}
					if err := json.Unmarshal(answer.Body.Bytes(), &comment); err != nil ||
						answer.Code != http.StatusCreated || comment.ID == "" || comment.IssueKey != place.issue ||
						comment.Body != accessCaseCommentBody {
						t.Errorf("%s / %s: %s on %s answered %d %s, want 201 with the new comment on that issue",
							number, request, who.name, place.issue, answer.Code, strings.TrimSpace(answer.Body.String()))
					}
				case answer.Code != http.StatusNotFound:
					t.Errorf("%s / %s: %s on %s answered %d %s with a valid body, want 404",
						number, request, who.name, place.issue, answer.Code, strings.TrimSpace(answer.Body.String()))
				}
				return answer
			}
			twin := send(accessCaseBob, world.absent, "twin", "the twin", false)
			hidden := send(accessCaseBob, world.hidden, "hidden", "the private project's row", false)
			for _, control := range accessCaseControls() {
				place := control.place(world)
				send(control.reader, place, control.reader.name, "the control on "+place.project, true)
			}
			keys := []string{
				accessCaseKey(number, request, apitest.UnlistedPerson, "twin"),
				accessCaseKey(number, request, apitest.UnlistedPerson, "hidden"),
			}
			if len(apitest.AnswerDifferences(hidden, twin, accessCaseReplacer(world.absent, world.hidden, keys))) == 0 {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

const accessCaseCommentBody = "A remark from the unlisted person."

func accessCaseItemRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	message := func(world *accessCaseWorld) string {
		return world.hidden.Fill("/api/v1/issues/{issue}/messages/{message}")
	}
	ask := func(world *accessCaseWorld) string { return world.hidden.Fill("/api/v1/asks/{ask}") }
	noBody := func(*accessCaseWorld) string { return "" }
	return []accessCaseRow{
		accessCaseTwin("2", "GET /api/v1/issues/{key}", bob, accessCaseBob, http.MethodGet, "/api/v1/issues/{issue}", ""),
		accessCaseTwin("2", "GET /api/v2/issues/{key}", bob, accessCaseBob, http.MethodGet, "/api/v2/issues/{issue}", ""),
		accessCaseTwin("2", "GET /api/v1/asks/{id}", bob, accessCaseBob, http.MethodGet, "/api/v1/asks/{ask}", ""),
		accessCaseTwin("2", "GET /api/v1/comments/{id}", bob, accessCaseBob, http.MethodGet, "/api/v1/comments/{comment}", ""),
		accessCaseTwin("2", "GET /api/v1/messages/{id}", bob, accessCaseBob, http.MethodGet, "/api/v1/messages/{message}", ""),
		accessCaseCommentPostRow("2", "POST /api/v1/issues/{key}/comments", `{"body":`+strconv.Quote(accessCaseCommentBody)+`}`, ""),
		accessCaseTwin("2a", "GET /api/v1/issues/{key} (a query the read refuses)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/issues/{issue}"+accessCaseQuery, ""),
		accessCaseCommentPostRow("2a", "POST /api/v1/issues/{key}/comments (an empty object)", `{}`, "INVALID_COMMENT"),
		accessCaseCommentPostRow("2a", "POST /api/v1/issues/{key}/comments (malformed JSON)", `{`, "INVALID_JSON"),
		accessCaseTwin("2b", "GET /api/v1/issues/{key}/comments (the comment list and its ETag)", bob, accessCaseBob,
			http.MethodGet, "/api/v1/issues/{issue}/comments", ""),
		accessCaseStatementsRow("2c", "GET /api/v1/issues/{key}/messages/{id} (the statements its handler sends)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/issues/{key}/messages/{id}", message, noBody,
			accessCaseStatementsControl{path: message, body: noBody, status: http.StatusOK}),
		accessCaseStatementsRow("2c", "GET /api/v1/asks/{id} (the statements its handler sends)",
			bob, accessCaseBob, http.MethodGet, "/api/v1/asks/{id}", ask, noBody,
			accessCaseStatementsControl{path: ask, body: noBody, status: http.StatusOK}),
		accessCaseTwin("2", "GET /api/v2/comments/{id} (a comment on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/comments/{document_comment}", ""),
		accessCaseTwin("2", "GET /api/v2/comments/{id}/body (a comment on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/comments/{document_comment}/body", ""),
		accessCaseTwin("2", "GET /api/v2/comments/{id}/corrections (a comment on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/comments/{document_comment}/corrections", ""),
		accessCaseTwin("2", "GET /api/v1/comments/{id}/blocks (a comment on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v1/comments/{document_comment}/blocks", ""),
		accessCaseTwin("2", "GET /api/v1/comments/{id}/history (a comment on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v1/comments/{document_comment}/history", ""),
		accessCaseTwin("2", "GET /api/v2/asks/{id} (an ask on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/asks/{document_ask}", ""),
	}
}

func accessCaseGraphRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	address := func(of string) string { return "dispatch%3A%2F%2F" + of }
	return []accessCaseRow{
		accessCaseTwin("3", "GET /api/v1/references?to= (the private project's comment)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/references?to="+address("{issue}%2Fcomment%2F{comment}"), ""),
		accessCaseTwin("3", "GET /api/v1/references?from= (the private project's ask)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/references?from="+address("{issue}%2Fask%2F{ask}"), ""),
		accessCaseTwin("3", "GET /api/v1/reference-targets?ref= (the private project's message)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/reference-targets?ref="+address("{issue}%2Fmessage%2F{message}"), ""),
		accessCaseTwin("3", "GET /api/v1/references/questions (the private project's comment)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/references/questions?kind=comment&id={comment}", ""),
		accessCaseTwin("11", "GET /api/v1/references?to= (the private project's issue)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/references?to="+address("{issue}"), ""),
		accessCaseTwin("11", "GET /api/v1/reference-targets?ref= (the private project's issue)", bob, accessCaseBob, http.MethodGet,
			"/api/v1/reference-targets?ref="+address("{issue}"), ""),
	}
}

func accessCaseAskRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	return []accessCaseRow{
		accessCaseTwin("4", accessCaseDefinitionPost, bob, accessCaseBob, http.MethodPost,
			"/api/v2/definitions", `{"ask_id":"{ask}","words":["way"]}`),
		accessCaseNamesRow("5", "GET /api/v2/asks?project=", bob, accessCaseBob, http.MethodGet,
			"/api/v2/asks?project={project}", "", "{ask}"),
		accessCaseNamesRow("5", "GET /api/v1/asks/open?project=", bob, accessCaseBob, http.MethodGet,
			"/api/v1/asks/open?project={project}", "", "{ask}"),
		accessCaseNamesRow("5", "GET /api/v1/inbox", bob, accessCaseBob, http.MethodGet, "/api/v1/inbox", "", "{owner_ask}"),
		accessCaseNamesRow("5", "GET /api/v1/inbox (an open ask on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v1/inbox", "", "{document_ask}"),
		accessCaseNamesRow("5", sessionAnswersRoute, bob, accessCaseBob, http.MethodGet,
			"/api/v1/agents/{list_session}/answers", "", "{list_ask}"),
		accessCaseCountRow("5", "GET /api/v2/projects/{key}/asks/waiting-count", bob, accessCaseBob,
			"/api/v2/projects/{project}/asks/waiting-count"),
		accessCaseAskedOfRow(),
	}
}

func accessCaseAskedOfRow() accessCaseRow {
	ask := func(of string) string {
		return `{"question":"Which way, ` + of + `?","asked_of":"` + of + `","options":[{"label":"Yes"},{"label":"No"}]}`
	}
	return accessCaseRow{number: "10", request: "POST /api/v1/issues/{key}/asks (asked of a person who does not read the project)",
		reader: apitest.BrokerTestPerson,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			key := func(what string) string {
				return accessCaseKey("10", "POST /api/v1/issues/{key}/asks", apitest.BrokerTestPerson, what)
			}
			before := apitest.CountRows(t, world.Database, `select count(*) from asks where issue_key = $1`, world.hidden.issue)
			answer := accessCaseAlice.send(t, world, http.MethodPost, world.hidden.Fill("/api/v1/issues/{issue}/asks"),
				ask(apitest.UnlistedPerson), key("hidden"))
			notes.Take(world, "asked of bob on the private project's issue", apitest.BrokerTestPerson, answer)
			after := apitest.CountRows(t, world.Database, `select count(*) from asks where issue_key = $1`, world.hidden.issue)
			for _, taken := range []struct{ issue, of string }{
				{world.hidden.Fill("/api/v1/issues/{issue}/asks"), apitest.ListedPerson},
				{world.shown.Fill("/api/v1/issues/{issue}/asks"), apitest.UnlistedPerson},
			} {
				control := accessCaseAlice.send(t, world, http.MethodPost, taken.issue, ask(taken.of), key(taken.issue+taken.of))
				notes.Take(world, "asked of "+taken.of+" on "+taken.issue, apitest.BrokerTestPerson, control)
				if control.Code != http.StatusCreated {
					t.Errorf("10 / an ask on %s asked of %s answers %d %s, want 201: a reader of the project is asked",
						taken.issue, taken.of, control.Code, strings.TrimSpace(control.Body.String()))
				}
			}
			if answer.Code >= http.StatusBadRequest && after == before {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseInboxRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	return []accessCaseRow{
		accessCaseNamesRow("6", "GET /api/v1/me/replies", bob, accessCaseBob, http.MethodGet, "/api/v1/me/replies", "", "{thread}"),
		accessCaseNamesRow("6", "GET /api/v1/me/replies (a thread on the private project's document)", bob, accessCaseBob,
			http.MethodGet, "/api/v1/me/replies", "", "{document_thread}"),
		accessCaseNamesRow("6", "GET /api/v2/me/threads", bob, accessCaseBob, http.MethodGet, "/api/v2/me/threads", "",
			"{thread}", "{document_thread}"),
		accessCaseTwin("6", "GET /api/v2/me/threads?artifact= (a document of the private project)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/me/threads?artifact={document}", ""),
		accessCaseTwin("6", "GET /api/v2/me/marks/{kind}/{id} (a thread of the private project)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/me/marks/thread/{thread}", ""),
		accessCaseTwin("8", "GET /api/v2/definitions/{id} (bob's own definition of the private project's ask)", bob, accessCaseBob,
			http.MethodGet, "/api/v2/definitions/{definition}", ""),
		accessCaseNamesRow("8", accessCaseDefinitionList, bob, accessCaseBob, http.MethodGet, "/api/v2/me/definitions", "",
			"{definition}", "{document_definition}"),
	}
}

func accessCaseEventRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	return []accessCaseRow{
		accessCaseNamesRow("7", "GET /api/v1/events/log", bob, accessCaseBob, http.MethodGet, "/api/v1/events/log", "",
			"{issue}", "{document}", "{secret}"),
		accessCaseNamesRow("7", "GET /api/v2/events", bob, accessCaseBob, http.MethodGet, "/api/v2/events?limit=1000", "",
			"{issue}", "{document}", "{secret}"),
		accessCaseTwin("7", "GET /api/v2/events/pages?issue= (the private project's issue)", bob, accessCaseBob, http.MethodGet,
			"/api/v2/events/pages?issue={issue}", ""),
		accessCaseLiveSocketRow(),
		accessCaseEventHeadRow(),
	}
}

func accessCaseLiveSocketRow() accessCaseRow {
	return accessCaseRow{number: "7", request: "GET /ws/live (the events view, resumed from the start of the log)",
		reader: apitest.UnlistedPerson,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			feeds := []struct {
				who    string
				client *testserver.SocketClient
			}{
				{apitest.UnlistedPerson, world.live(apitest.AsUser(apitest.UnlistedPerson))},
				{apitest.BrokerTestPerson, world.live(apitest.AsUser(apitest.BrokerTestPerson))},
			}
			for _, feed := range feeds {
				var from int64
				if start := testserver.SubscribeEvents(t, feed.client, "events", &from); start != 0 {
					t.Fatalf("%s's events_start.since = %d, want the 0 it resumed from", feed.who, start)
				}
			}
			world.writeHiddenVersion(t, "Where the vault is kept")
			apitest.RenameIssue(t, world.Handler, world.shown.issue, accessCaseRenameTitle)
			marks := []string{world.hidden.issue, world.hidden.document, accessCaseSecret}
			read := map[string]string{}
			for _, feed := range feeds {
				sent := accessCaseFeedThrough(t, feed.client, "events", "the rename of "+world.shown.issue, func(frame []byte) bool {
					return strings.Contains(string(frame), strconv.Quote(accessCaseRenameTitle))
				})
				answer := httptest.NewRecorder()
				answer.Code = http.StatusOK
				answer.Body.Write(sent)
				notes.Take(world, "the events view", feed.who, answer)
				for _, mark := range marks {
					if strings.Contains(string(sent), mark) {
						read[feed.who] = mark
						break
					}
				}
			}
			if read[apitest.BrokerTestPerson] == "" {
				t.Errorf("7 / the live socket: alice's feed was sent nothing of %s, so this reading sees nothing", world.hidden.project)
			}
			if read[apitest.UnlistedPerson] == "" {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseEventHeadRow() accessCaseRow {
	return accessCaseRow{number: "7a", request: "GET /api/v2/events?after= (the log's head, and one past it)",
		reader: apitest.UnlistedPerson,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			head := apitest.EventHead(t, world.Database)
			at := accessCaseBob.send(t, world, http.MethodGet, fmt.Sprintf("/api/v2/events?after=%d", head), "", "")
			notes.Take(world, "after the log's head", apitest.UnlistedPerson, at)
			past := accessCaseBob.send(t, world, http.MethodGet, fmt.Sprintf("/api/v2/events?after=%d", head+1), "", "")
			notes.Take(world, "after one past the log's head", apitest.UnlistedPerson, past)
			if at.Code == past.Code && at.Body.String() == strings.ReplaceAll(past.Body.String(),
				strconv.FormatInt(head+1, 10), strconv.FormatInt(head, 10)) {
				return accessCaseHidden
			}
			return accessCaseResidual
		}}
}

func accessCaseNodeRows() []accessCaseRow {
	return []accessCaseRow{
		accessCaseLensWriteRow("POST /api/v1/issues/{key}/nodes/{id}/findings (a lens of the private project in the path)",
			func(issue, lens string) string {
				return "/api/v1/issues/" + issue + "/nodes/" + url.PathEscape(graphstore.KindLens+"/"+lens) + "/findings"
			},
			func(string) string { return `{"text":"The import holds a lock."}` }, http.StatusCreated, ""),
		accessCaseLensWriteRow("POST /api/v1/issues/{key}/risks (a lens of the private project in the body)",
			func(issue, _ string) string { return "/api/v1/issues/" + issue + "/risks" },
			func(lens string) string {
				return `{"lens":"dispatch://lens/` + lens + `","heading":"The import stalls.","early_warning":"Rows stop.","prevention":"Batch it."}`
			}, http.StatusBadRequest, "INVALID_POINTER"),
	}
}

func accessCaseLensWriteRow(request string, path func(issue, lens string) string, body func(lens string) string, status int, code string) accessCaseRow {
	const number = "9"
	reader := apitest.UnlistedPerson
	return accessCaseRow{number: number, request: request, reader: reader,
		read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
			t.Helper()
			key := func(what string) string { return accessCaseKey(number, request, reader, what) }
			stored := func() (rows int64) {
				t.Helper()
				if err := world.Database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes)
					+ (select count(*) from graph_tuples) + (select count(*) from events)`).Scan(&rows); err != nil {
					t.Fatalf("count what a write of a lens stores: %v", err)
				}
				return rows
			}
			before := stored()
			twin := accessCaseBob.send(t, world, http.MethodPost, path(world.shown.issue, accessCaseMissingLens), body(accessCaseMissingLens), key("twin"))
			notes.Take(world, "a lens nobody holds", reader, twin)
			hidden := accessCaseBob.send(t, world, http.MethodPost, path(world.shown.issue, accessCasePrivateLens), body(accessCasePrivateLens), key("hidden"))
			notes.Take(world, "the private project's lens", reader, hidden)
			wrote := stored() != before
			owner := accessCaseAlice.send(t, world, http.MethodPost, path(world.hidden.issue, accessCasePrivateLens), body(accessCasePrivateLens), key(apitest.BrokerTestPerson))
			notes.Take(world, "the control on "+world.hidden.project, apitest.BrokerTestPerson, owner)
			if got := apitest.GateRefusalOf(owner).Code; owner.Code != status || code != "" && got != code {
				t.Errorf("%s / %s: alice's control is answered %d %s, want %d %s: the route did not reach the private lens, so this reading sees nothing",
					number, request, owner.Code, strings.TrimSpace(owner.Body.String()), status, code)
			}
			same := accessCaseReplacer(world.absent, world.absent, []string{key("twin"), key("hidden")})
			if len(apitest.AnswerDifferences(hidden, twin, same)) == 0 && !wrote {
				return accessCaseHidden
			}
			return accessCaseLeaks
		}}
}

func accessCaseIssueListRows() []accessCaseRow {
	return []accessCaseRow{
		{number: "12", request: "GET /api/v1/issues (the issue list)", reader: accessCaseToken.name,
			read: func(t *testing.T, world *accessCaseWorld, notes accessCaseNotes) accessCaseVerdict {
				t.Helper()
				answer := accessCaseToken.send(t, world, http.MethodGet, "/api/v1/issues?limit=200", "", "")
				notes.Take(world, "the issues of every project", accessCaseToken.name, answer)
				owner := accessCaseAlice.send(t, world, http.MethodGet, "/api/v1/issues?limit=200", "", "")
				notes.Take(world, "the control, alice", apitest.BrokerTestPerson, owner)
				if !strings.Contains(owner.Body.String(), world.privateXIssue) {
					t.Errorf("12 / the issue list: alice's list does not name %s, so this reading sees nothing", world.privateXIssue)
				}
				if !strings.Contains(answer.Body.String(), world.publicXIssue) {
					t.Errorf("12 / the issue list: the token's list does not name %s, the public project's issue it reads",
						world.publicXIssue)
				}
				if strings.Contains(answer.Body.String(), world.privateXIssue) {
					return accessCaseLeaks
				}
				return accessCaseHidden
			}},
		accessCaseTwin("12", "GET /api/v1/issues/{key} (an issue of the private project)", accessCaseToken.name, accessCaseToken,
			http.MethodGet, "/api/v1/issues/{privatex_issue}", "",
			accessCaseControl{accessCaseAlice, func(world *accessCaseWorld) accessCasePlace { return world.hidden }, ""}),
	}
}

func accessCaseDocumentKindRows() []accessCaseRow {
	bob := apitest.UnlistedPerson
	issues, projects := "/api/v1/issues/{project}/artifacts/{slug}", "/api/v1/projects/{issue}/artifacts/{issue_slug}"
	const matching = "/api/v1/projects/{project}/artifacts/{slug}"
	rows := []accessCaseRow{}
	for _, read := range []struct{ form, tail string }{
		{issues, ""}, {issues, "/blocks"}, {issues, "/text"}, {issues, "/versions/1"},
		{projects, ""}, {projects, "/blocks"}, {projects, "/summary"}, {projects, "/text"}, {projects, "/versions/1"},
	} {
		named := "the issues form with the project's key"
		if read.form == projects {
			named = "the projects form with the issue's key"
		}
		rows = append(rows, accessCaseTwin("13", "GET "+accessCasePattern(read.form+read.tail)+" ("+named+")",
			bob, accessCaseBob, http.MethodGet, read.form+read.tail, "", accessCaseControls(matching+read.tail)...))
	}
	for _, write := range []struct{ form, tail, body string }{
		{issues, "/edits", `{"ops":[{"op":"insert","after":"end","markdown":"A line from the unlisted person.\n"}],"summary":"A line"}`},
		{issues, "/versions", `{"summary":"A named version"}`},
		{projects, "/edits", `{"ops":[{"op":"insert","after":"end","markdown":"A line from the unlisted person.\n"}],"summary":"A line"}`},
		{projects, "/versions", `{"summary":"A named version"}`},
	} {
		named := "the issues form with the project's key"
		if write.form == projects {
			named = "the projects form with the issue's key"
		}
		rows = append(rows, accessCaseWriteRow("13", "POST "+accessCasePattern(write.form+write.tail)+" ("+named+")",
			bob, accessCaseBob, write.form+write.tail, write.body, accessCaseControls(matching+write.tail)...))
	}
	return rows
}

func accessCasePattern(path string) string {
	return strings.NewReplacer("{project}", "{key}", "{issue}", "{key}", "{slug}", "{slug}", "{issue_slug}", "{slug}").Replace(path)
}

func accessCaseWriteRow(number, request, reader string, who accessCaseReader, pattern, body string, controls ...accessCaseControl) accessCaseRow {
	return accessCaseTwinWatched(number, request, reader, who, http.MethodPost, pattern, body,
		func(t *testing.T, world *accessCaseWorld) int64 { return world.hiddenVersions(t) }, controls...)
}

func (world *accessCaseWorld) hiddenVersions(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, world.Database, `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.project_key = $1 or a.issue_key like $1 || '-%'`, apitest.PrivateTestProject)
}

func accessCaseStubWorld(handler http.Handler) *accessCaseWorld {
	return &accessCaseWorld{
		PrivateDocumentRig: &testserver.PrivateDocumentRig{PrivateProjectRig: &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: handler}}},
		hidden:             accessCasePlace{project: apitest.PrivateTestProject},
		shown:              accessCasePlace{project: apitest.BrokerTestProject},
		absent:             accessCasePlace{project: apitest.MissingProject},
	}
}

// TestTheWaitingCountReadingTellsARefusalFromAMissingProject compares bob's answers
// from a stub server. The allowed readers still get a positive count as in the mounted test.
func TestTheWaitingCountReadingTellsARefusalFromAMissingProject(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v2/projects/{project}/asks/waiting-count"
	const missing = `{"code":"PROJECT_NOT_FOUND","error":"project not found"}`
	const zero = `{"count":0}`
	type response struct {
		status   int
		body     string
		extraTag string
	}
	notFound := response{status: http.StatusNotFound, body: missing}
	zeroCount := response{status: http.StatusOK, body: zero}
	for _, row := range []struct {
		name         string
		hidden, twin response
		want         accessCaseVerdict
	}{
		{"refusal naming the private project", response{status: http.StatusForbidden, body: `{"code":"PROJECT_PRIVATE","error":"PRIV is private"}`}, notFound, accessCaseLeaks},
		{"same missing refusal", notFound, notFound, accessCaseHidden},
		{"different refusal status", response{status: http.StatusForbidden, body: missing}, notFound, accessCaseLeaks},
		{"different refusal body", response{status: http.StatusNotFound, body: `{"code":"PROJECT_NOT_FOUND","error":"PRIV not visible"}`}, notFound, accessCaseLeaks},
		{"zero versus missing refusal", zeroCount, notFound, accessCaseLeaks},
		{"zero versus missing JSON count", zeroCount, response{status: http.StatusOK, body: `{}`}, accessCaseLeaks},
		{"same zero count", zeroCount, zeroCount, accessCaseHidden},
		{"zero versus positive count", zeroCount, response{status: http.StatusOK, body: `{"count":2}`}, accessCaseLeaks},
		{"zero with different header", response{status: http.StatusOK, body: zero, extraTag: `"private"`}, zeroCount, accessCaseLeaks},
		{"zero with additional body field", response{status: http.StatusOK, body: `{"count":0,"project":"PRIV"}`}, zeroCount, accessCaseLeaks},
		{"positive count versus refusal", response{status: http.StatusOK, body: `{"count":2}`}, notFound, accessCaseLeaks},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := accessCaseStubWorld(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				answer := response{status: http.StatusOK, body: `{"count":1}`}
				switch {
				case strings.Contains(r.URL.Path, "/"+apitest.MissingProject+"/"):
					answer = row.twin
				case strings.Contains(r.URL.Path, "/"+apitest.PrivateTestProject+"/") && r.Header.Get("X-Dispatch-User") == apitest.UnlistedPerson:
					answer = row.hidden
				}
				if answer.extraTag != "" {
					w.Header().Set("ETag", answer.extraTag)
				}
				w.WriteHeader(answer.status)
				_, _ = w.Write([]byte(answer.body))
			}))
			notes := accessCaseNotes{number: "5", request: pattern, seen: &[]accessCaseObservation{}}
			if got := accessCaseCountRow("5", pattern, apitest.UnlistedPerson, accessCaseBob, pattern).read(t, world, notes); got != row.want {
				t.Errorf("private answer %+v versus missing answer %+v: count reading = %s, want %s", row.hidden, row.twin, got, row.want)
			}
		})
	}
}

// TestTheAccessCaseMarksTellOneSeededRowFromAnother holds the observation marks to what the
// unchanged-answer comparison needs, with no database. An answer that names one seeded row and
// the same answer naming another seeded row - bob's saved definition of the private project's ask
// and of the public project's, the pair the case 8 rows answer - mark differently, and so does
// one id swapped for another. Two answers that differ only in what a run varies - an id the world
// did not seed, a field's timestamp, the ask list's age - mark alike, while two such ids in one
// answer stay apart and time-shaped text inside a longer value is kept.
func TestTheAccessCaseMarksTellOneSeededRowFromAnother(t *testing.T) {
	t.Parallel()
	const (
		privateAsk, publicAsk = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
		privateDef, publicDef = "33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444"
		runA, runB            = "5a5a5a5a-5a5a-45a5-85a5-5a5a5a5a5a5a", "6b6b6b6b-6b6b-46b6-86b6-6b6b6b6b6b6b"
	)
	world := accessCaseStubWorld(nil)
	world.hidden.ask, world.shown.ask = privateAsk, publicAsk
	world.saved = []accessCaseSaved{
		{person: apitest.UnlistedPerson, project: apitest.PrivateTestProject, ofAsk: privateDef},
		{person: apitest.UnlistedPerson, project: apitest.BrokerTestProject, ofAsk: publicDef},
	}
	world.identities = world.identityNames()
	mark := func(body string) string {
		answer := httptest.NewRecorder()
		answer.Body.WriteString(body)
		return world.bodyMark(answer)
	}
	definition := func(id, ask string) string { return `{"id":"` + id + `","ask_id":"` + ask + `"}` }
	for _, differ := range []struct{ what, one, other string }{
		{"bob's definition of the private ask and of the public ask", definition(privateDef, privateAsk), definition(publicDef, publicAsk)},
		{"one seeded ask swapped for another", definition(privateDef, privateAsk), definition(privateDef, publicAsk)},
		{"two unseeded ids, and one of them twice", `{"a":"` + runA + `","b":"` + runB + `"}`, `{"a":"` + runA + `","b":"` + runA + `"}`},
		{"time-shaped text inside a longer value", `{"text":"due 2026-12-16T20:00:00Z"}`, `{"text":"due 2026-12-17T20:00:00Z"}`},
	} {
		if mark(differ.one) == mark(differ.other) {
			t.Errorf("%s: %s and %s mark alike, so the observation table cannot tell them apart", differ.what, differ.one, differ.other)
		}
	}
	one := `{"id":"` + runA + `","created_at":"2026-12-16T20:00:00.123Z","age_seconds":1}`
	other := `{"id":"` + runB + `","created_at":"2026-12-16T21:30:00Z","age_seconds":7}`
	if mark(one) != mark(other) {
		t.Errorf("%s and %s differ only in what a run varies and mark differently, so two runs of one tree write two tables", one, other)
	}

	t.Run("definition response durations", func(t *testing.T) {
		const post = "POST /api/v2/definitions (the private project's ask by ask_id)"
		const list = "GET /api/v2/me/definitions"
		const seven = `{"id":"` + privateDef + `","calls":[{"elapsed_ms":7}]}`
		const six = `{"id":"` + privateDef + `","calls":[{"elapsed_ms":6}]}`
		listOf := func(definition string) string { return `{"items":[` + definition + `]}` }
		mark := func(request string, status int, body string) string {
			answer := httptest.NewRecorder()
			answer.WriteHeader(status)
			answer.Body.WriteString(body)
			var seen []accessCaseObservation
			notes := accessCaseNotes{request: request, seen: &seen}
			notes.Take(world, "the response", apitest.UnlistedPerson, answer)
			return seen[0].body
		}
		for _, pair := range []struct {
			name, route, one, other string
			status                  int
			same                    bool
		}{
			{"created definition", post, seven, six, http.StatusCreated, true},
			{"listed definition", list, listOf(seven), listOf(six), http.StatusOK, true},
			{"finite nonnegative numbers", post, `{"calls":[{"elapsed_ms":0}]}`, `{"calls":[{"elapsed_ms":1.25e1}]}`, http.StatusCreated, true},
			{"different seeded definition", post, seven, strings.Replace(six, privateDef, publicDef, 1), http.StatusCreated, false},
			{"different listed definition", list, listOf(seven), listOf(strings.Replace(six, privateDef, publicDef, 1)), http.StatusOK, false},
			{"duration absent", post, `{"calls":[{"elapsed_ms":0}]}`, `{"calls":[{}]}`, http.StatusCreated, false},
			{"calls absent", post, `{"calls":[{}]}`, `{}`, http.StatusCreated, false},
			{"items absent", list, `{"items":[]}`, `{}`, http.StatusOK, false},
			{"string duration", post, `{"calls":[{"elapsed_ms":"7"}]}`, `{"calls":[{"elapsed_ms":"6"}]}`, http.StatusCreated, false},
			{"null duration", post, seven, `{"id":"` + privateDef + `","calls":[{"elapsed_ms":null}]}`, http.StatusCreated, false},
			{"negative duration", post, `{"calls":[{"elapsed_ms":-7}]}`, `{"calls":[{"elapsed_ms":-6}]}`, http.StatusCreated, false},
			{"out-of-range duration", post, `{"calls":[{"elapsed_ms":1e400}]}`, `{"calls":[{"elapsed_ms":2e400}]}`, http.StatusCreated, false},
			{"attempt to hide negative underflow", post, `{"calls":[{"elapsed_ms":-1e-400}]}`, `{"calls":[{"elapsed_ms":0}]}`, http.StatusCreated, false},
			{"error response", post, seven, six, http.StatusForbidden, false},
			{"list error response", list, listOf(seven), listOf(six), http.StatusNotFound, false},
			{"wrong success status", post, seven, six, http.StatusOK, false},
			{"other definition route", "GET /api/v2/definitions/{id} (bob's own definition of the private project's ask)", seven, six, http.StatusOK, false},
			{"list with create response shape", list, seven, six, http.StatusOK, false},
			{"create with list response shape", post, listOf(seven), listOf(six), http.StatusCreated, false},
			{"root elapsed field", post, `{"elapsed_ms":7,"calls":[{"elapsed_ms":7}]}`, `{"elapsed_ms":6,"calls":[{"elapsed_ms":6}]}`, http.StatusCreated, false},
			{"same name under call metadata", post, `{"calls":[{"elapsed_ms":7,"meta":{"elapsed_ms":7}}]}`, `{"calls":[{"elapsed_ms":6,"meta":{"elapsed_ms":6}}]}`, http.StatusCreated, false},
			{"JSON-shaped text", list, `{"items":[{"calls":[{"elapsed_ms":7}],"text":"{\"elapsed_ms\":7}"}]}`, `{"items":[{"calls":[{"elapsed_ms":6}],"text":"{\"elapsed_ms\":6}"}]}`, http.StatusOK, false},
			{"duration duplicate", post, `{"calls":[{"elapsed_ms":7,"elapsed_ms":6}]}`, `{"calls":[{"elapsed_ms":8,"elapsed_ms":6}]}`, http.StatusCreated, false},
			{"malformed response", post, `{"calls":[{"elapsed_ms":7}]} trailing`, `{"calls":[{"elapsed_ms":6}]} trailing`, http.StatusCreated, false},
			{"format outside duration", post, `{"calls":[{"elapsed_ms":7}],"extra": 1}`, `{"calls":[{"elapsed_ms":6}],"extra":1}`, http.StatusCreated, false},
		} {
			t.Run(pair.name, func(t *testing.T) {
				if same := mark(pair.route, pair.status, pair.one) == mark(pair.route, pair.status, pair.other); same != pair.same {
					t.Errorf("equal marks = %t, want %t: %s vs %s", same, pair.same, pair.one, pair.other)
				}
			})
		}
	})
}

func TestTheAccessCaseMarksIgnoreOnlySessionAnswerCursorTimestamps(t *testing.T) {
	t.Parallel()
	world := accessCaseStubWorld(nil)
	mark := func(request string, status int, body string) string {
		answer := httptest.NewRecorder()
		answer.WriteHeader(status)
		answer.Body.WriteString(body)
		var seen []accessCaseObservation
		notes := accessCaseNotes{request: request, seen: &seen}
		notes.Take(world, "the response", apitest.UnlistedPerson, answer)
		return seen[0].body
	}
	const (
		first  = "r1:42.1735689600000000"
		second = "r1:42.1735689600000001"
	)
	response := func(cursor string) string { return `{"items":[],"total":0,"cursor": ` + strconv.Quote(cursor) + `}` }
	for _, pair := range []struct {
		name, one, other string
		same             bool
	}{
		{"same_event_at_different_times", response(first), response(second), true},
		{"same_event_with_different_unsettled_times", response(first + ".1735689599000000"), response(second + ".1735689599000001"), true},
		{"different_event_IDs", response(first), response("r1:43.1735689600000000"), false},
		{"zero_created_at", response(first), response("r1:42.0"), false},
		{"missing_created_at", response("r1:42.0"), response("r1:42"), false},
		{"missing_unsettled", response(first), response(first + ".1735689599000000"), false},
		{"malformed_zero_unsettled", response(first), response(first + ".0"), false},
		{"malformed_timestamp", response(first), response("r1:42.01735689600000000"), false},
		{"malformed_overflow", response(first), response("r1:42.9223372036854775808"), false},
		{"legacy_cursor", response("42.1735689600000000"), response("42.1735689600000001"), false},
		{"missing_cursor", response(first), `{"items":[],"total":0}`, false},
		{"empty_cursor", response(""), `{"items":[],"total":0}`, false},
		{"duplicate_cursor", `{"cursor":"` + first + `","cursor":"r1:42.0"}`, `{"cursor":"` + second + `","cursor":"r1:42.0"}`, false},
		{"nested_cursor", `{"cursor":"` + first + `","items":[{"cursor":"` + first + `"}]}`, `{"cursor":"` + first + `","items":[{"cursor":"` + second + `"}]}`, false},
		{"cursor_shaped_text", `{"cursor":"` + first + `","items":[{"text":"cursor ` + first + `"}]}`, `{"cursor":"` + first + `","items":[{"text":"cursor ` + second + `"}]}`, false},
	} {
		t.Run(pair.name, func(t *testing.T) {
			if !json.Valid([]byte(pair.one)) || !json.Valid([]byte(pair.other)) {
				t.Fatalf("cursor fixture responses must be valid JSON: %s and %s", pair.one, pair.other)
			}
			a := mark(sessionAnswersRoute, http.StatusOK, pair.one)
			b := mark(sessionAnswersRoute, http.StatusOK, pair.other)
			if (a == b) != pair.same {
				t.Errorf("equal marks = %t, want %t: %s (%s) vs %s (%s)", a == b, pair.same, pair.one, a, pair.other, b)
			}
		})
	}
	for _, pair := range []struct {
		name, request string
		status        int
	}{
		{"other_route", sessionAnswersV2Route, http.StatusOK},
		{"error_response", sessionAnswersRoute, http.StatusForbidden},
	} {
		t.Run(pair.name, func(t *testing.T) {
			if mark(pair.request, pair.status, response(first)) == mark(pair.request, pair.status, response(second)) {
				t.Errorf("%s status %d: distinct cursors mark alike", pair.request, pair.status)
			}
		})
	}
}
