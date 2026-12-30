package weeklyred

import (
	"strings"
	"testing"
	"time"
)

const (
	label          = "//service:service_test"
	configuration  = "linux-amd64"
	failureDigest  = "66b44cbc9e210973616d15bee764a467ea62db31a7a95dfce5da101cd29caefc"
	failureAttempt = `{"configuration":"linux-amd64","run":1,"shard":1,"attempt":1,"status":"FAILED","case_counts":{"executed":1,"skipped":0,"passed":0},"failed_cases":[["service","TestRed","` + failureDigest + `"]]}`
	passingAttempt = `{"configuration":"linux-amd64","run":1,"shard":1,"attempt":2,"status":"PASSED","case_counts":{"executed":1,"skipped":0,"passed":1},"failed_cases":[]}`
	fixtureStart   = `{"uncached":true,"local_cached_test_attempts":0,"remote_cached_test_attempts":0,"completeness":{"complete":true,"by_hand":[]},"tests":{`
)

var fixtureTime = time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
var redCase = Key{Target: label, Configuration: configuration, Shard: 1, Classname: "service", Name: "TestRed"}

func fixtureRecord(t *testing.T, id, body string) Record {
	t.Helper()
	record, err := ReadRecord(id, fixtureTime, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestWeeklyRecordRetainsFailedFirstAttempt(t *testing.T) {
	record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+failureAttempt+`,`+passingAttempt+`]}}}`)
	state := State{}
	state.Apply(record)
	if got := state.Reds[redCase]; got.RunID != "week-1" {
		t.Fatalf("red after fail then pass = %+v, want the failed attempt from week-1", got)
	}
}

func TestPartialWeeklyRecordKeepsEarlierRedAndAddsItsOwn(t *testing.T) {
	state := State{}
	state.Apply(fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+failureAttempt+`]}}}`))
	partial := strings.Replace(fixtureStart, `"complete":true`, `"complete":false`, 1) + `"//service:shell_test":{"attempts":[{"configuration":"linux-amd64","run":1,"shard":2,"attempt":1,"status":"FAILED","case_counts":{"executed":0,"skipped":0,"passed":0},"failed_cases":[]}]}}}`
	state.Apply(fixtureRecord(t, "partial-week-2", partial))
	if got := state.Reds[redCase]; got.RunID != "week-1" {
		t.Fatalf("earlier red after partial run = %+v, want week-1", got)
	}
	shell := Key{Target: "//service:shell_test", Configuration: configuration, Shard: 2}
	if got := state.Reds[shell]; got.RunID != "partial-week-2" || len(state.Reds) != 2 {
		t.Fatalf("shell target red = %+v; want two unresolved reds: %+v", got, state.Reds)
	}
}

func TestWeeklyRecordRejectsUnreadableOrUnprovedAttempts(t *testing.T) {
	valid := fixtureStart + `"` + label + `":{"attempts":[` + failureAttempt + `]}}}`
	for name, fixture := range map[string]string{
		"truncated":                   valid[:len(valid)-1],
		"missing remote cache count":  strings.Replace(valid, `"remote_cached_test_attempts":0,`, "", 1),
		"local cache hit":             strings.Replace(valid, `"local_cached_test_attempts":0`, `"local_cached_test_attempts":1`, 1),
		"negative remote cache count": strings.Replace(valid, `"remote_cached_test_attempts":0`, `"remote_cached_test_attempts":-1`, 1),
		"unknown status":              strings.Replace(valid, `"FAILED"`, `"DONE"`, 1),
		"not uncached":                strings.Replace(valid, `"uncached":true`, `"uncached":false`, 1),
		"invalid failure tuple":       strings.Replace(valid, `,"`+failureDigest+`"`, "", 1),
		"trailing document":           valid + ` {}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadRecord("week-1", fixtureTime, strings.NewReader(fixture)); err == nil {
				t.Fatal("unreadable or unproved weekly evidence was accepted")
			}
		})
	}
}

func TestClearOnlyClearsVerifiedEntryAtItsVersion(t *testing.T) {
	state := State{}
	other := strings.ReplaceAll(failureAttempt, "TestRed", "TestOther")
	other = strings.Replace(other, `"attempt":1`, `"attempt":2`, 1)
	state.Apply(fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+failureAttempt+`,`+other+`]}}}`))
	oldVersion := state.Version
	state.Apply(fixtureRecord(t, "week-2", fixtureStart+`"`+label+`":{"attempts":[`+failureAttempt+`]}}}`))
	if state.Clear(oldVersion, []Red{{Key: redCase, RunID: "week-1"}}) {
		t.Fatal("stale permit changed unresolved state")
	}
	if !state.Clear(state.Version, []Red{{Key: redCase, RunID: "week-2"}}) {
		t.Fatal("verified clear at version of week-2 did not apply")
	}
	otherCase := Key{Target: label, Configuration: configuration, Shard: 1, Classname: "service", Name: "TestOther"}
	if got := state.Reds[otherCase]; len(state.Reds) != 1 || got.RunID != "week-1" {
		t.Fatalf("clear erased the unrelated red: %+v", state.Reds)
	}
}

func TestPartialWeeklyRecordCannotRenewCompleteRunFreshness(t *testing.T) {
	healthy := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+passingAttempt+`]}}}`)
	created := fixtureTime.Add(8 * 24 * time.Hour)
	partial, err := ReadRecord("week-2", created, strings.NewReader(`{"uncached":true,"local_cached_test_attempts":0,"remote_cached_test_attempts":0,"completeness":{"by_hand":[]},"tests":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	var state State
	state.Apply(healthy)
	state.Apply(partial)
	if !state.Latest.Equal(fixtureTime) || state.Current(created, 8*24*time.Hour) == nil {
		t.Fatalf("the partial run renewed the gate's freshness: %+v", state)
	}
}

func TestIncompleteFailureInventoryKeepsTheReportedCase(t *testing.T) {
	missing := strings.Replace(failureAttempt, `"executed":1`, `"executed":2`, 1)
	record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+missing+`]}}}`)
	if record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
		t.Fatalf("missing failure identities must hold admission and preserve the reported red: %+v", record)
	}
}

func TestBuildFailureBlocksAsIncompleteEvidence(t *testing.T) {
	noBuild := `{"configuration":"linux-amd64","run":1,"shard":1,"attempt":1,"status":"FAILED_TO_BUILD","case_counts":{"executed":0,"skipped":0,"passed":0},"failed_cases":[]}`
	record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+noBuild+`]}}}`)
	if record.Complete || len(record.Reds) != 0 {
		t.Fatalf("a build failure must hold admission without inventing a test case: %+v", record)
	}
}

func TestMalformedWeeklyAttemptKeepsEarlierValidRed(t *testing.T) {
	malformed := strings.Replace(passingAttempt, `"PASSED"`, `"DONE"`, 1)
	data := fixtureStart + `"` + label + `":{"attempts":[` + failureAttempt + `,` + malformed + `]}}}`
	record, err := ReadRecord("week-1", fixtureTime, strings.NewReader(data))
	if err == nil || record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
		t.Fatalf("malformed attempt must hold admission and preserve the earlier red: %+v, %v", record, err)
	}
}

func TestWeeklyRecordAcceptsMultipleFailureDetailsForOneCase(t *testing.T) {
	withDetails := strings.Replace(failureAttempt, `]]`, `],["service","TestRed","`+strings.Repeat("0", 64)+`"]]`, 1)
	record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+withDetails+`]}}}`)
	if !record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
		t.Fatalf("two failure details for one case: %+v", record)
	}
}

func TestWeeklyRecordRetainsFailuresWithoutNamedCases(t *testing.T) {
	for name, fields := range map[string]string{
		"process failed without case counts": `,"process_status":"FAILED"`,
		"all reported cases were skipped":    `,"case_counts":{"executed":0,"skipped":1,"passed":0},"failed_cases":[]`,
		"process failed after its last case": `,"case_counts":{"executed":2,"skipped":0,"passed":2},"failed_cases":[]`,
	} {
		t.Run(name, func(t *testing.T) {
			attempt := `{"configuration":"linux-amd64","run":1,"shard":1,"attempt":1,"status":"FAILED"` + fields + `}`
			record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+attempt+`]}}}`)
			target := Key{Target: label, Configuration: configuration, Shard: 1}
			if !record.Complete || len(record.Reds) != 1 || record.Reds[0] != target {
				t.Fatalf("failed target without a named case: %+v", record)
			}
		})
	}
}

func TestWeeklyRecordWithoutCompletenessKeepsItsRed(t *testing.T) {
	prefix := strings.Replace(fixtureStart, `"completeness":{"complete":true,"by_hand":[]},`, "", 1)
	record := fixtureRecord(t, "week-1", prefix+`"`+label+`":{"attempts":[`+failureAttempt+`]}}}`)
	if record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
		t.Fatalf("the absent completeness result must hold admission and preserve its red: %+v", record)
	}
}

func TestMalformedWeeklyTupleKeepsOtherFailuresFromTheAttempt(t *testing.T) {
	for _, tuple := range []string{`["service","TestUnparseable"]`, `["service","TestUnparseable",7]`, `{}`} {
		malformed := strings.Replace(failureAttempt, `]]`, `],`+tuple+`]`, 1)
		payload := fixtureStart + `"` + label + `":{"attempts":[` + malformed + `]}}}`
		record, err := ReadRecord("week-1", fixtureTime, strings.NewReader(payload))
		if err == nil || record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
			t.Fatalf("malformed tuple %s must hold admission without dropping other failures: %+v, %v", tuple, record, err)
		}
	}
}

func TestRepeatedFailureDetailsCannotFillASecondCase(t *testing.T) {
	missing := strings.Replace(failureAttempt, `"executed":1`, `"executed":2`, 1)
	missing = strings.Replace(missing, `]]`, `],["service","TestRed","`+strings.Repeat("0", 64)+`"]]`, 1)
	record := fixtureRecord(t, "week-1", fixtureStart+`"`+label+`":{"attempts":[`+missing+`]}}}`)
	if record.Complete || len(record.Reds) != 1 || record.Reds[0] != redCase {
		t.Fatalf("multiple details for the red must leave the missing case unverified: %+v", record)
	}
}
