package hooks

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// A list keeps a 32-byte webhook id but refuses the entire list at 33 bytes, naming the entry
// rather than returning an accepted prefix of the list.
func TestAHookIdOverItsCapRefusesTheList(t *testing.T) {
	t.Parallel()
	for _, kind := range Kinds() {
		for _, size := range []int{32, 33} {
			t.Run(fmt.Sprintf("%s/%d bytes", kind, size), func(t *testing.T) {
				t.Parallel()
				entries := List{
					{Kind: Organization, Owner: "example-first", ID: "123", Profile: "example-first-hook"},
					{Kind: kind, Owner: "example-owner", ID: strings.Repeat("7", size), AppID: "456", Profile: "example-hook"},
				}
				if kind == App {
					entries[1].Installations = map[string]int64{"example-account": 1}
				}
				data, err := json.Marshal(map[string]any{"hooks": entries})
				if err != nil {
					t.Fatal(err)
				}
				got, err := Parse(data)
				if size == 32 {
					if err != nil || !reflect.DeepEqual(got, entries) {
						t.Fatalf("Parse at the cap = (%v, %v), want %v", got, err, entries)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "entry 2") ||
					!strings.Contains(err.Error(), entries[1].String()) || !strings.Contains(err.Error(), "webhook id over 32 bytes") {
					t.Errorf("Parse error = %v, want a refusal naming entry 2 and %s", err, entries[1])
				}
				if got != nil {
					t.Errorf("a refused list returned entries: %v", got)
				}
			})
		}
	}
}

func TestInstallationIDsMustBePositiveInt64(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		id   int64
		take bool
	}{
		{0, false},
		{-1, false},
		{-1 << 63, false},
		{1, true},
		{1<<63 - 1, true},
	} {
		t.Run(fmt.Sprint(row.id), func(t *testing.T) {
			t.Parallel()
			entry := Hook{Kind: App, Owner: "example-app", ID: "123", AppID: "456", Profile: "example-hook",
				Installations: map[string]int64{"example-account": row.id}}
			data, err := json.Marshal(map[string]any{"hooks": List{entry}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := Parse(data)
			if row.take {
				if err != nil || !reflect.DeepEqual(got, List{entry}) {
					t.Fatalf("Parse = (%v, %v), want the positive int64 unchanged", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "entry 1") ||
				!strings.Contains(err.Error(), entry.String()) || !strings.Contains(err.Error(), "example-account") {
				t.Errorf("Parse error = %v, want a refusal naming the entry and installation account", err)
			}
			if got != nil {
				t.Errorf("a refused list returned entries: %v", got)
			}
		})
	}
}

func TestAListWithNoWebhookIDIsRefusedWhole(t *testing.T) {
	t.Parallel()
	for _, kind := range Kinds() {
		for _, row := range []struct {
			name, id string
			omitted  bool
		}{
			{name: "omitted", omitted: true},
			{name: "empty"},
			{name: "zero", id: "0"},
			{name: "negative", id: "-1"},
			{name: "nonnumeric", id: "example-hook"},
			{name: "untrimmed", id: " "},
			{name: "at cap", id: strings.Repeat("h", 32)},
		} {
			t.Run(string(kind)+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				entries := List{
					{Kind: Organization, Owner: "example-first", ID: "123", Profile: "example-first-hook"},
					{Kind: kind, Owner: "example-owner", ID: row.id, AppID: "456", Profile: "example-hook"},
				}
				if kind == App {
					entries[1].Installations = map[string]int64{"example-account": 1}
				}
				second := map[string]any{
					"kind": kind, "owner": entries[1].Owner, "app_id": entries[1].AppID, "profile": entries[1].Profile,
				}
				if kind == App {
					second["installations"] = entries[1].Installations
				}
				if !row.omitted {
					second["id"] = row.id
				}
				data, err := json.Marshal(map[string]any{"hooks": []any{entries[0], second}})
				if err != nil {
					t.Fatal(err)
				}
				got, err := Parse(data)
				if row.id != "" {
					if err != nil || !reflect.DeepEqual(got, entries) {
						t.Fatalf("Parse = (%v, %v), want the nonempty IDs unchanged: %v", got, err, entries)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "entry 2") ||
					!strings.Contains(err.Error(), entries[1].String()) || !strings.Contains(err.Error(), "has no webhook id") {
					t.Errorf("Parse error = %v, want a refusal naming entry 2 and %s", err, entries[1])
				}
				if got != nil {
					t.Errorf("a refused list returned entries: %v", got)
				}
			})
		}
	}
}
