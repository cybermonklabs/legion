package linequery_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
)

const nativeStream = "KV_envoy_context_records"

func fanOutNativeDay(t *testing.T) {
	t.Run("live account reads", fanOutNativeLive)
	t.Run("recorded answer classes", fanOutNativeAnswers)
	t.Run("seven candidate days", fanOutNativeBoundaries)
	t.Run("terminal and gap rules", fanOutNativeTiming)
}

func nativeTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func nativeAnswer(leader string, heads bool) json.RawMessage {
	subjects := "{}"
	if heads {
		subjects = `{"$KV.envoy_context_records.h.session.context":1}`
	}
	return json.RawMessage(fmt.Sprintf(`{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":%q},"state":{"subjects":%s}}`, leader, subjects))
}

func nativeRow(id, at string, response json.RawMessage) linequery.NativeRead {
	var body struct {
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	if err := json.Unmarshal(response, &body); err != nil {
		panic(err)
	}
	n := len(body.State.Subjects)
	return linequery.NativeRead{
		ReadID: id, Kind: "ordinary", StartedAt: nativeTime(at), CompletedAt: nativeTime(at),
		Mode: "static", Account: "$G", StoreAccount: "$G", StoreAccounts: []string{"$G"},
		ReaderAccounts: map[string]string{}, Result: "response", MatchedHeads: &n, Response: response,
	}
}

func nativeInput(start, end string, rows []linequery.NativeRead) linequery.Input {
	return linequery.Input{WindowStart: nativeTime(start), WindowEnd: nativeTime(end), NativeReads: rows}
}

func nativeOneDay(rows []linequery.NativeRead) linequery.Input {
	return nativeInput("2026-12-04T00:00:00Z", "2026-12-05T00:00:00Z", rows)
}

func nativeCleanRows() []linequery.NativeRead {
	return []linequery.NativeRead{
		nativeRow("lookback", "2026-12-01T00:00:00Z", nativeAnswer("fixture", false)),
		nativeRow("middle", "2026-12-03T00:00:00Z", nativeAnswer("fixture", false)),
		nativeRow("last ordinary", "2026-12-04T23:59:00Z", nativeAnswer("fixture", false)),
	}
}

func nativeTerminal(rows []linequery.NativeRead) []linequery.NativeRead {
	out := append([]linequery.NativeRead(nil), rows...)
	for i := range out {
		out[i].ReadID = "terminal"
		out[i].Kind = "terminal"
		out[i].Day = "2026-12-04"
		out[i].StartedAt = nativeTime("2026-12-05T00:00:00Z")
		out[i].CompletedAt = nativeTime("2026-12-05T00:00:01Z")
	}
	return out
}

// nativeOrdinary is answer as one ordinary observation started at at.
func nativeOrdinary(answer []linequery.NativeRead, at string) []linequery.NativeRead {
	out := append([]linequery.NativeRead(nil), answer...)
	for i := range out {
		out[i].ReadID, out[i].Kind, out[i].Day = "answer class", "ordinary", ""
		out[i].StartedAt = nativeTime(at)
		out[i].CompletedAt = out[i].StartedAt.Add(time.Second)
	}
	return out
}

func nativeCleanTerminal() []linequery.NativeRead {
	return nativeTerminal([]linequery.NativeRead{nativeRow("", "2026-12-05T00:00:00Z", nativeAnswer("fixture", false))})
}

// The feeds of one answer: as the day's terminal observation; as one ordinary observation between
// accepted no-head reads less than 72 hours apart; and as the one ordinary observation in the
// 84 hours between two accepted reads, which shortens that gap below 72 hours only where it is
// accepted.
func nativeAsTerminal(answer []linequery.NativeRead) linequery.Input {
	return nativeOneDay(append(nativeCleanRows(), nativeTerminal(answer)...))
}

func nativeBetweenReads(answer []linequery.NativeRead) linequery.Input {
	rows := append(nativeCleanRows(), nativeOrdinary(answer, "2026-12-03T12:00:00Z")...)
	return nativeOneDay(append(rows, nativeCleanTerminal()...))
}

func nativeAcrossGap(answer []linequery.NativeRead) linequery.Input {
	rows := []linequery.NativeRead{nativeRow("before the gap", "2026-12-01T00:00:00Z", nativeAnswer("fixture", false))}
	rows = append(rows, nativeOrdinary(answer, "2026-12-02T12:00:00Z")...)
	rows = append(rows,
		nativeRow("after the gap", "2026-12-04T12:00:00Z", nativeAnswer("fixture", false)),
		nativeRow("last ordinary", "2026-12-04T23:59:00Z", nativeAnswer("fixture", false)))
	return nativeOneDay(append(rows, nativeCleanTerminal()...))
}

// nativeCheck runs each feed of rows. A terminal observation or a lone ordinary one across a gap
// flags its day unless it is accepted with no head, so both want unaccepted and the controls run
// on both; between accepted reads only a head flags the day.
func nativeCheck(t *testing.T, name string, rows []linequery.NativeRead, unaccepted, head bool, controls []control) {
	t.Helper()
	want := func(flagged bool) []string {
		if flagged {
			return nativeFlagged
		}
		return nativeClear
	}
	runCases(t, "native_day_flags.sql", []queryCase{
		{name: name + "/terminal", in: nativeAsTerminal(rows), want: want(unaccepted), controls: controls},
		{name: name + "/ordinary", in: nativeBetweenReads(rows), want: want(head)},
		{name: name + "/ordinary alone across a gap", in: nativeAcrossGap(rows), want: want(unaccepted), controls: controls},
	})
}

var (
	nativeClear            = []string{`{"day":"2026-12-04","native":false}`}
	nativeFlagged          = []string{`{"day":"2026-12-04","native":true}`}
	nativeUnreadAsEmpty    = control{"treat unread requests as no head", []edit{{"result = 'response' AND response->>'$.config.name' = 'KV_envoy_context_records'", "(result <> 'response' OR response->>'$.config.name' = 'KV_envoy_context_records')"}, {"json_type(response, '$.cluster.leader') = 'VARCHAR' AND response->>'$.cluster.leader' <> ''", "true"}, {"(response->'$.error') IS NULL", "(result <> 'response' OR (response->'$.error') IS NULL)"}, {"json_type(response, '$.state') = 'OBJECT'", "(result <> 'response' OR json_type(response, '$.state') = 'OBJECT')"}}}
	nativeEitherSuccess    = control{"accept either success as unique placement", []edit{{"successes = 1 AND not_found = 1", "successes >= 1"}}}
	nativeStaticPair       = control{"treat static absence as an incomplete pair", []edit{{"SELECT read_id, kind, day,", "SELECT read_id, kind, day, min(mode) AS mode,"}, {"NOT paired AND candidates = 1", "NOT paired AND mode <> 'static' AND candidates = 1"}}}
	nativeLeaderlessEmpty  = control{"accept leaderless success as empty", []edit{{"response->>'$.cluster.leader' <> ''", "true"}}}
	native404Leader        = control{"require a leader on stream-not-found", []edit{{"try_cast(response->>'$.error.err_code' AS INTEGER) = 10059", "try_cast(response->>'$.error.err_code' AS INTEGER) = 10059 AND coalesce(response->>'$.cluster.leader', '') <> ''"}}}
	nativeAnyStore404      = control{"accept single-connection absence in any store", []edit{{"single_store_reached OR bucket_store = store_account", "true"}}}
	nativeNonStatic404     = control{"flag every non-static single-connection absence", []edit{{"SELECT read_id, kind, day,", "SELECT read_id, kind, day, min(mode) AS mode,"}, {"single_store_reached OR bucket_store = store_account", "mode = 'static' AND (single_store_reached OR bucket_store = store_account)"}}}
	nativeRequirePlacement = control{"require declared placement for single-connection absence", []edit{{"single_store_reached OR bucket_store = store_account", "bucket_store = store_account"}}}
	nativeSoleStore404     = control{"accept single-connection absence only from a sole store", []edit{{"single_store_reached OR bucket_store = store_account", "single_store_reached"}}}
	nativeFirstReaderPair  = control{"start paired mode when the first reader exists", []edit{{"coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL AND nullif(reader_accounts->>'$.Store', '') IS NOT NULL, false)\n            AND list_contains(store_accounts, 'JETSTREAM') AND list_contains(store_accounts, 'Store')", "coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL, false)"}}}
	nativeUntypedLeader    = control{"read a success whose cluster.leader is no string", []edit{{"json_type(response, '$.cluster.leader') = 'VARCHAR' AND ", ""}}}
	nativeUntypedState     = control{"read a success whose state is no object", []edit{{"\n            AND json_type(response, '$.state') = 'OBJECT'", ""}}}
	nativeUntypedSubjects  = control{"read a success whose state.subjects is no object", []edit{{"\n            AND coalesce(json_type(response, '$.state.subjects'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeUntypedErrCode   = control{"read an err_code that is no number", []edit{{"json_type(response, '$.error.err_code') = 'UBIGINT'\n            AND ", ""}}}
)

func fanOutNativeAnswers(t *testing.T) {
	missing := json.RawMessage(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`)
	static := nativeRow("answer", "2026-12-03T12:00:00Z", missing)
	single := static
	single.Mode, single.Account, single.StoreAccount = "single", "CLIENTS", "JETSTREAM"
	single.StoreAccounts, single.BucketStore = []string{"JETSTREAM"}, "JETSTREAM"
	noPlacement := single
	noPlacement.BucketStore = ""
	onlyReader := noPlacement
	onlyReader.Account = "READER_JETSTREAM"
	onlyReader.ReaderAccounts = map[string]string{"JETSTREAM": "READER_JETSTREAM"}
	wrongStore := single
	wrongStore.StoreAccounts, wrongStore.BucketStore = []string{"JETSTREAM", "Store"}, "Store"
	twoStoresNoPlacement := wrongStore
	twoStoresNoPlacement.BucketStore = ""
	declaredReached := wrongStore
	declaredReached.BucketStore = "JETSTREAM"
	leaderless := nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("", false))
	omitted := nativeRow("answer", "2026-12-03T12:00:00Z", json.RawMessage(`{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{}}`))
	unread := static
	unread.Result, unread.Response, unread.MatchedHeads = "no_responders", nil, nil
	// malformed is a decoded response that holds none of schemas.md's forms.
	malformed := func(row linequery.NativeRead, response string) []linequery.NativeRead {
		row.Response, row.MatchedHeads = json.RawMessage(response), nil
		return []linequery.NativeRead{row}
	}
	pairMissing := static
	pairMissing.Mode, pairMissing.Account, pairMissing.StoreAccount = "paired", "READER_JETSTREAM", "JETSTREAM"
	pairMissing.StoreAccounts = []string{"JETSTREAM", "Store"}
	pairMissing.ReaderAccounts = map[string]string{"JETSTREAM": "READER_JETSTREAM", "Store": "READER_STORE"}
	pairedAPIError := pairMissing
	pairedAPIError.Response = json.RawMessage(`{"error":{"code":503,"err_code":10008,"description":"temporarily unavailable"}}`)
	pairedOther := pairMissing
	pairedOther.Account, pairedOther.StoreAccount = "READER_STORE", "Store"
	alternateReader := pairedOther
	alternateReader.Account = "STORE_DIAGNOSTICS"
	alternateReader.ReaderAccounts = map[string]string{"JETSTREAM": "READER_JETSTREAM", "Store": "STORE_DIAGNOSTICS"}
	alternateFirst := pairMissing
	alternateFirst.ReaderAccounts = alternateReader.ReaderAccounts
	type answerClass struct {
		name             string
		rows             []linequery.NativeRead
		unaccepted, head bool
		controls         []control
	}
	cases := []answerClass{
		{"static 10059 without cluster", []linequery.NativeRead{static}, false, false, []control{nativeStaticPair, native404Leader}},
		{"empty subjects with leader", []linequery.NativeRead{nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("fixture", false))}, false, false, nil},
		{"omitted subjects with leader", []linequery.NativeRead{omitted}, false, false, nil},
		{"head with leader", []linequery.NativeRead{nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("fixture", true))}, true, true, nil},
		{"leaderless success", []linequery.NativeRead{leaderless}, true, false, []control{nativeLeaderlessEmpty}},
		{"no import unread", []linequery.NativeRead{unread}, true, false, []control{nativeUnreadAsEmpty}},
		{"CLIENTS correct declared store absent", []linequery.NativeRead{single}, false, false, []control{nativeNonStatic404}},
		{"CLIENTS correct declared store empty", []linequery.NativeRead{func() linequery.NativeRead { r := single; r.Response = nativeAnswer("fixture", false); return r }()}, false, false, nil},
		{"single store without placement", []linequery.NativeRead{noPlacement}, false, false, []control{nativeRequirePlacement}},
		{"JETSTREAM-only reader declaration", []linequery.NativeRead{onlyReader}, false, false, []control{nativeFirstReaderPair}},
		{"wrong reached store with head elsewhere", []linequery.NativeRead{wrongStore}, true, false, []control{nativeAnyStore404}},
		{"two stores without placement", []linequery.NativeRead{twoStoresNoPlacement}, true, false, []control{nativeAnyStore404}},
		{"two stores with the bucket declared in the reached store", []linequery.NativeRead{declaredReached}, false, false, []control{nativeSoleStore404}},
		{"paired candidate missing", []linequery.NativeRead{pairMissing}, true, false, nil},
		{"paired API error", []linequery.NativeRead{pairedAPIError, pairedOther}, true, false, nil},
		{"declared Store reader name", []linequery.NativeRead{alternateFirst, alternateReader}, false, false, nil},
		{"decoded success with a number cluster.leader", malformed(omitted, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":5},"state":{"subjects":{}}}`), true, false, []control{nativeUntypedLeader}},
		{"decoded success with state null", malformed(omitted, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":null}`), true, false, []control{nativeUntypedState}},
		{"decoded success with no state", malformed(omitted, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"}}`), true, false, []control{nativeUntypedState}},
		{"decoded success with a string state.subjects", malformed(omitted, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":"$KV.envoy_context_records.h.session.context"}}`), true, false, []control{nativeUntypedSubjects}},
		{"decoded success with an array state.subjects holding a head", malformed(omitted, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":["$KV.envoy_context_records.h.session.context"]}}`), true, false, []control{nativeUntypedSubjects}},
		{"decoded 10059 with a string err_code", malformed(static, `{"error":{"code":404,"err_code":"10059","description":"stream not found"}}`), true, false, []control{nativeUntypedErrCode}},
	}
	for _, result := range []string{"timeout", "refused", "malformed"} {
		r := unread
		r.Result = result
		cases = append(cases, answerClass{result, []linequery.NativeRead{r}, true, false, nil})
	}
	for _, c := range cases {
		nativeCheck(t, c.name, c.rows, c.unaccepted, c.head, c.controls)
	}
}
