package prioritystore

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAPriorityReadRefusesAnAttributeInAnotherCase(t *testing.T) {
	requirePriorityAttributeRefusal(t, `{"Title":"x"}`, "Title")
}

func TestAPriorityReadRefusesANullField(t *testing.T) {
	requirePriorityAttributeRefusal(t, `{"title":null}`, "title")
}

func requirePriorityAttributeRefusal(t *testing.T, attributes, key string) {
	t.Helper()
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	const id = "attribute-decode"
	if _, err := pool.Exec(ctx, `
		insert into priority_nodes (`+nodeColumns+`)
		values ('priority', $1, 'priority', 'project', 'live', $2::jsonb, now(), '{"kind":"system","id":"test"}', 0)
	`, id, attributes); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(ctx, pool, id); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("read priority attributes %s: %v, want an error naming %q", attributes, err, key)
	}
}
