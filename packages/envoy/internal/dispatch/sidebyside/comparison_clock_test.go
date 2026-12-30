package sidebyside

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func namedOnly(t *testing.T, got []ComparisonDifference, want ...string) {
	t.Helper()
	var where []string
	for _, found := range got {
		where = append(where, found.Where)
	}
	if !slices.Equal(where, want) {
		t.Errorf("differences %+v, want them at %q", got, want)
	}
}

// Each field a server fills from its own clock is left out where the list names it, and every other
// field beside it is still compared.
func TestAFieldTheServersClockFillsIsLeftOutAndTheFieldsBesideItAreCompared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, left, right, still string }{
		{"a search's time", `{"took_ms":169,"total":3}`, `{"took_ms":172,"total":4}`, "body /total"},
		{"an open ask's age", `{"asks":[{"age_seconds":887,"id":"a"}]}`, `{"asks":[{"age_seconds":888,"id":"b"}]}`, "body /asks/0/id"},
		{"a listed definition's model call", `{"items":[{"calls":[{"elapsed_ms":1,"queued_ms":0,"model":"m"}]}]}`,
			`{"items":[{"calls":[{"elapsed_ms":2,"queued_ms":1,"model":"n"}]}]}`, "body /items/0/calls/0/model"},
		{"a listed near-copy check's read", `{"items":[{"read_ms":1,"state":"done"}]}`, `{"items":[{"read_ms":0,"state":"failed"}]}`, "body /items/0/state"},
		{"how long the oldest item has waited for its vector", `{"kinds":{"issue":{"lacking":2,"oldest_lacking_seconds":9}},"total":{"lacking":2,"oldest_lacking_seconds":9}}`,
			`{"kinds":{"issue":{"lacking":2,"oldest_lacking_seconds":10}},"total":{"lacking":3,"oldest_lacking_seconds":10}}`, "body /total/lacking"},
		{"the related checks' times", `{"keyword_ms":{"count":2,"max":3,"over_300ms":0,"p50":1,"p95":3},"total_ms":{"count":2,"max":301,"over_300ms":1,"p50":1,"p95":301}}`,
			`{"keyword_ms":{"count":2,"max":4,"over_300ms":0,"p50":2,"p95":4},"total_ms":{"count":3,"max":9,"over_300ms":0,"p50":2,"p95":9}}`, "body /total_ms/count"},
		{"a listed search record's time", `{"items":[{"total_us":193614,"less_embed_us":193614,"status":"ok"}]}`,
			`{"items":[{"total_us":188560,"less_embed_us":188560,"status":"failed"}]}`, "body /items/0/status"},
		{"a listed search record's steps", `{"items":[{"steps":[{"name":"keys","us":7}]}]}`, `{"items":[{"steps":[{"name":"terms","us":6}]}]}`, "body /items/0/steps/0/name"},
		{"a near-copy check's read", `{"read_ms":1,"state":"done"}`, `{"read_ms":0,"state":"failed"}`, "body /state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, onePlainRequest().answers(0, jsonAnswer(200, tc.left), jsonAnswer(200, tc.right)), tc.still)
		})
	}
	t.Run("a header", func(t *testing.T) {
		t.Parallel()
		left, right := jsonAnswer(200, `{}`), jsonAnswer(200, `{}`)
		left.Header = http.Header{"X-Dispatch-Snippet-Validity-Ms": {"86399971"}, "Sec-Websocket-Accept": {"bLelCffYmGaYeNUDEG2VShNALhE="}, "X-Dispatch-Snippet-Source": {"a"}}
		right.Header = http.Header{"X-Dispatch-Snippet-Validity-Ms": {"86399984"}, "Sec-Websocket-Accept": {"CkcV78qsDLKY454xNUs1I24I8ow="}, "X-Dispatch-Snippet-Source": {"b"}}
		namedOnly(t, onePlainRequest().answers(0, left, right), "header X-Dispatch-Snippet-Source")
	})
	for _, tc := range []struct {
		name, table string
		left, right map[string]any
		still       string
	}{
		{"a search record's total", "search_records", row("total_us", 174430, "words", "drive"), row("total_us", 177255, "words", "tour"), "table search_records column words"},
		{"a search record's steps", "search_records", row("steps", []any{map[string]any{"name": "keys", "us": 6}}, "words", "drive"),
			row("steps", []any{map[string]any{"name": "keys", "us": 9}}, "words", "tour"), "table search_records column words"},
		{"a search record's step of another name", "search_records", row("steps", []any{map[string]any{"name": "keys", "us": 6}}),
			row("steps", []any{map[string]any{"name": "terms", "us": 6}}), "table search_records column steps"},
		{"a definition's calls", "definitions", row("calls", []any{map[string]any{"elapsed_ms": 1, "queued_ms": 0}}, "words", "drive"),
			row("calls", []any{map[string]any{"elapsed_ms": 2, "queued_ms": 1}}, "words", "tour"), "table definitions column words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shapes := map[string]ComparisonTable{tc.table: {Name: tc.table, Key: []string{"id"}}}
			tc.left["id"], tc.right["id"] = "one", "one"
			namedOnly(t, onePlainRequest().rows(0, shapes, []ComparisonChange{{Table: tc.table, Op: "INSERT", New: tc.left}},
				[]ComparisonChange{{Table: tc.table, Op: "INSERT", New: tc.right}}), tc.still)
		})
	}
}

// The Legion board's window starts seven days before the request: each side computes it from its own
// clock, so it lies before the run and differs, and matches where it is as far before the request.
func TestTheWindowAReadComputesFromNowMatchesByItsDistanceBeforeTheRequest(t *testing.T) {
	t.Parallel()
	board := func(at time.Time) string {
		return `{"telemetry":{"window":{"from":"` + at.Format(time.RFC3339Nano) + `"}}}`
	}
	week := 7 * 24 * time.Hour
	base, head := runStart.Add(100*time.Millisecond), runStart.Add(2*time.Second+300*time.Millisecond)
	namedOnly(t, onePlainRequest().answers(0, jsonAnswer(200, board(base.Add(-week))), jsonAnswer(200, board(head.Add(-week)))))
	namedOnly(t, onePlainRequest().answers(0, jsonAnswer(200, board(base.Add(-week))), jsonAnswer(200, board(head.Add(-week-time.Hour)))),
		"body /telemetry/window/from")
	starts := func(member string, at time.Time) answer {
		return jsonAnswer(200, `{"`+member+`":"`+at.Format(time.RFC3339Nano)+`"}`)
	}
	namedOnly(t, onePlainRequest().answers(0, starts("seeded", base.Add(-week)), starts("seeded", head.Add(-week))), "body /seeded")
	for _, member := range []string{"since", "from"} {
		namedOnly(t, onePlainRequest().answers(0, starts(member, base.Add(-week)), starts(member, head.Add(-week))))
		namedOnly(t, onePlainRequest().answers(0, starts(member, base.Add(-week)), starts(member, head.Add(-week-time.Hour))), "body /"+member)
	}
}

// A preparation's revision is the time it was made at, and names its row. So each side's row is found by that
// time, and is one row whose other columns are compared.
func TestARowKeyedByItsMicrosecondIsFoundByItsTimeAndComparedInItsOtherColumns(t *testing.T) {
	t.Parallel()
	const table = "project_privacy_preparations"
	shapes := map[string]ComparisonTable{table: {Name: table, Key: []string{"project_key", "revision"}}}
	made := func(at time.Time, project, state, by string) ComparisonChange {
		return ComparisonChange{Table: table, Op: "INSERT", New: row("project_key", project, "revision", json.Number(strconv.FormatInt(at.UnixMicro(), 10)), "state", state, "asked_by", by)}
	}
	base, head := runStart.Add(100*time.Millisecond), runStart.Add(2*time.Second+300*time.Millisecond)
	left := []ComparisonChange{made(base, "ACME", "preparing", "alice")}
	for name, tc := range map[string]struct {
		right []ComparisonChange
		want  []string
	}{
		"the same row":       {[]ComparisonChange{made(head, "ACME", "preparing", "alice")}, nil},
		"another state":      {[]ComparisonChange{made(head, "ACME", "cancelled", "alice")}, []string{"table " + table + " column state"}},
		"another person":     {[]ComparisonChange{made(head, "ACME", "preparing", "bob")}, []string{"table " + table + " column asked_by"}},
		"another project":    {[]ComparisonChange{made(head, "OTHER", "preparing", "alice")}, []string{"table " + table, "table " + table}},
		"another time":       {[]ComparisonChange{made(head.Add(-time.Hour), "ACME", "preparing", "alice")}, []string{"table " + table, "table " + table}},
		"one row more":       {[]ComparisonChange{made(head, "ACME", "preparing", "alice"), made(head.Add(time.Millisecond), "ACME", "preparing", "alice")}, []string{"table " + table}},
		"no row on the head": {nil, []string{"table " + table}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, onePlainRequest().rows(0, shapes, left, tc.right), tc.want...)
		})
	}
}

// A document's encoded state holds each server's random client id, so its bytes say nothing of a difference. That
// the server holds the state it stored does.
func TestADocumentsEncodedStatesAreHeldToBeOneOrTwoOnBothSides(t *testing.T) {
	t.Parallel()
	states := func(live, stored string) answer { return jsonAnswer(200, `{"live":`+live+`,"stored":`+stored+`}`) }
	const whether = "body /live (whether it is /stored)"
	for route := range LeftOutRouteMembers {
		for name, tc := range map[string]struct {
			right answer
			want  []string
		}{
			"one state":         {states(`"BB=="`, `"BB=="`), nil},
			"two states":        {states(`"BB=="`, `"CC=="`), []string{whether}},
			"no stored state":   {states(`"BB=="`, `null`), []string{whether, "body /stored"}},
			"no stored member":  {jsonAnswer(200, `{"live":"BB=="}`), []string{whether, "body /stored"}},
			"neither state":     {states(`null`, `null`), []string{"body /live", "body /stored"}},
			"a member besides":  {jsonAnswer(200, `{"live":"BB==","stored":"BB==","seq":2}`), []string{"body /seq"}},
		} {
			run := onePlainRequest()
			run.route = route
			t.Log(route, name)
			namedOnly(t, run.answers(0, states(`"AA=="`, `"AA=="`), tc.right), tc.want...)
		}
	}
	run := onePlainRequest()
	run.route = "GET /api/v2/asks"
	namedOnly(t, run.answers(0, states(`"AA=="`, `"AA=="`), states(`"BB=="`, `"BB=="`)), "body /live", "body /stored")
}

// A server states the length of a body only where its write buffer holds the body whole. Two bodies alike but for an id
// or a time can lie on either side of that size, and two of the same bytes cannot.
func TestALengthOneSideDoesNotStateIsADifferenceOnlyWhereTheBodiesAreTheSameBytes(t *testing.T) {
	t.Parallel()
	of := func(at, length string) answer {
		got := jsonAnswer(200, `{"made_at":"`+at+`"}`)
		if length != "" {
			got.Header.Set("Content-Length", length)
		}
		return got
	}
	const base, head = "2026-12-27T10:00:00.5Z", "2026-12-27T10:00:02.51Z"
	namedOnly(t, onePlainRequest().answers(0, of(base, "2048"), of(head, "")))
	namedOnly(t, onePlainRequest().answers(0, of(base, "2048"), of(base, "")), "header Content-Length")
}

// The test hook that ages a row counts its time back from the request, so it can lie before the run on both sides. In these
// columns, and where the hook's read answers one, such a time matches by its distance before the request, and in no other.
func TestATimeAHookCountsBackMatchesByItsDistanceBeforeTheRequest(t *testing.T) {
	t.Parallel()
	shapes := map[string]ComparisonTable{
		"github_repository_visibility": {Name: "github_repository_visibility", Key: []string{"repository"}},
		"github_pending_links":         {Name: "github_pending_links", Key: []string{"person"}},
	}
	base, head := runStart.Add(100*time.Millisecond), runStart.Add(2*time.Second+300*time.Millisecond)
	aged := func(table, key, column string, at time.Time) []ComparisonChange {
		was := row(key, "acme/widgets", column, "2026-12-20T10:00:00Z", "seeded_at", "2026-12-20T10:00:00Z")
		now := maps.Clone(was)
		now[column] = at.Format(time.RFC3339Nano)
		return []ComparisonChange{{Table: table, Op: "UPDATE", Old: was, New: now}}
	}
	for _, column := range [][3]string{{"github_repository_visibility", "repository", "validated_at"}, {"github_pending_links", "person", "created_at"}} {
		left := aged(column[0], column[1], column[2], base.Add(-time.Hour))
		namedOnly(t, onePlainRequest().rows(0, shapes, left, aged(column[0], column[1], column[2], head.Add(-time.Hour))))
		namedOnly(t, onePlainRequest().rows(0, shapes, left, aged(column[0], column[1], column[2], head.Add(-2*time.Hour))), "table "+column[0]+" column "+column[2])
		namedOnly(t, onePlainRequest().rows(0, shapes, aged(column[0], column[1], "seeded_at", base.Add(-time.Hour)), aged(column[0], column[1], "seeded_at", head.Add(-time.Hour))),
			"table "+column[0]+" column seeded_at")
	}
	answered := func(member string, at time.Time) answer {
		return jsonAnswer(200, `{"`+member+`":`+strconv.FormatInt(at.UnixMilli(), 10)+`}`)
	}
	namedOnly(t, onePlainRequest().answers(0, answered("validated_at_ms", base.Add(-time.Hour)), answered("validated_at_ms", head.Add(-time.Hour))))
	namedOnly(t, onePlainRequest().answers(0, answered("validated_at_ms", base.Add(-time.Hour)), answered("validated_at_ms", head.Add(-2*time.Hour))), "body /validated_at_ms")
}

// A refusal's text names a time to the whole second, so a time made just before a second's end on
// one side and just after it on the other is named by two seconds, the first of which starts before
// the request that made it.
func TestATimeNamedToTheWholeSecondMatchesWhereItsSecondHoldsTheRequest(t *testing.T) {
	t.Parallel()
	claimed := func(at string) answer { return jsonAnswer(409, `{"error":"alice claimed this issue at `+at+`"}`) }
	run := NewComparisonContext()
	at := func(d time.Duration) time.Time { return runStart.Add(d) }
	run.window(base, 0, at(0), at(500*time.Millisecond))
	run.window(head, 0, at(20*time.Millisecond), at(520*time.Millisecond))
	run.window(base, 1, at(5970*time.Millisecond), at(5990*time.Millisecond))
	run.window(head, 1, at(5995*time.Millisecond), at(6015*time.Millisecond))
	run.window(base, 2, at(6020*time.Millisecond), at(6040*time.Millisecond))
	run.window(head, 2, at(6045*time.Millisecond), at(6060*time.Millisecond))
	namedOnly(t, run.answers(2, claimed("2026-12-27T10:00:05Z"), claimed("2026-12-27T10:00:06Z")))
	namedOnly(t, run.answers(2, claimed("2026-12-27T10:00:00Z"), claimed("2026-12-27T10:00:06Z")), "body /error")
	namedOnly(t, run.answers(2, claimed("2026-12-27T09:00:05Z"), claimed("2026-12-27T09:00:06Z")), "body /error")
}

func tokenRow(id, prefix, token string) ComparisonChange {
	sum := sha256.Sum256([]byte(token))
	return ComparisonChange{Table: "agent_tokens", Op: "INSERT", New: row("id", id, "prefix", prefix, "token_hash", `\x`+hex.EncodeToString(sum[:]))}
}

// A personal token is random, and its prefix and its hash with it. The pair of tokens the two sides
// answered pairs their prefixes and hashes too, so a row that holds another token's still shows.
func TestATokensPrefixAndHashMatchOnlyWhereTheTokenItselfDoes(t *testing.T) {
	t.Parallel()
	rest := strings.Repeat("r", 35)
	baseToken, headToken, otherToken := "dsp_smo791x7"+rest, "dsp_JRWr2U_X"+rest, "dsp_c-mU3Jw5"+rest
	const baseID, headID = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
	shapes := map[string]ComparisonTable{"agent_tokens": {Name: "agent_tokens", Key: []string{"id"}}}
	created := func(token string) answer {
		return jsonAnswer(201, `{"prefix":"`+token[4:12]+`","token":"`+token+`"}`)
	}
	run := onePlainRequest()
	run.pairTokens(created(baseToken), created(headToken))
	namedOnly(t, run.rows(0, shapes, []ComparisonChange{tokenRow(baseID, baseToken[4:12], baseToken)}, []ComparisonChange{tokenRow(headID, headToken[4:12], headToken)}))
	namedOnly(t, run.answers(0, created(baseToken), created(headToken)))
	namedOnly(t, run.answers(0, jsonAnswer(200, `{"items":[{"prefix":"smo791x7"}]}`), jsonAnswer(200, `{"items":[{"prefix":"JRWr2U_X"}]}`)))
	namedOnly(t, run.answers(0, jsonAnswer(200, `{"items":[{"prefix":"smo791x7"}]}`), jsonAnswer(200, `{"items":[{"prefix":"c-mU3Jw5"}]}`)), "body /items/0/prefix")

	wrong := onePlainRequest()
	wrong.pairTokens(created(baseToken), created(headToken))
	namedOnly(t, wrong.rows(0, shapes, []ComparisonChange{tokenRow(baseID, baseToken[4:12], baseToken)}, []ComparisonChange{tokenRow(headID, headToken[4:12], otherToken)}),
		"table agent_tokens column token_hash")
	unseen := onePlainRequest()
	namedOnly(t, unseen.rows(0, shapes, []ComparisonChange{tokenRow(baseID, baseToken[4:12], baseToken)}, []ComparisonChange{tokenRow(headID, headToken[4:12], headToken)}),
		"table agent_tokens column prefix", "table agent_tokens column token_hash")
}

func sealedMap(t *testing.T, key, aad []byte, state string) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return `"qm3.` + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, []byte(state), aad)) + `"`
}

// The question map's ETag seals what the answer was read at under a random nonce, so it differs on
// every answer. The comparer compares the authenticated state the runner opened, and never treats
// an unopened sealed tag as equal.
func TestAQuestionMapsTagIsOpenedAndWhatItHoldsCompared(t *testing.T) {
	t.Parallel()
	key := fixtureQuestionMapKey()
	aad := []byte("trees=true\nkind=\"artifact\"\n")
	const document = "b719d43c-110a-4abc-87b2-602d56cde614"
	tagged := func(state string) answer {
		answered := jsonAnswer(200, `{"questions":[]}`)
		tag := sealedMap(t, key, aad, state)
		plain, err := OpenQuestionMapTag(key, aad, tag)
		if err != nil {
			t.Fatal(err)
		}
		opened, err := decodeJSON(plain)
		if err != nil {
			t.Fatal(err)
		}
		answered.Header.Set("ETag", tag)
		answered.questionMap = opened
		return answered
	}
	run := onePlainRequest()
	namedOnly(t, run.answers(0, tagged(`{"d":"`+document+`","dr":4}`), tagged(`{"d":"`+document+`","dr":4}`)))
	namedOnly(t, run.answers(0, tagged(`{"d":"`+document+`","dr":4}`), tagged(`{"d":"`+document+`","dr":5}`)), "header Etag")
	unopened := jsonAnswer(200, `{"questions":[]}`)
	unopened.Header.Set("ETag", `"qm3.AAAA"`)
	namedOnly(t, run.answers(0, tagged(`{"d":"`+document+`","dr":4}`), unopened), "header Etag")
	namedOnly(t, run.answers(0, unopened, unopened), "header Etag")
}

// An event feed's ETag digests its issue's created_at, which the page need not show: two pages of
// the same bytes then carry two tags, each side's own, which pair as ids do. Any other route's
// answers of the same bytes must carry one tag.
func TestATagThatDigestsMoreThanTheBodyShowsPairsOnlyOnTheRoutesThatDigestIt(t *testing.T) {
	t.Parallel()
	const first, second, third = `"d4f1e37a1035c27a45613e0ccb8e90bde5c2d66dcccbc5e2791399841fff5100"`,
		`"fea1a82974fd58c8d68e570c4163d8ff6b416f98e35ab6bdd60dd2b487501a22"`, `"0011a82974fd58c8d68e570c4163d8ff6b416f98e35ab6bdd60dd2b487501a22"`
	page := func(tag string) answer {
		answered := jsonAnswer(200, `{"items":[],"total":7}`)
		answered.Header.Set("ETag", tag)
		return answered
	}
	for route := range tagsPastTheBody {
		run := onePlainRequest()
		run.route = route
		namedOnly(t, run.answers(0, page(first), page(second)))
		namedOnly(t, run.answers(0, page(first), page(third)), "header Etag")
	}
	run := onePlainRequest()
	run.route = "GET /api/v2/asks"
	namedOnly(t, run.answers(0, page(`"1111e37a1035c27a45613e0ccb8e90bde5c2d66dcccbc5e2791399841fff5100"`),
		page(`"2222e37a1035c27a45613e0ccb8e90bde5c2d66dcccbc5e2791399841fff5100"`)), "header Etag")
}

// Only the value of a left-out field is left out: a side that stops sending it, sends it another number
// of times or sends it as another JSON kind differs, wherever the field is.
func TestALeftOutFieldIsStillHeldToItsPresenceItsCountAndItsKind(t *testing.T) {
	t.Parallel()
	const validity, accept = "X-Dispatch-Snippet-Validity-Ms", "Sec-Websocket-Accept"
	header := func(name string, values ...string) http.Header {
		if len(values) == 0 {
			return http.Header{}
		}
		return http.Header{name: values}
	}
	for _, tc := range []struct {
		name        string
		left, right http.Header
		want        []string
	}{
		{"a header the head stopped sending", header(validity, "86399971"), header(validity), []string{"header " + validity}},
		{"a header the head began to send", header(accept), header(accept, "bLelCffYmGaYeNUDEG2VShNALhE="), []string{"header " + accept}},
		{"a header sent twice", header(validity, "86399971"), header(validity, "86399971", "86399971"), []string{"header " + validity}},
		{"a header that is no number", header(validity, "86399971"), header(validity, "soon"), []string{"header " + validity}},
		{"the date, which every answer carries", header("Date", "Sun, 27 Dec 2026 10:00:00 GMT"), header("Date"), []string{"header Date"}},
		{"a trace header, which a side may omit", header("Traceparent", "00-aaaa-01"), header("Traceparent"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left, right := jsonAnswer(200, `{}`), jsonAnswer(200, `{}`)
			left.Header, right.Header = tc.left, tc.right
			namedOnly(t, onePlainRequest().answers(0, left, right), tc.want...)
		})
	}
	for _, tc := range []struct{ name, left, right, want string }{
		{"a member the head dropped", `{"took_ms":169}`, `{}`, "body /took_ms"},
		{"a member the head added", `{}`, `{"took_ms":169}`, "body /took_ms"},
		{"a number turned null", `{"read_ms":1}`, `{"read_ms":null}`, "body /read_ms"},
		{"a number turned text", `{"asks":[{"age_seconds":887}]}`, `{"asks":[{"age_seconds":"887"}]}`, "body /asks/0/age_seconds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, onePlainRequest().answers(0, jsonAnswer(200, tc.left), jsonAnswer(200, tc.right)), tc.want)
		})
	}
	t.Run("an envelope's publish moment", func(t *testing.T) {
		t.Parallel()
		envelope := func(text string) Published {
			return Published{Outbox: []json.RawMessage{json.RawMessage(text)}}
		}
		namedOnly(t, onePlainRequest().published(0, envelope(`{"issued_at":1798365600000}`), envelope(`{}`)), "published outbox /0/issued_at")
		namedOnly(t, onePlainRequest().published(0, envelope(`{"issued_at":1798365600000}`), envelope(`{"issued_at":null}`)), "published outbox /0/issued_at")
	})
	call := func(fields ...any) []any { return []any{row(fields...)} }
	for _, tc := range []struct {
		name, table string
		left, right map[string]any
		want        string
	}{
		{"a column turned null", "near_copy_checks", row("read_ms", 3), row("read_ms", nil), "table near_copy_checks column read_ms"},
		{"a column the head lacks", "search_records", row("total_us", 174430), row(), "table search_records column total_us"},
		{"a member of a column the head dropped", "ask_rewrites", row("calls", call("elapsed_ms", 5, "queued_ms", 0)), row("calls", call("elapsed_ms", 6)), "table ask_rewrites column calls"},
		{"a member of a column turned null", "search_records", row("steps", call("us", 5)), row("steps", call("us", nil)), "table search_records column steps"},
		{"a transaction id gone from a segmented column", "search_coverage_issues", row("inputs", "1798365600.0:ACME-1:771:-:-:dd44:t"),
			row("inputs", "1798365600.0:ACME-1:-:-:-:dd44:t"), "table search_coverage_issues column inputs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shapes := map[string]ComparisonTable{tc.table: {Name: tc.table, Key: []string{"id"}}}
			tc.left["id"], tc.right["id"] = "one", "one"
			namedOnly(t, onePlainRequest().rows(0, shapes, []ComparisonChange{{Table: tc.table, Op: "INSERT", New: tc.left}},
				[]ComparisonChange{{Table: tc.table, Op: "INSERT", New: tc.right}}), tc.want)
		})
	}
	t.Run("a column an update turned null", func(t *testing.T) {
		t.Parallel()
		shapes := map[string]ComparisonTable{"search_term_totals": {Name: "search_term_totals", Key: []string{"project_key"}}}
		was := row("project_key", "ACME", "snapshot", "700:701:")
		namedOnly(t, onePlainRequest().rows(0, shapes,
			[]ComparisonChange{{Table: "search_term_totals", Op: "UPDATE", Old: was, New: row("project_key", "ACME", "snapshot", "771:772:")}},
			[]ComparisonChange{{Table: "search_term_totals", Op: "UPDATE", Old: was, New: row("project_key", "ACME", "snapshot", nil)}}),
			"table search_term_totals column snapshot")
	})
}
