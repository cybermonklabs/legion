package session

import (
	"strings"
	"testing"
	"time"
)

// The absence census (internal/census) keeps its clock and per-session state in this bucket
// under CensusKeyPrefix. These are its largest values, at the maximum of each field.
var censusRows = map[string]string{
	CensusKeyPrefix + "clock":                        `{"v":1,"o":"` + strings.Repeat("f", 32) + `","c":18446744073709551615,"t":9223372036854775807,"s":9223372036854775807,"p":18446744073709551615,"g":18446744073709551615,"q":false,"m":255,"f":false,"r":255}`,
	CensusKeyPrefix + "s." + strings.Repeat("e", 64): `{"v":1,"w":9223372036854775807,"a":"` + strings.Repeat("f", 32) + `","c":18446744073709551615}`,
}

// The watcher's decode sends census keys to the census view alone, and only in a process whose
// census runs; every other process drops them at the prefix and holds nothing of them. Either
// way Get, the listing of known sessions and MatchEach never see one, and neither does the
// sweep, which writes nothing to the bucket.
func TestCensusKeysReachOnlyAnEnabledCensusViewAndNoKnownSessionReader(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "census on", false: "census off"}[enabled], func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			known, err := OpenKnownSessions(t.Context(), client.Conn, WithKnownSessionReplicas(1), WithKnownSessionCensusView(enabled))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(known.StopWatch)
			if err := known.WaitForCacheReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			kv := watchHandle(known)
			for key, value := range censusRows {
				if _, err := kv.Put(key, []byte(value)); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			if observed, err := known.Observe(t.Context(), 5*time.Second); err != nil || !observed.CaughtUp {
				t.Fatalf("the watcher did not apply the census rows: %+v, %v", observed, err)
			}
			viewed := func() map[string]string {
				rows := map[string]string{}
				known.EachCensusRow(func(key string, row CensusRow) { rows[key] = string(row.Value) })
				return rows
			}
			held := func() int {
				known.mu.RLock()
				defer known.mu.RUnlock()
				held := known.census.FenceLen()
				for key := range censusRows {
					if _, ok := known.records.Get(key); ok {
						held++
					}
				}
				return held
			}
			if enabled {
				for key, value := range censusRows {
					if viewed()[key] != value {
						t.Fatalf("the census view holds %v, want %v", viewed(), censusRows)
					}
				}
			} else if len(viewed()) != 0 || held() != 0 {
				t.Fatalf("a process with the census off holds census rows: view %v, %d held", viewed(), held())
			}
			for key := range censusRows {
				if record, ok := known.Get(key); ok {
					t.Errorf("Get(%s) answered %+v", key, record)
				}
			}
			var listed []string
			known.EachKnown(func(id string, _ time.Time) { listed = append(listed, id) })
			if len(listed) != 0 {
				t.Errorf("the known-session listing holds %v", listed)
			}
			if matched := matchedIDs(known, "notifications.team.census"); len(matched) != 0 {
				t.Errorf("MatchEach matched %v", matched)
			}
			before, err := known.watch().KV().ReadStreamState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			known.pass(t.Context())
			after, err := known.watch().KV().ReadStreamState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if after.LastSeq != before.LastSeq || after.Msgs != before.Msgs {
				t.Fatalf("the sweep wrote to the bucket: before %+v, after %+v", before, after)
			}
			if want := map[bool]int{true: len(censusRows), false: 0}[enabled]; len(viewed()) != want {
				t.Fatalf("after the sweep the census view holds %d rows, want %d", len(viewed()), want)
			}
		})
	}
}

// The bucket's age removes a census row as it removes a record, and no watcher delivers that
// removal, so the sweep drops from the census view a row as old as the retention, and the view
// holds no more than the bucket keeps.
func TestTheSweepDropsACensusRowAsOldAsTheRetentionFromItsView(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := &knownClock{at: time.Now()}
	known := openKnownOn(t, client.Conn, clock.Now, WithKnownSessionCensusView(true))
	key := CensusKeyPrefix + "s." + strings.Repeat("e", 64)
	if _, err := watchHandle(known).Put(key, []byte(censusRows[key])); err != nil {
		t.Fatal(err)
	}
	if observed, err := known.Observe(t.Context(), 5*time.Second); err != nil || !observed.CaughtUp {
		t.Fatalf("the watcher did not apply the census row: %+v, %v", observed, err)
	}
	held := func() int {
		rows := 0
		known.EachCensusRow(func(string, CensusRow) { rows++ })
		return rows
	}
	clock.set(clock.Now().Add(KnownSessionRetention - time.Minute))
	known.sweep()
	if held() != 1 {
		t.Fatal("the sweep dropped a census row younger than the retention")
	}
	clock.set(clock.Now().Add(2 * time.Minute))
	known.sweep()
	if held() != 0 {
		t.Fatal("the census view still holds a row older than the retention, which the bucket has removed")
	}
}
