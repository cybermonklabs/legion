package roles_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestCodegraphSchedulerRoleIsOptInAndRunsAlone(t *testing.T) {
	t.Parallel()

	const scheduler = "codegraph-bases"
	set, err := roles.Parse(scheduler)
	if err != nil || set.String() != scheduler {
		t.Fatalf("Parse(%q) = %v, %v", scheduler, set, err)
	}
	for _, other := range []string{"api", "rooms", "worker", "all"} {
		for _, mixed := range []string{other + "," + scheduler, scheduler + "," + other} {
			if set, err := roles.Parse(mixed); err == nil {
				t.Errorf("Parse(%q) admitted %v", mixed, set)
			}
		}
	}
	legacy, err := roles.Parse("all")
	if err != nil || legacy&set != 0 {
		t.Fatalf("Parse(all) = %v, %v, includes scheduler = %v", legacy, err, legacy&set != 0)
	}
}
