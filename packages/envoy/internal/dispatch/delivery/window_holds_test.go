package delivery

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestWindowRepositoryKeysUseCaseIndependentOrder(t *testing.T) {
	t.Parallel()
	want := []store.AdvisoryKey{windowRepoKey("acme/gadgets", false), windowRepoKey("acme/widgets", false)}
	for _, repos := range [][]string{
		{"acme/widgets", "acme/gadgets"},
		{"Acme/Widgets", "acme/gadgets", "ACME/WIDGETS"},
		{"ACME/GADGETS", "acme/widgets", "acme/Gadgets"},
	} {
		before := append([]string(nil), repos...)
		if got := windowReposKeys(repos); !reflect.DeepEqual(got, want) {
			t.Errorf("repository keys for %q = %+v; want %+v", repos, got, want)
		}
		if !reflect.DeepEqual(repos, before) {
			t.Errorf("repository names changed from %q to %q", before, repos)
		}
	}
}
