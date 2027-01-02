package topology_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const since = "2026-12-28T18:00:00Z"

var servers = []string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2", "envoy-nats-accounts-0", "envoy-nats-accounts-1", "envoy-nats-accounts-2"}

var writers = []string{"person", "backup", "compare", "hold", "new-disk", "recovery"}

func TestStopsRestarts(t *testing.T) {
	t.Parallel()
	const marked = `{"by":"backup","since":"` + since + `","stores":["ENVOY_NOTIFICATIONS"],"explained":{"envoy-nats-1":3}}`
	for name, c := range map[string]struct {
		data    map[string]string
		reasons []string
		refused []string
	}{
		"no entry": {data: map[string]string{}},
		"an entry without a writer is a person's": {
			data:    map[string]string{"person.envoy-nats-1": `{"since":"` + since + `","server":"envoy-nats-1"}`},
			reasons: []string{"person.envoy-nats-1: person since " + since + ", server envoy-nats-1"},
		},
		"an entry about two stores, and one of the second hub's server": {
			data: map[string]string{
				"hold":                         `{"by":"hold","since":"` + since + `","stores":["KV_a","KV_b"],"note":"free text"}`,
				"backup.envoy-nats-accounts-2": `{"by":"backup","since":"` + since + `","server":"envoy-nats-accounts-2","stores":["ENVOY_MAILBOXES"]}`,
			},
			reasons: []string{
				"backup.envoy-nats-accounts-2: backup since " + since + ", server envoy-nats-accounts-2, stores ENVOY_MAILBOXES",
				"hold: hold since " + since + ", stores KV_a, KV_b",
			},
		},
		"an entry marked as explained": {data: map[string]string{"backup.ENVOY_NOTIFICATIONS": marked}},
		"a marked entry beside one without the mark": {
			data:    map[string]string{"a": marked, "b": `{"by":"recovery","since":"` + since + `"}`},
			reasons: []string{"b: recovery since " + since},
		},
		"a mark that breaks its row": {
			data:    map[string]string{"a": strings.Replace(marked, `["ENVOY_NOTIFICATIONS"]`, `["ENVOY_NOTIFICATIONS","ENVOY_MAILBOXES"]`, 1)},
			refused: []string{`"a"`},
		},
		"entries that are not understood beside one that is": {
			data:    map[string]string{"a": "envoy-nats-1", "b": `{"by":"compare","since":"` + since + `","server":"envoy-nats-0"}`, "c": ""},
			reasons: []string{"b: compare since " + since + ", server envoy-nats-0"},
			refused: []string{`"a"`, `"c"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			reasons, err := topology.StopsRestarts(c.data, servers)
			if !slices.Equal(reasons, c.reasons) {
				t.Errorf("reasons %q, want %q", reasons, c.reasons)
			}
			if (err != nil) != (len(c.refused) > 0) {
				t.Fatalf("error %v, want one: %t", err, len(c.refused) > 0)
			}
			for _, key := range c.refused {
				if !strings.Contains(err.Error(), key) {
					t.Errorf("error %v does not name the entry %s", err, key)
				}
			}
		})
	}
	for _, by := range writers {
		reasons, err := topology.StopsRestarts(map[string]string{"entry": `{"by":"` + by + `","since":"` + since + `"}`}, servers)
		if want := []string{"entry: " + by + " since " + since}; err != nil || !slices.Equal(reasons, want) {
			t.Errorf("an entry of %s gives %q and %v, want %q", by, reasons, err, want)
		}
	}
}

func TestReadLackingEntryRefuses(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"no value":                          "",
		"no object":                         `"envoy-nats-1"`,
		"null":                              "null",
		"text after the object":             `{"since":"` + since + `"} envoy-nats-1`,
		"no time":                           `{"by":"person"}`,
		"a time of another form":            `{"since":"28 December"}`,
		"an unknown field":                  `{"since":"` + since + `","servers":["envoy-nats-1"]}`,
		"a field in other letters":          `{"since":"` + since + `","Server":"envoy-nats-1"}`,
		"a field twice":                     `{"since":"` + since + `","server":"envoy-nats-1","server":"envoy-nats-2"}`,
		"an unknown writer":                 `{"by":"deploy","since":"` + since + `"}`,
		"an unknown server":                 `{"since":"` + since + `","server":"envoy-nats-3"}`,
		"a store without a name":            `{"since":"` + since + `","stores":[""]}`,
		"a mark for a server beside it":     `{"since":"` + since + `","server":"envoy-nats-1","stores":["S"],"explained":{"envoy-nats-1":1}}`,
		"a mark without a store":            `{"since":"` + since + `","explained":{"envoy-nats-1":1}}`,
		"a mark for two stores":             `{"since":"` + since + `","stores":["S","T"],"explained":{"envoy-nats-1":1}}`,
		"a mark that names no server":       `{"since":"` + since + `","stores":["S"],"explained":{}}`,
		"a mark that names another server":  `{"since":"` + since + `","stores":["S"],"explained":{"envoy-nats":1}}`,
		"a mark that gives no count":        `{"since":"` + since + `","stores":["S"],"explained":{"envoy-nats-1":null}}`,
		"a mark that gives less than none":  `{"since":"` + since + `","stores":["S"],"explained":{"envoy-nats-1":-1}}`,
		"a mark that gives a part of a one": `{"since":"` + since + `","stores":["S"],"explained":{"envoy-nats-1":0.5}}`,
	} {
		if entry, err := topology.ReadLackingEntry(value, servers); err == nil {
			t.Errorf("%s: %s reads as %+v", name, value, entry)
		}
	}
}

func TestWriteLackingEntryWritesWhatItReads(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
	for _, entry := range []topology.LackingEntry{
		{By: "new-disk", Since: at, Server: "envoy-nats-2", Note: "its disk logged a failed sync"},
		{By: "backup", Since: at, Stores: []string{"ENVOY_NOTIFICATIONS"}, Explained: map[string]uint64{"envoy-nats-0": 0, "envoy-nats-accounts-1": 7}},
	} {
		value, err := topology.WriteLackingEntry(entry, servers)
		if err != nil {
			t.Fatal(err)
		}
		read, err := topology.ReadLackingEntry(value, servers)
		if err != nil || !reflect.DeepEqual(read, entry) {
			t.Errorf("%s reads as %+v (%v), want %+v", value, read, err, entry)
		}
	}
	for name, entry := range map[string]topology.LackingEntry{
		"no writer":                  {Since: at},
		"no time":                    {By: "hold"},
		"an unknown server":          {By: "hold", Since: at, Server: "envoy-nats"},
		"a mark that breaks its row": {By: "backup", Since: at, Explained: map[string]uint64{"envoy-nats-0": 1}},
	} {
		if value, err := topology.WriteLackingEntry(entry, servers); err == nil {
			t.Errorf("%s is written as %s", name, value)
		}
	}
}

func TestComparisonMayEnd(t *testing.T) {
	t.Parallel()
	for _, by := range append(slices.Clone(writers), "", "deploy") {
		want := by != "person" && by != "recovery" && slices.Contains(writers, by)
		for name, c := range map[string]struct {
			entry topology.LackingEntry
			want  bool
		}{
			"a server":                     {topology.LackingEntry{By: by, Server: "envoy-nats-1"}, want},
			"a store":                      {topology.LackingEntry{By: by, Stores: []string{"ENVOY_MAILBOXES"}}, want},
			"neither a server nor a store": {topology.LackingEntry{By: by}, false},
			"a store, marked as explained": {topology.LackingEntry{By: by, Stores: []string{"ENVOY_NOTIFICATIONS"}, Explained: map[string]uint64{"envoy-nats-1": 3}}, false},
		} {
			if got := topology.ComparisonMayEnd(c.entry); got != c.want {
				t.Errorf("a comparison may end an entry of %q that names %s: %t, want %t", by, name, got, c.want)
			}
		}
	}
}

func TestStopsRestartsExcludesOnlyExactPresenceMarker(t *testing.T) {
	t.Parallel()
	entry := `{"since":"` + since + `","server":"envoy-nats-1"}`
	for _, tc := range []struct {
		name    string
		key     string
		value   string
		wantErr bool
	}{
		{"exact marker", topology.LackingPresenceKey, topology.LackingPresenceValue, false},
		{"wrong marker value", topology.LackingPresenceKey, "unknown", true},
		{"entry under marker key", topology.LackingPresenceKey, entry, true},
		{"marker value under another key", "person.other", topology.LackingPresenceValue, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]string{tc.key: tc.value, "person.envoy-nats-1": entry}
			reasons, err := topology.StopsRestarts(data, servers)
			want := []string{"person.envoy-nats-1: person since " + since + ", server envoy-nats-1"}
			if !slices.Equal(reasons, want) {
				t.Fatalf("presence marker hid or added an entry: %v", reasons)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("error did not name invalid marker: %v", err)
			}
		})
	}
	if reasons, err := topology.StopsRestarts(map[string]string{topology.LackingPresenceKey: topology.LackingPresenceValue}, servers); err != nil || len(reasons) != 0 {
		t.Fatalf("present empty object stops restarts: %v, %v", reasons, err)
	}
}
