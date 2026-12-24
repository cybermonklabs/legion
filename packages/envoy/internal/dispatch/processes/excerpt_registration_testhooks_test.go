//go:build testhooks

package processes

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every registration schema, storetest's fresh head (Open) and the upgraded databases
// processestest builds, ends without the indexes this release retires, as a booted server leaves a
// database once it serves: migration 0072 builds embeddings_cosine on each, and the harness drops
// it after its migrations (store.Store.RetireIndexes). The HNSW indexes of embeddings are the three
// per-kind graphs alone. The control rebuilds the graph on another copy of the same template, as a
// rollback's rebuild does, and reads it there, so a reading that could not see the graph fails.
func TestEveryRegistrationSchemaHoldsNoRetiredIndex(t *testing.T) {
	t.Parallel()
	perKind := []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			control := sc.open(t)
			for _, statement := range store.RetiredIndexRebuildsForTest() {
				if _, err := control.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("rebuild %q on the control: %v", statement, err)
				}
			}
			if got, want := hnswIndexesOfEmbeddings(t, control), []string{"embeddings_cosine", "embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}; !slices.Equal(got, want) {
				t.Fatalf("the control with the graph rebuilt holds the HNSW indexes %q; want %q", got, want)
			}
			database := sc.open(t)
			if got := hnswIndexesOfEmbeddings(t, database); !slices.Equal(got, perKind) {
				t.Fatalf("the HNSW indexes of embeddings are %q; want the per-kind graphs alone, %q", got, perKind)
			}
			for _, name := range store.RetiredIndexes() {
				var stands bool
				if err := database.Pool.QueryRow(t.Context(), "select to_regclass($1) is not null", name).Scan(&stands); err != nil || stands {
					t.Fatalf("the retired index %s stands: %t, %v; want it gone", name, stands, err)
				}
			}
		})
	}
}
