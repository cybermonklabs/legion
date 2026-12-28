package linequery_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
)

const nativeStream = "KV_envoy_context_records"

var nativeReaderAccounts = map[string]string{"JETSTREAM": "READER_JETSTREAM", "Store": "READER_STORE"}

func nativeReaders(stores ...string) map[string]string {
	readers := make(map[string]string, len(stores))
	for _, store := range stores {
		readers[store] = nativeReaderAccounts[store]
	}
	return readers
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
	return linequery.NativeRead{
		ReadID: id, Kind: "ordinary", StartedAt: nativeTime(at), CompletedAt: nativeTime(at),
		Mode: "static", Account: "$G", StoreAccount: "$G", StoreAccounts: []string{"$G"},
		ReaderAccounts: map[string]string{}, Result: "response", Response: response,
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

func nativeWant(flagged bool) []string {
	if flagged {
		return nativeFlagged
	}
	return nativeClear
}

func nativeCheck(t *testing.T, name string, rows []linequery.NativeRead, unaccepted, head bool, controls []control) {
	t.Helper()
	runCases(t, "native_day_flags.sql", []queryCase{
		{name: name + "/terminal", in: nativeAsTerminal(rows), want: nativeWant(unaccepted), controls: controls},
		{name: name + "/ordinary", in: nativeBetweenReads(rows), want: nativeWant(head)},
		{name: name + "/ordinary alone across a gap", in: nativeAcrossGap(rows), want: nativeWant(unaccepted), controls: controls},
	})
}

var (
	nativeClear             = []string{`{"day":"2026-12-04","native":false}`}
	nativeFlagged           = []string{`{"day":"2026-12-04","native":true}`}
	nativeUnreadAsEmpty     = control{"treat unread requests as no head", []edit{{"coalesce(well_formed AND response->>'$.config.name'", "coalesce(result <> 'response' OR well_formed AND response->>'$.config.name'"}}}
	nativeEitherSuccess     = control{"accept either success as unique placement", []edit{{"successes = 1 AND not_found = 1", "successes >= 1"}}}
	nativeStaticPair        = control{"treat static absence as an incomplete pair", []edit{{"SELECT read_id, kind, day,", "SELECT read_id, kind, day, min(mode) AS mode,"}, {"not_found = 1 AND (single_store_reached OR bucket_store = store_account)", "not_found = 1 AND mode <> 'static' AND (single_store_reached OR bucket_store = store_account)"}}}
	nativeLeaderlessEmpty   = control{"accept leaderless success as empty", []edit{{"response->>'$.cluster.leader' <> ''", "true"}}}
	native404Leader         = control{"require a leader on stream-not-found", []edit{{"try_cast(response->>'$.error.err_code' AS BIGINT) = 10059", "try_cast(response->>'$.error.err_code' AS BIGINT) = 10059 AND coalesce(response->>'$.cluster.leader', '') <> ''"}}}
	nativeAnyStore404       = control{"accept single-connection absence in any store", []edit{{"single_store_reached OR bucket_store = store_account", "true"}}}
	nativeNonStatic404      = control{"flag every non-static single-connection absence", []edit{{"SELECT read_id, kind, day,", "SELECT read_id, kind, day, min(mode) AS mode,"}, {"single_store_reached OR bucket_store = store_account", "mode = 'static' AND (single_store_reached OR bucket_store = store_account)"}}}
	nativeRequirePlacement  = control{"require declared placement for single-connection absence", []edit{{"single_store_reached OR bucket_store = store_account", "bucket_store = store_account"}}}
	nativeSoleStore404      = control{"accept single-connection absence only from a sole store", []edit{{"single_store_reached OR bucket_store = store_account", "single_store_reached"}}}
	nativePairByReaders     = control{"start paired mode when both readers exist, before Store is a store account", []edit{{" AND list_contains(store_accounts, 'Store') AS paired", " AS paired"}}}
	nativeFirstReaderPair   = control{"start paired mode when the first reader exists", []edit{{"coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL AND nullif(reader_accounts->>'$.Store', '') IS NOT NULL, false)\n            AND list_contains(store_accounts, 'JETSTREAM') AND list_contains(store_accounts, 'Store')", "coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL, false)"}}}
	nativeLastOrdinary      = control{"use the last ordinary read instead of the terminal head", []edit{{"bool_or(accepted AND heads > 0) AS has_head", "bool_or(accepted AND heads > 0 AND kind = 'ordinary') AS has_head"}}}
	nativeUncheckedNotFound = control{"read stream-not-found without the type check of each field", []edit{{"coalesce(well_formed AND try_cast(", "coalesce(result = 'response' AND try_cast("}}}
	nativeUntypedName       = control{"read an answer whose config.name is no string", []edit{{"\n            AND coalesce(json_type(response, '$.config.name'), 'VARCHAR') = 'VARCHAR'", ""}}}
	nativeUntypedLeader     = control{"read an answer whose cluster.leader is no string", []edit{{"\n            AND coalesce(json_type(response, '$.cluster.leader'), 'VARCHAR') = 'VARCHAR'", ""}}}
	nativeUntypedState      = control{"read an answer whose state is no object", []edit{{"\n            AND coalesce(json_type(response, '$.state'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeStatelessSuccess  = control{"read a success with no state", []edit{{"\n            AND json_type(response, '$.state') IS NOT NULL", ""}}}
	nativeUntypedSubjects   = control{"read an answer whose state.subjects is no object", []edit{{"\n            AND coalesce(json_type(response, '$.state.subjects'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeUntypedErrCode    = control{"read an err_code that is no integer", []edit{{"\n            AND coalesce(json_type(response, '$.error.err_code'), 'UBIGINT') IN ('UBIGINT', 'BIGINT')", ""}}}

	nativeMissing         = nativeRow("answer", "2026-12-03T12:00:00Z", json.RawMessage(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`))
	nativeOmittedSubjects = nativeRow("answer", "2026-12-03T12:00:00Z", json.RawMessage(`{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{}}`))
)

type nativeAnswerClass struct {
	name             string
	rows             []linequery.NativeRead
	unaccepted, head bool
	controls         []control
}

func nativeCheckClasses(t *testing.T, classes []nativeAnswerClass) {
	t.Helper()
	for _, c := range classes {
		nativeCheck(t, c.name, c.rows, c.unaccepted, c.head, c.controls)
	}
}

func nativeUnread(result string) linequery.NativeRead {
	r := nativeMissing
	r.Result, r.Response = result, nil
	return r
}

func TestTheFanOutNumbersOfNativeDayRecordedAnswerClasses(t *testing.T) {
	single := nativeMissing
	single.Mode, single.Account, single.StoreAccount = "single", "CLIENTS", "JETSTREAM"
	single.StoreAccounts, single.BucketStore = []string{"JETSTREAM"}, "JETSTREAM"
	noPlacement := single
	noPlacement.BucketStore = ""
	onlyReader := noPlacement
	onlyReader.ReaderAccounts = nativeReaders("JETSTREAM")
	onlyReader.Account = onlyReader.ReaderAccounts["JETSTREAM"]
	oneStoreTwoReaders := onlyReader
	oneStoreTwoReaders.ReaderAccounts = nativeReaders("JETSTREAM", "Store")
	wrongStore := single
	wrongStore.StoreAccounts, wrongStore.BucketStore = []string{"JETSTREAM", "Store"}, "Store"
	twoStoresNoPlacement := wrongStore
	twoStoresNoPlacement.BucketStore = ""
	declaredReached := wrongStore
	declaredReached.BucketStore = "JETSTREAM"
	leaderless := nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("", false))
	pairMissing := nativeMissing
	pairMissing.Mode, pairMissing.StoreAccount = "paired", "JETSTREAM"
	pairMissing.StoreAccounts, pairMissing.ReaderAccounts = []string{"JETSTREAM", "Store"}, nativeReaders("JETSTREAM", "Store")
	pairMissing.Account = pairMissing.ReaderAccounts["JETSTREAM"]
	pairedAPIError := pairMissing
	pairedAPIError.Response = json.RawMessage(`{"error":{"code":503,"err_code":10008,"description":"temporarily unavailable"}}`)
	pairedOther := pairMissing
	pairedOther.Account, pairedOther.StoreAccount = pairMissing.ReaderAccounts["Store"], "Store"
	alternateReader := pairedOther
	alternateReader.Account = "STORE_DIAGNOSTICS"
	alternateReader.ReaderAccounts = nativeReaders("JETSTREAM")
	alternateReader.ReaderAccounts["Store"] = alternateReader.Account
	alternateFirst := pairMissing
	alternateFirst.ReaderAccounts = alternateReader.ReaderAccounts
	nativeCheckClasses(t, []nativeAnswerClass{
		{"static 10059 without cluster", []linequery.NativeRead{nativeMissing}, false, false, []control{nativeStaticPair, native404Leader}},
		{"empty subjects with leader", []linequery.NativeRead{nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("fixture", false))}, false, false, nil},
		{"omitted subjects with leader", []linequery.NativeRead{nativeOmittedSubjects}, false, false, nil},
		{"head with leader", []linequery.NativeRead{nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("fixture", true))}, true, true, nil},
		{"leaderless success", []linequery.NativeRead{leaderless}, true, false, []control{nativeLeaderlessEmpty}},
		{"no import unread", []linequery.NativeRead{nativeUnread("no_responders")}, true, false, []control{nativeUnreadAsEmpty}},
		{"CLIENTS correct declared store absent", []linequery.NativeRead{single}, false, false, []control{nativeNonStatic404}},
		{"CLIENTS correct declared store empty", []linequery.NativeRead{func() linequery.NativeRead { r := single; r.Response = nativeAnswer("fixture", false); return r }()}, false, false, nil},
		{"single store without placement", []linequery.NativeRead{noPlacement}, false, false, []control{nativeRequirePlacement}},
		{"JETSTREAM-only reader declaration", []linequery.NativeRead{onlyReader}, false, false, []control{nativeFirstReaderPair}},
		{"both readers declared while JETSTREAM is the only store account", []linequery.NativeRead{oneStoreTwoReaders}, false, false, []control{nativePairByReaders}},
		{"wrong reached store with head elsewhere", []linequery.NativeRead{wrongStore}, true, false, []control{nativeAnyStore404}},
		{"two stores without placement", []linequery.NativeRead{twoStoresNoPlacement}, true, false, []control{nativeAnyStore404}},
		{"two stores with the bucket declared in the reached store", []linequery.NativeRead{declaredReached}, false, false, []control{nativeSoleStore404}},
		{"paired candidate missing", []linequery.NativeRead{pairMissing}, true, false, nil},
		{"paired API error", []linequery.NativeRead{pairedAPIError, pairedOther}, true, false, nil},
		{"declared Store reader name", []linequery.NativeRead{alternateFirst, alternateReader}, false, false, nil},
	})
}

func TestTheFanOutNumbersOfNativeDayUnreadableAnswerClasses(t *testing.T) {
	malformed := func(row linequery.NativeRead, response string) []linequery.NativeRead {
		row.Response = json.RawMessage(response)
		return []linequery.NativeRead{row}
	}
	nativeCheckClasses(t, []nativeAnswerClass{
		{"decoded success with a number cluster.leader", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":5},"state":{"subjects":{}}}`), true, false, []control{nativeUntypedLeader}},
		{"decoded success with state null", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":null}`), true, false, []control{nativeUntypedState}},
		{"decoded success with no state", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"}}`), true, false, []control{nativeStatelessSuccess}},
		{"decoded success with a string state.subjects", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":"$KV.envoy_context_records.h.session.context"}}`), true, false, []control{nativeUntypedSubjects}},
		{"decoded success with an array state.subjects holding a head", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":["$KV.envoy_context_records.h.session.context"]}}`), true, false, []control{nativeUntypedSubjects}},
		{"decoded 10059 with a string err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":"10059","description":"stream not found"}}`), true, false, []control{nativeUntypedErrCode}},
		{"decoded 10059 with a near-miss decimal err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059.0000000000001,"description":"stream not found"}}`), true, false, []control{nativeUntypedErrCode}},
		{"decoded 10059 with an exponent err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059e0,"description":"stream not found"}}`), true, false, []control{nativeUntypedErrCode}},
		{"decoded 10059 with a number config.name", malformed(nativeMissing, `{"config":{"name":5},"error":{"code":404,"err_code":10059,"description":"stream not found"}}`), true, false, []control{nativeUntypedName}},
		{"decoded 10059 with a string state", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059,"description":"stream not found"},"state":"malformed"}`), true, false, []control{nativeUncheckedNotFound, nativeUntypedState}},
		{"timeout", []linequery.NativeRead{nativeUnread("timeout")}, true, false, nil},
		{"refused", []linequery.NativeRead{nativeUnread("refused")}, true, false, nil},
		{"malformed", []linequery.NativeRead{nativeUnread("malformed")}, true, false, nil},
	})
}
