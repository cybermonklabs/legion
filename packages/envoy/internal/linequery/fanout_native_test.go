package linequery_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const nativeStream = "KV_envoy_context_records"

func nativePairStores() []string {
	return []string{natslayout.JetStreamAccount, natslayout.StoreAccount}
}

func nativeReaders(stores ...string) map[string]string {
	readers := make(map[string]string, len(stores))
	for _, store := range stores {
		readers[store] = natslayout.ReaderAccount(store)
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
		Mode: "static", Account: natslayout.SourceGlobal, StoreAccount: natslayout.SourceGlobal, StoreAccounts: []string{natslayout.SourceGlobal},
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

func nativeSpan(row *linequery.NativeRead, start time.Time) {
	if !row.StartedAt.IsZero() {
		row.StartedAt = start
	}
	if !row.CompletedAt.IsZero() {
		row.CompletedAt = start.Add(time.Second)
	}
}

func nativeTerminal(rows []linequery.NativeRead) []linequery.NativeRead {
	out := append([]linequery.NativeRead(nil), rows...)
	for i := range out {
		out[i].ReadID = "terminal"
		out[i].Kind = "terminal"
		out[i].Day = "2026-12-04"
		nativeSpan(&out[i], nativeTime("2026-12-05T00:00:00Z"))
	}
	return out
}

func nativeOrdinary(answer []linequery.NativeRead, at string) []linequery.NativeRead {
	out := append([]linequery.NativeRead(nil), answer...)
	for i := range out {
		out[i].ReadID, out[i].Kind, out[i].Day = "answer class", "ordinary", ""
		nativeSpan(&out[i], nativeTime(at))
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

type nativeReading int

const (
	readsNoHead nativeReading = iota
	readsHead
	staysUnread
)

func nativeCheck(t *testing.T, name string, rows []linequery.NativeRead, reading nativeReading, controls []control) {
	t.Helper()
	runCases(t, "native_day_flags.sql", []queryCase{
		{name: name + "/terminal", in: nativeAsTerminal(rows), want: nativeWant(reading != readsNoHead), controls: controls},
		{name: name + "/ordinary", in: nativeBetweenReads(rows), want: nativeWant(reading == readsHead)},
		{name: name + "/ordinary alone across a gap", in: nativeAcrossGap(rows), want: nativeWant(reading != readsNoHead), controls: controls},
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
	nativeFirstReaderPair   = control{"start paired mode when the first reader exists", []edit{{"coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL AND nullif(reader_accounts->>'$.STORE', '') IS NOT NULL, false)\n            AND list_contains(store_accounts, 'JETSTREAM') AND list_contains(store_accounts, 'STORE')", "coalesce(nullif(reader_accounts->>'$.JETSTREAM', '') IS NOT NULL, false)"}}}
	nativePairByReaders     = control{"start paired mode when both readers exist, before STORE is a store account", []edit{{" AND list_contains(store_accounts, 'STORE') AS paired", " AS paired"}}}
	nativeStoreSpelling     = control{"look for the store account Store, a name the declaration does not give", []edit{{"nullif(reader_accounts->>'$.STORE', '')", "nullif(reader_accounts->>'$.Store', '')"}, {"list_contains(store_accounts, 'STORE')", "list_contains(store_accounts, 'Store')"}, {"account = reader_accounts->>'$.STORE'", "account = reader_accounts->>'$.Store'"}}}
	nativeAnyReaderStore    = control{"read a declared reader's row whatever store it names", []edit{{"\n            AND (account IS DISTINCT FROM reader_accounts->>'$.JETSTREAM' OR store_account = 'JETSTREAM')", ""}, {"\n            AND (account IS DISTINCT FROM reader_accounts->>'$.STORE' OR store_account = 'STORE')", ""}}}
	nativeReaderRequired    = control{"leave a row unread whose declaration lacks a reader", []edit{{"account IS DISTINCT FROM reader_accounts->>'$.JETSTREAM'", "account <> reader_accounts->>'$.JETSTREAM'"}, {"account IS DISTINCT FROM reader_accounts->>'$.STORE'", "account <> reader_accounts->>'$.STORE'"}}}
	nativeAnyMode           = control{"read a row whatever its mode", []edit{{"\n            AND CASE WHEN paired THEN mode = 'paired' ELSE mode IN ('static', 'single') END", ""}}}
	nativeHalfPair          = control{"read a pair with one row missing as a single connection", []edit{{"OR (NOT paired AND candidates = 1", "OR (candidates = 1"}}}
	nativeOtherRowAnswers   = control{"let a pair's other row answer for a row without a time", []edit{{"END, false) AS valid_row\n", "END, NULL) AS valid_row\n"}}}
	nativeLastOrdinary      = control{"use the last ordinary read instead of the terminal head", []edit{{"bool_or(accepted AND heads > 0) AS has_head", "bool_or(accepted AND heads > 0 AND kind = 'ordinary') AS has_head"}}}
	nativeUncheckedNotFound = control{"read stream-not-found without the type check of each field", []edit{{"coalesce(well_formed AND try_cast(", "coalesce(result = 'response' AND try_cast("}}}
	nativeUntypedName       = control{"read an answer whose config.name is no string", []edit{{"\n            AND coalesce(json_type(response, '$.config.name'), 'VARCHAR') = 'VARCHAR'", ""}}}
	nativeUntypedConfig     = control{"read an answer whose config is no object", []edit{{"\n            AND coalesce(json_type(response, '$.config'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeUntypedLeader     = control{"read an answer whose cluster.leader is no string", []edit{{"\n            AND coalesce(json_type(response, '$.cluster.leader'), 'VARCHAR') = 'VARCHAR'", ""}}}
	nativeUntypedState      = control{"read an answer whose state is no object", []edit{{"\n            AND coalesce(json_type(response, '$.state'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeStatelessSuccess  = control{"read a success with no state", []edit{{"\n            AND json_type(response, '$.state') IS NOT NULL", ""}}}
	nativeUntypedSubjects   = control{"read an answer whose state.subjects is no object", []edit{{"\n            AND coalesce(json_type(response, '$.state.subjects'), 'OBJECT') = 'OBJECT'", ""}}}
	nativeUntypedCount      = control{"read a subject's count that is no integer", []edit{{"\n            AND coalesce(list_bool_and(list_transform(json_type(response, '$.state.subjects.*'), lambda t: t = 'UBIGINT')), true)", ""}}}
	nativeNegativeCount     = control{"read a subject's count that is negative", []edit{{"lambda t: t = 'UBIGINT'", "lambda t: t IN ('UBIGINT', 'BIGINT')"}}}
	nativeAnyReadID         = control{"read rows without a read_id as one observation", []edit{{"coalesce(read_id <> '' AND completed_at", "coalesce(completed_at"}}}
	nativeUntypedErrCode    = control{"read an err_code that is no integer", []edit{{"\n            AND coalesce(json_type(response, '$.error.err_code'), 'UBIGINT') IN ('UBIGINT', 'BIGINT')", ""}}}

	nativeMissing         = nativeRow("answer", "2026-12-03T12:00:00Z", json.RawMessage(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`))
	nativeOmittedSubjects = nativeRow("answer", "2026-12-03T12:00:00Z", json.RawMessage(`{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{}}`))
)

type nativeAnswerClass struct {
	name     string
	rows     []linequery.NativeRead
	reading  nativeReading
	controls []control
}

func nativeCheckClasses(t *testing.T, classes []nativeAnswerClass) {
	t.Helper()
	for _, c := range classes {
		nativeCheck(t, c.name, c.rows, c.reading, c.controls)
	}
}

func nativeUnread(result string) linequery.NativeRead {
	r := nativeMissing
	r.Result, r.Response = result, nil
	return r
}

func nativePairRow(store string) linequery.NativeRead {
	r := nativeMissing
	r.Mode, r.Account, r.StoreAccount = "paired", natslayout.ReaderAccount(store), store
	r.StoreAccounts, r.ReaderAccounts = nativePairStores(), nativeReaders(nativePairStores()...)
	return r
}

func TestTheFanOutNumbersOfNativeDayRecordedAnswerClasses(t *testing.T) {
	jetstream, store := nativePairRow(natslayout.JetStreamAccount), nativePairRow(natslayout.StoreAccount)
	with := func(row linequery.NativeRead, change func(*linequery.NativeRead)) linequery.NativeRead {
		change(&row)
		return row
	}
	leaderless := nativeRow("answer", "2026-12-03T12:00:00Z", nativeAnswer("", false))
	apiError := with(jetstream, func(r *linequery.NativeRead) {
		r.Response = json.RawMessage(`{"error":{"code":503,"err_code":10008,"description":"temporarily unavailable"}}`)
	})
	empty := with(jetstream, func(r *linequery.NativeRead) { r.Response = nativeAnswer("fixture", false) })
	unknownStore := with(empty, func(r *linequery.NativeRead) {
		r.StoreAccounts = []string{natslayout.JetStreamAccount, "RENAMED"}
		r.ReaderAccounts = nativeReaders(r.StoreAccounts...)
	})
	noMode := with(nativeOmittedSubjects, func(r *linequery.NativeRead) { r.Mode = "" })
	single := func(r *linequery.NativeRead) { r.Mode = "single" }
	noStart := func(r *linequery.NativeRead) { r.StartedAt = time.Time{} }
	noCompletion := func(r *linequery.NativeRead) { r.CompletedAt = time.Time{} }
	diagnostics := func(r *linequery.NativeRead) {
		r.ReaderAccounts = nativeReaders(natslayout.JetStreamAccount)
		r.ReaderAccounts[natslayout.StoreAccount] = "STORE_DIAGNOSTICS"
		r.Account = r.ReaderAccounts[r.StoreAccount]
	}
	throughClients := with(nativeMissing, func(r *linequery.NativeRead) {
		r.Mode, r.Account, r.StoreAccount = "single", natslayout.ClientsAccount, natslayout.JetStreamAccount
		r.StoreAccounts, r.ReaderAccounts, r.BucketStore = nativePairStores(), nativeReaders(natslayout.JetStreamAccount), natslayout.JetStreamAccount
	})
	contradicted := with(throughClients, func(r *linequery.NativeRead) {
		r.Account = natslayout.ReaderAccount(natslayout.JetStreamAccount)
		r.StoreAccount, r.BucketStore = natslayout.StoreAccount, natslayout.StoreAccount
	})
	oneStoreTwoReaders := with(throughClients, func(r *linequery.NativeRead) {
		r.Account = natslayout.ReaderAccount(natslayout.JetStreamAccount)
		r.StoreAccounts, r.ReaderAccounts = []string{natslayout.JetStreamAccount}, nativeReaders(nativePairStores()...)
	})
	nativeCheckClasses(t, []nativeAnswerClass{
		{"a single read whose account is another store's declared reader", []linequery.NativeRead{contradicted}, staysUnread, []control{nativeAnyReaderStore}},
		{"a single read through CLIENTS beside one declared reader", []linequery.NativeRead{throughClients}, readsNoHead, []control{nativeReaderRequired}},
		{"both readers declared while JETSTREAM is the only store account", []linequery.NativeRead{oneStoreTwoReaders}, readsNoHead, []control{nativePairByReaders}},
		{"a static read before any reader is declared", []linequery.NativeRead{nativeMissing}, readsNoHead, []control{nativeReaderRequired}},
		{"omitted subjects with leader", []linequery.NativeRead{nativeOmittedSubjects}, readsNoHead, nil},
		{"leaderless success", []linequery.NativeRead{leaderless}, staysUnread, []control{nativeLeaderlessEmpty}},
		{"a pair under the declaration's account names", []linequery.NativeRead{empty, store}, readsNoHead, []control{nativeStoreSpelling}},
		{"a pair with one row missing", []linequery.NativeRead{empty}, staysUnread, []control{nativeHalfPair}},
		{"one paired row under a store account name the query does not know", []linequery.NativeRead{unknownStore}, staysUnread, []control{nativeAnyMode}},
		{"a declared pair recorded as single connections", []linequery.NativeRead{with(empty, single), with(store, single)}, staysUnread, []control{nativeAnyMode}},
		{"a row without a mode", []linequery.NativeRead{noMode}, staysUnread, []control{nativeAnyMode}},
		{"a pair with one row without a start time", []linequery.NativeRead{empty, with(store, noStart)}, staysUnread, []control{nativeOtherRowAnswers}},
		{"a pair with one row without a completion time", []linequery.NativeRead{empty, with(store, noCompletion)}, staysUnread, []control{nativeOtherRowAnswers}},
		{"paired API error", []linequery.NativeRead{apiError, store}, staysUnread, nil},
		{"a declared reader of another name", []linequery.NativeRead{with(jetstream, diagnostics), with(store, diagnostics)}, readsNoHead, nil},
	})
}

func TestTheFanOutNumbersOfNativeDayUnreadableAnswerClasses(t *testing.T) {
	malformed := func(row linequery.NativeRead, response string) []linequery.NativeRead {
		row.Response = json.RawMessage(response)
		return []linequery.NativeRead{row}
	}
	nativeCheckClasses(t, []nativeAnswerClass{
		{"decoded success with a number cluster.leader", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":5},"state":{"subjects":{}}}`), staysUnread, []control{nativeUntypedLeader}},
		{"decoded success with state null", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":null}`), staysUnread, []control{nativeUntypedState}},
		{"decoded success with no state", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"}}`), staysUnread, []control{nativeStatelessSuccess}},
		{"decoded success with a string state.subjects", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":"$KV.envoy_context_records.h.session.context"}}`), staysUnread, []control{nativeUntypedSubjects}},
		{"decoded success with an array state.subjects holding a head", malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":["$KV.envoy_context_records.h.session.context"]}}`), staysUnread, []control{nativeUntypedSubjects}},
		{"decoded 10059 with a string err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":"10059","description":"stream not found"}}`), staysUnread, []control{nativeUntypedErrCode}},
		{"decoded 10059 with a near-miss decimal err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059.0000000000001,"description":"stream not found"}}`), staysUnread, []control{nativeUntypedErrCode}},
		{"decoded 10059 with an exponent err_code", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059e0,"description":"stream not found"}}`), staysUnread, []control{nativeUntypedErrCode}},
		{"decoded 10059 with a number config.name", malformed(nativeMissing, `{"config":{"name":5},"error":{"code":404,"err_code":10059,"description":"stream not found"}}`), staysUnread, []control{nativeUntypedName}},
		{"decoded 10059 with a string config", malformed(nativeMissing, `{"config":"malformed","error":{"code":404,"err_code":10059,"description":"stream not found"}}`), staysUnread, []control{nativeUntypedConfig}},
		{"decoded 10059 with a string state", malformed(nativeMissing, `{"error":{"code":404,"err_code":10059,"description":"stream not found"},"state":"malformed"}`), staysUnread, []control{nativeUncheckedNotFound, nativeUntypedState}},
		{"timeout", []linequery.NativeRead{nativeUnread("timeout")}, staysUnread, nil},
		{"refused", []linequery.NativeRead{nativeUnread("refused")}, staysUnread, nil},
		{"malformed", []linequery.NativeRead{nativeUnread("malformed")}, staysUnread, nil},
	})
	headCount := func(count string) []linequery.NativeRead {
		return malformed(nativeOmittedSubjects, `{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{"subjects":{"$KV.envoy_context_records.h.session.context":`+count+`}}}`)
	}
	jetstream, store := nativePairRow(natslayout.JetStreamAccount), nativePairRow(natslayout.StoreAccount)
	noID := nativeAcrossGap([]linequery.NativeRead{jetstream, store})
	for i := range noID.NativeReads {
		if noID.NativeReads[i].Mode == "paired" {
			noID.NativeReads[i].ReadID = ""
		}
	}
	runCases(t, "native_day_flags.sql", []queryCase{
		{name: "decoded success with a string count of a head between clean reads", in: nativeBetweenReads(headCount(`"1"`)), want: nativeClear, controls: []control{nativeUntypedCount}},
		{name: "decoded success with a negative count of a head between clean reads", in: nativeBetweenReads(headCount("-1")), want: nativeClear, controls: []control{nativeNegativeCount}},
		{name: "two half reads without a read_id across a gap", in: noID, want: nativeFlagged, controls: []control{nativeAnyReadID}},
	})
}
