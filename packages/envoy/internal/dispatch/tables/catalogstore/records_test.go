package catalogstore_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const validRecord = "table: entries\nowner: platform\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\n"

func TestEveryRecordLoads(t *testing.T) {
	loadRecords(t)
	for _, tc := range []struct {
		name string
		from string
		to   string
		want string
	}{
		{"unknown field", "", "writers: []\n", "field writers not found"},
		{"unknown class", "class: entity", "class: unknown", "invalid class"},
		{"unknown lifecycle", "lifecycle: lasting", "lifecycle: unknown", "invalid lifecycle"},
		{"unknown as_of", "as_of: refused-under-cut", "as_of: unknown", "invalid as_of"},
		{"owner TODO", "owner: platform", "owner: TODO", "owner is TODO"},
		{"missing owner file", "owner: platform", "owner: missing", "has no owner file"},
		{"reader with no package", "", "readers: [{reason: read only}]\n", "needs a package"},
		{"file name differs", "table: entries", "table: other", "file name must be <table>.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := validRecord + tc.to
			if tc.from != "" {
				record = strings.Replace(validRecord, tc.from, tc.to, 1)
			}
			records := fstest.MapFS{"entries.yaml": {Data: []byte(record)}}
			owners := fstest.MapFS{"platform.yaml": {Data: []byte("owner: platform\nfunctions: []\n")}}
			_, err := tables.LoadRecords(records, owners)
			if err == nil || !strings.Contains(err.Error(), "records/entries.yaml") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadFS: got %v, want records/entries.yaml and %q", err, tc.want)
			}
		})
	}

	t.Run("two owners for one function", func(t *testing.T) {
		records := fstest.MapFS{"entries.yaml": {Data: []byte(validRecord)}}
		owners := fstest.MapFS{
			"platform.yaml": {Data: []byte("owner: platform\nfunctions: [touch]\n")},
			"search.yaml":   {Data: []byte("owner: search\nfunctions: [touch]\n")},
		}
		_, err := tables.LoadRecords(records, owners)
		if err == nil || !strings.Contains(err.Error(), "owners/search.yaml") || !strings.Contains(err.Error(), "owners/platform.yaml") || !strings.Contains(err.Error(), "touch") {
			t.Errorf("LoadFS: got %v, want both owner files and touch", err)
		}
	})
}

func TestEveryOwnerHasAModuleNote(t *testing.T) {
	set := loadRecords(t)
	for id := range set.Owners {
		if !slices.ContainsFunc(set.Modules, func(m tables.Module) bool { return m.ID == id }) {
			_, note := tables.StorePlace(id)
			t.Errorf("owner %s has no %s with parent dispatch-server", id, note)
		}
	}
}
