package cistore

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/releaserecordtest"
)

// ReleaseRecords is this release's CI records, each written and read with this package's own types
// and readers, for capture-release-records.sh, which copies this file into the release's tree
// beside the capture program. Its cases carry the names the head's test reads
// (internal/cistore/release_records_test.go).
func ReleaseRecords() []releaserecordtest.Record {
	write := func(name string, read releaserecordtest.Reader) func() ([]releaserecordtest.WrittenCase, error) {
		return func() ([]releaserecordtest.WrittenCase, error) {
			cases, err := releaseRecordsCases()
			if err != nil {
				return nil, err
			}
			written := make([]releaserecordtest.WrittenCase, 0, len(cases[name]))
			for _, c := range cases[name] {
				writtenCase, err := releaserecordtest.NewCase(c.name, c.key, c.data, c.value, read)
				if err != nil {
					return nil, err
				}
				written = append(written, writtenCase)
			}
			return written, nil
		}
	}
	return []releaserecordtest.Record{
		{Package: "internal/cistore", Name: "state", Write: write("state", releaseRecordsReadState), Read: releaseRecordsReadState},
		{Package: "internal/cistore", Name: "read-request", Write: write("read-request", releaseRecordsReadReadRequest), Read: releaseRecordsReadReadRequest},
		{Package: "internal/cistore", Name: "verify-request", Write: write("verify-request", releaseRecordsReadVerifyRequest), Read: releaseRecordsReadVerifyRequest},
		{Package: "internal/cistore", Name: "marked-record", Write: write("marked-record", releaseRecordsReadMarkedRecord), Read: releaseRecordsReadMarkedRecord},
	}
}

// releaseRecordsReadState is how this release's store takes a record (releaseRecordsDecodeState), with whether
// it keeps it and this release's snapshot of its runs other than those marked as the merge window's
// own (Check.MergeWindow). The head leaves marked runs out of its snapshot, while releases before
// that mark hash them.
func releaseRecordsReadState(key string, data []byte) (any, map[string]any, error) {
	st, kept, err := releaseRecordsDecodeState(kvwatch.Entry{Key: key, Value: data})
	if err != nil {
		return nil, nil, err
	}
	ordinary := st
	ordinary.Checks = make(map[string]Check, len(st.Checks))
	for name, check := range st.Checks {
		if !check.MergeWindow {
			ordinary.Checks[name] = check
		}
	}
	return st, map[string]any{"kept": kept, "ordinary_runs_hash": ordinary.Hash()}, nil
}

// releaseRecordsReadReadRequest is how this release's Writer.ReadRequests takes a read request.
func releaseRecordsReadReadRequest(key string, data []byte) (any, map[string]any, error) {
	var request readRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, nil, err
	}
	return request, map[string]any{"names_its_key": key == readKey(request.Owner, request.Repo, request.Number, request.SHA)}, nil
}

// releaseRecordsReadVerifyRequest is how this release's watch of the verify requests takes one
// (decodeVerifyRequest).
func releaseRecordsReadVerifyRequest(key string, data []byte) (any, map[string]any, error) {
	var request verifyRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, nil, err
	}
	entry, taken, err := decodeVerifyRequest(kvwatch.Entry{Key: key, Value: data})
	if err != nil {
		return nil, nil, err
	}
	return request, map[string]any{"taken": taken, "episode": entry.request.Episode}, nil
}

// releaseRecordsReadMarkedRecord is how this release's Writer.ReadMarks takes a head's record.
func releaseRecordsReadMarkedRecord(key string, data []byte) (any, map[string]any, error) {
	var record markedRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, nil, err
	}
	counted := record.Kind != retiredHeadKind && key == Key(record.Owner, record.Repo, record.Number, record.SHA)
	return record, map[string]any{"names_its_key": counted, "mark_time": record.markTime()}, nil
}

type releaseRecordsCase struct {
	name  string
	key   string
	data  []byte
	value any
}

// releaseRecordsCases are this release's cases of each CI record, by the record's name: a head's
// record with every field set, with the fewest, and with a field of a later release; a read request
// and a verify request, each also with such a field; and the part of a head's record a read of its
// mark decodes, of a record marked with its time, of one marked before the time was written, of a
// retired head, and with such a field.
func releaseRecordsCases() (map[string][]releaseRecordsCase, error) {
	const owner, repo, number, sha = "octo-org", "octo-repo", "43", "89abcdef0123456789abcdef0123456789abcdef"
	// A run with no merge-window mark, which the snapshot takes. Releases before the concluded run
	// (Check.Concluded) have no such field, so this source must compile without it; a release that
	// declares it keeps a concluded run below the skipped one, with each of its fields set.
	build := Check{
		Name:       "build",
		CheckRunID: 9105,
		AppID:      "15368",
		URL:        "https://github.com/octo-org/octo-repo/runs/9105",
		Status:     "completed",
		Conclusion: "skipped",
		ObservedAt: "2026-12-12T11:00:02Z",
	}
	if concluded := reflect.ValueOf(&build).Elem().FieldByName("Concluded"); concluded.IsValid() {
		if concluded.Kind() == reflect.Pointer {
			concluded.Set(reflect.New(concluded.Type().Elem()))
			concluded = concluded.Elem()
		}
		for name, value := range map[string]any{"CheckRunID": 9103, "Conclusion": "failure", "URL": "https://github.com/octo-org/octo-repo/runs/9103", "ObservedAt": "2026-12-12T10:58:00Z"} {
			field := concluded.FieldByName(name)
			switch {
			case !field.IsValid():
				return nil, fmt.Errorf("this release's Check.Concluded declares no field %s", name)
			case field.CanUint():
				field.SetUint(uint64(value.(int)))
			case field.CanInt():
				field.SetInt(int64(value.(int)))
			case field.Kind() == reflect.String:
				field.SetString(value.(string))
			default:
				return nil, fmt.Errorf("this release's Check.Concluded.%s is a %s, which the capture does not set", name, field.Type())
			}
		}
	}
	full := State{
		Owner:  owner,
		Repo:   repo,
		Number: number,
		SHA:    sha,
		Checks: map[string]Check{
			"go-test": {
				Name:        "go-test",
				CheckRunID:  9101,
				AppID:       "15368",
				MergeWindow: true,
				URL:         "https://github.com/octo-org/octo-repo/runs/9101",
				Status:      "completed",
				Conclusion:  "failure",
				ObservedAt:  "2026-12-12T11:00:00Z",
			},
			"build": build,
		},
		Suites: map[string]Suite{"7101": {
			ID:            "7101",
			AppID:         "15368",
			Status:        "completed",
			Conclusion:    "failure",
			ObservedAt:    "2026-12-12T11:00:01Z",
			NoPullRequest: true,
		}},
		Statuses: map[string]Status{"ci/external": {
			Context:     "ci/external",
			State:       "failure",
			CreatedAt:   "2026-12-12T10:59:00Z",
			URL:         "https://ci.example/builds/2",
			Description: "failed",
			ObservedAt:  1796849000000,
		}},
		LastEventAt: 1796849000000,
		Generation:  4,
		// Above 1, which State.UnmarshalJSON fills in for a missing emitted_count where
		// settled_emitted is true, so a rename of the key is seen.
		EmittedCount:   2,
		SettledEmitted: true,
		Claim:          &SettlementClaim{ID: "claim-release", Hash: "release-claim-hash", Generation: 4, ClaimedAt: 1796849100000, Verify: true},
		SettledHash:    "release-settled-hash",
		Overflowed:     true,
		Webhook:        true,
		WebhookAt:      1796849050000,
		VerifiedRev:    21,
		VerifiedStream: 1796840000001,
		VerifyStopped:  "release-stopped-hash",
		VerifyStops:    1,
		VerifyRetryAt:  1796849600000,
	}
	// The verify hold is newer than some releases, so this source must compile without it; a
	// release that declares it sets each of its three fields.
	for name, value := range map[string]int{"VerifyHeldRev": 20, "VerifyHeldStream": 1796839990001, "VerifyHeldAt": 1796849300000} {
		field := reflect.ValueOf(&full).Elem().FieldByName(name)
		switch {
		case !field.IsValid():
		case field.CanUint():
			field.SetUint(uint64(value))
		case field.CanInt():
			field.SetInt(int64(value))
		default:
			return nil, fmt.Errorf("this release's State.%s is a %s, which the capture does not set", name, field.Type())
		}
	}
	minimal := State{
		Owner:       owner,
		Repo:        repo,
		Number:      number,
		SHA:         sha,
		Checks:      map[string]Check{"lint": {Name: "lint", URL: "https://github.com/octo-org/octo-repo/runs/9102", Status: "in_progress"}},
		LastEventAt: 1796849000000,
	}
	markedEarly := minimal
	markedEarly.Webhook = true

	var failed error
	must := func(data []byte, err error) []byte {
		if err != nil && failed == nil {
			failed = fmt.Errorf("encode a CI record of this release: %w", err)
		}
		return data
	}
	record := func(name string, st State) releaseRecordsCase {
		data := must(encodeRecord(&st))
		return releaseRecordsCase{name: name, key: Key(st.Owner, st.Repo, st.Number, st.SHA), data: data, value: st}
	}
	marked := func(name string, st State) releaseRecordsCase {
		c := record(name, st)
		c.value = markedRecord{Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA, Webhook: st.Webhook, WebhookAt: st.WebhookAt, LastEventAt: st.LastEventAt}
		return c
	}
	encoded := func(name, key string, value any) releaseRecordsCase {
		return releaseRecordsCase{name: name, key: key, data: must(json.Marshal(value)), value: value}
	}
	withUnknownField := func(c releaseRecordsCase) releaseRecordsCase {
		c.name, c.data = "unknown-field", must(releaserecordtest.WithUnknownField(c.data))
		return c
	}
	read := encoded("request", readKey(owner, repo, number, sha), readRequest{Kind: readKeyPrefix, Owner: owner, Repo: repo, Number: number, SHA: sha})
	verifyValue := verifyRequest{Kind: verifyKeyPrefix, Owner: owner, Repo: repo, Number: number, SHA: sha, Generation: 4}
	// Releases before the claim's ID have no ClaimID field, so this source must compile without it.
	if claimID := reflect.ValueOf(&verifyValue).Elem().FieldByName("ClaimID"); claimID.IsValid() {
		claimID.SetString("claim-release")
	}
	verify := encoded("request", verifyKey(owner, repo, number, sha), verifyValue)
	// A matching identity leaves the retired kind as the only reason not to count the record.
	retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{Kind: retiredHeadKind, Owner: owner, Repo: repo, Number: number, SHA: sha})
	cases := map[string][]releaseRecordsCase{
		"state":          {record("full", full), record("minimal", minimal), withUnknownField(record("full", full))},
		"read-request":   {read, withUnknownField(read)},
		"verify-request": {verify, withUnknownField(verify)},
		"marked-record":  {marked("marked", full), marked("marked-before-webhook-at", markedEarly), retired, withUnknownField(marked("marked", full))},
	}
	return cases, failed
}
