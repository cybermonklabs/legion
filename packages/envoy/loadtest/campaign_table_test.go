package main

import (
	"slices"
	"strings"
	"testing"
)

func TestShapeTableReadsEachShapeAndEachCasesLadder(t *testing.T) {
	t.Parallel()
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Shapes) != 7 {
		t.Fatalf("read %d shapes, want 7", len(table.Shapes))
	}
	cache, ok := table.shape("ep-32-cache")
	if !ok || cache.DataCacheGB != 1500 || cache.Scope != "rerank" || len(cache.Restarts) != 3 || cache.Case != shapeAlone {
		t.Fatalf("ep-32-cache read as %+v (found %v), want an alone shape with its data cache, scope and three prewarm steps", cache, ok)
	}
	n4, _ := table.shape("n4-48")
	if n4.Derive == nil || n4.Derive.DiskType != "HYPERDISK_BALANCED" || n4.IOPS != 70000 {
		t.Fatalf("n4-48 read as %+v, want its derive onto Hyperdisk and its IOPS", n4)
	}
	for _, want := range []struct {
		c          shapeCase
		tier, name string
		base       string
	}{{shapeShared, "db-custom-96-638976", "shared-96", "prod-32"}, {shapeAlone, "db-custom-64-425984", "alone-64", "alone-32"}, {shapeAlone, "db-custom-96-638976", "alone-96", "alone-32"}} {
		ladder, err := table.ladderShape(want.c, want.tier)
		base, _ := table.shape(want.base)
		if err != nil || ladder.Name != want.name || ladder.Tier != want.tier || ladder.Case != want.c || ladder.Copy != tableCopyPrepared ||
			ladder.DiskType != "PD_SSD" || ladder.ReadLimitIOPS != table.LadderDiskLimits[want.tier].ReadLimitIOPS || ladder.ReadLimitIOPS == base.ReadLimitIOPS {
			t.Errorf("the %s ladder's %s read as %+v (%v), want %s's shape at the tier with the tier's own disk limits, named %s", want.c, want.tier, ladder, err, want.base, want.name)
		}
		if found, ok := table.ladderRun(want.name); !ok || found.Tier != want.tier {
			t.Errorf("the ladder run %s read as %+v (%v)", want.name, found, ok)
		}
	}
	if table.Fleet.Larger == nil || table.Fleet.Larger.Places != 4 {
		t.Fatalf("the fleet read as %+v, want its larger fleet of 4 places", table.Fleet)
	}
}

func TestShapeTableRefusesAMissingFieldOrAnUnknownValueByName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		names  []string
	}{
		{"a missing scope", func(m map[string]any) { delete(testTableShapeAt(m, 1), "scope") }, []string{"large-48", "scope"}},
		{"a missing tier", func(m map[string]any) { delete(testTableShapeAt(m, 0), "tier") }, []string{"prod-32", "tier"}},
		{"fleet arguments of no fleet", func(m map[string]any) { testTableShapeAt(m, 0)["fleet_args"] = []any{"--flag", "max_connections=2600"} }, []string{"prod-32", "fleet_args", "--flag"}},
		{"a fleet argument without a value", func(m map[string]any) { testTableShapeAt(m, 0)["fleet_args"] = []any{"--api-replicas"} }, []string{"prod-32", "fleet_args", "pairs"}},
		{"connections below 0", func(m map[string]any) { testTableShapeAt(m, 0)["max_connections"] = -1 }, []string{"prod-32", "max_connections", "-1"}},
		{"an unknown case", func(m map[string]any) { testTableShapeAt(m, 2)["case"] = "together" }, []string{"alone-32", "case", "together"}},
		{"an unknown copy", func(m map[string]any) { testTableShapeAt(m, 0)["copy"] = "fresh" }, []string{"prod-32", "copy", "fresh"}},
		{"an unknown restart", func(m map[string]any) { testTableShapeAt(m, 5)["restarts"] = []any{"reboot"} }, []string{"ep-32-cache", "reboot"}},
		{"a last restart with others behind it", func(m map[string]any) {
			testTableShapeAt(m, 5)["later_steps"], testTableShapeAt(m, 5)["second_run_last_restart"] = []any{"second"}, "restart"
		}, []string{"ep-32-cache", "second_run_last_restart", "is not the last of its restarts"}},
		{"a last restart of a second run that takes no later step", func(m map[string]any) {
			testTableShapeAt(m, 2)["second_run_last_restart"] = "restart"
		}, []string{"alone-32", "second_run_last_restart", "do not name second"}},
		{"a restart setting the session count", func(m map[string]any) {
			testTableShapeAt(m, 0)["restarts"] = []any{"restart:DISPATCH_MEANING_PREWARM_SESSIONS=4"}
		}, []string{"prod-32", "DISPATCH_MEANING_PREWARM_SESSIONS"}},
		{"a dispatch_env setting the session count", func(m map[string]any) {
			testTableShapeAt(m, 1)["dispatch_env"] = map[string]any{"DISPATCH_MEANING_PREWARM_SESSIONS": "4"}
		}, []string{"large-48", "DISPATCH_MEANING_PREWARM_SESSIONS"}},
		{"a dispatch_env setting the graph builds' memory", func(m map[string]any) {
			testTableShapeAt(m, 0)["dispatch_env"] = map[string]any{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": "8GB"}
		}, []string{"prod-32", "DISPATCH_MEANING_GRAPH_BUILD_MEMORY"}},
		{"a dispatch_env that names no vector arms", func(m map[string]any) {
			testTableShapeAt(m, 1)["dispatch_env"] = map[string]any{}
		}, []string{"large-48", "DISPATCH_MEANING_VECTOR_ARMS"}},
		{"a dispatch_env with the vector arms neither on nor off", func(m map[string]any) {
			testTableShapeAt(m, 3)["dispatch_env"] = map[string]any{"DISPATCH_MEANING_VECTOR_ARMS": "half"}
		}, []string{"n4-48", "DISPATCH_MEANING_VECTOR_ARMS"}},
		{"a restart setting the graph builds' workers", func(m map[string]any) {
			testTableShapeAt(m, 0)["restarts"] = []any{"restart:DISPATCH_MEANING_GRAPH_BUILD_WORKERS=2"}
		}, []string{"prod-32", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS"}},
		{"a tier whose memory the campaign does not know", func(m map[string]any) {
			testTableShapeAt(m, 5)["tier"] = "db-perf-optimized-N-6"
		}, []string{"ep-32-cache", "db-perf-optimized-N-6", "memory"}},
		{"an unknown field", func(m map[string]any) { testTableShapeAt(m, 3)["throughput_mbps"] = 1200 }, []string{"n4-48", "throughput_mbps"}},
		{"Hyperdisk with no IOPS", func(m map[string]any) { delete(testTableShapeAt(m, 4), "iops") }, []string{"n4-48-inrow", "iops"}},
		{"a derived copy with no derive", func(m map[string]any) { delete(testTableShapeAt(m, 3), "derive") }, []string{"n4-48", "derive"}},
		{"an unknown ladder tier", func(m map[string]any) { m["ladders"].(map[string]any)["alone"] = []any{"db-huge-1"} }, []string{"alone", "ladder", "db-huge-1"}},
		{"a case with no ladder", func(m map[string]any) { delete(m["ladders"].(map[string]any), "shared") }, []string{"shared", "ladder"}},
		{"a ladder of a case no shape has", func(m map[string]any) { m["ladders"].(map[string]any)["together"] = []any{} }, []string{"together"}},
		{"the one ladder of before", func(m map[string]any) { m["ladder"] = []any{"db-custom-96-638976"} }, []string{"ladder"}},
		{"a ladder tier named as a shape", func(m map[string]any) { testTableShapeAt(m, 6)["name"] = "shared-96" }, []string{"shared-96"}},
		{"a layout of neither A nor A'", func(m map[string]any) { testTableShapeAt(m, 5)["layout"] = "B" }, []string{"ep-32-cache", "layout", "B"}},
		{"a fleet with no larger one", func(m map[string]any) { delete(m["fleet"].(map[string]any), "larger") }, []string{"fleet", "larger"}},
		{"a missing write limit", func(m map[string]any) { delete(testTableShapeAt(m, 0), "write_limit_mibps") }, []string{"prod-32", "write_limit_mibps"}},
		{"a ladder tier with no disk limits", func(m map[string]any) {
			delete(m["ladder_disk_limits"].(map[string]any), "db-custom-96-638976")
		}, []string{"ladder_disk_limits", "db-custom-96-638976"}},
		{"a fleet flag that is not the fleet's", func(m map[string]any) {
			m["fleet"].(map[string]any)["args"] = []any{"--dispatch-image", "example.invalid/x@sha256:00"}
		}, []string{"fleet", "--dispatch-image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := testShapeTable()
			tc.change(table)
			_, err := readShapeTable(writeShapeTable(t, t.TempDir(), table))
			if err == nil {
				t.Fatalf("the table with %s was read", tc.name)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %s", err, name)
				}
			}
		})
	}
}

func TestAFleetOfSeveralServersOfEveryRoleIsRead(t *testing.T) {
	t.Parallel()
	want := []string{"--layout", "all", "--dispatch-replicas", "3", "--dispatch-cpu", "9", "--dispatch-memory", "24Gi", "--sql-proxy-cpu", "3"}
	args := make([]any, len(want))
	for i, a := range want {
		args[i] = a
	}
	table := testShapeTable()
	table["fleet"].(map[string]any)["args"] = args
	got, err := readShapeTable(writeShapeTable(t, t.TempDir(), table))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Fleet.Args, want) {
		t.Errorf("the fleet's args are %q, want %q", got.Fleet.Args, want)
	}
}
