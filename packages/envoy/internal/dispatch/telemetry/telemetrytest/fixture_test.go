package telemetrytest

import (
	"slices"
	"testing"
)

func TestGrantsByGranteeGivesEachGranteeOneGrant(t *testing.T) {
	t.Parallel()
	got, err := grantsByGrantee([]string{
		"GRANT SELECT ON events.a TO legion_reader",
		"GRANT SELECT, INSERT ON events.bus_in TO legion_bus_writer",
		"GRANT SELECT ON events.b TO legion_reader",
		"GRANT ALTER ROLE ON legion_reader TO legion_schema",
		"GRANT CLUSTER ON *.* TO legion_schema",
		"GRANT SELECT, INSERT, ALTER TABLE ON events.* TO legion_schema WITH GRANT OPTION",
		"GRANT CREATE ROLE ON * TO legion_schema",
	})
	want := []string{
		"GRANT SELECT ON events.a, SELECT ON events.b TO legion_reader",
		"GRANT SELECT, INSERT ON events.bus_in TO legion_bus_writer",
		"GRANT ALTER ROLE ON legion_reader, CLUSTER ON *.*, CREATE ROLE ON * TO legion_schema",
		"GRANT SELECT, INSERT, ALTER TABLE ON events.* TO legion_schema WITH GRANT OPTION",
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("grantsByGrantee = %q, %v; want %q", got, err, want)
	}
}

func TestGrantsByGranteeRefusesAGrantOfAnyOtherForm(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{
		"REVOKE SELECT ON events.a FROM legion_reader",
		"GRANT legion_reader TO legion_schema",
		"GRANT SELECT ON events.a",
		"GRANT SELECT ON events.a TO legion_reader, legion_dispatch_reader",
		"GRANT SELECT ON events.a TO legion_reader WITH ADMIN OPTION",
		"GRANT SELECT ON events.a TO legion_reader TO legion_schema",
		"GRANT SELECT ON `events`.`a b` TO legion_reader",
		" GRANT SELECT ON events.a TO legion_reader",
	} {
		if got, err := grantsByGrantee([]string{"GRANT SELECT ON events.b TO legion_reader", grant}); err == nil {
			t.Errorf("grantsByGrantee(%q) = %q, want an error", grant, got)
		}
	}
}
