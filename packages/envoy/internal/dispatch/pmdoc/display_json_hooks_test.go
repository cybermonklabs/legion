//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"fmt"
	"testing"
)

//nolint:paralleltest // useEmptyDisplayCache replaces the process's display cache.
func TestDisplayTreeLongestKeptFillsTheCacheInForce(t *testing.T) {
	for _, bound := range []int64{1024, 2048} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			useEmptyDisplayCache(t, bound)
			first := TextSum("A tree to evict.")
			PutStoredDisplayTreeUnder(ServedSchema(), first, DisplayLatest, json.RawMessage(`{}`))
			sum := TextSum("A tree that fills the cache.")
			tree := make(json.RawMessage, DisplayTreeLongestKept())
			PutStoredDisplayTreeUnder(ServedSchema(), sum, DisplayLatest, tree)
			if _, held := HeldDisplayTreeUnder(ServedSchema(), first, DisplayLatest); held {
				t.Error("a tree stayed beside an entry that should fill the cache")
			}
			if kept, held := HeldDisplayTreeUnder(ServedSchema(), sum, DisplayLatest); !held || len(kept) != len(tree) || displayCache().Held() != bound {
				t.Fatalf("the longest kept tree: held=%t length=%d charge=%d, want length=%d charge=%d",
					held, len(kept), displayCache().Held(), len(tree), bound)
			}
			larger := TextSum("One byte too large.")
			PutStoredDisplayTreeUnder(ServedSchema(), larger, DisplayLatest, make(json.RawMessage, len(tree)+1))
			if _, held := HeldDisplayTreeUnder(ServedSchema(), larger, DisplayLatest); held {
				t.Error("a tree one byte past the longest kept tree was kept")
			}
		})
	}
}
