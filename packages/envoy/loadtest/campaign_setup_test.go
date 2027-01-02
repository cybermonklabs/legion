package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCampaignRefusesBeforeItsFirstCreate(t *testing.T) {
	t.Parallel()
	t.Run("recall requires its launcher", func(t *testing.T) {
		cfg := campaignConfig{RecallCommand: "meaning-recall-check.sh", RecallInputs: []string{"meaning-recall-check.md"},
			RecallSource: "dispatch://example/artifact/check@v1", RecallCommit: testRecallCommit,
			RecallTime: campaignDuration(time.Minute), DryRun: true, DepthConstants: map[string]string{}}
		for _, name := range campaignCheckNames() {
			cfg.DepthConstants[name] = "api." + name
		}
		if err := checkRecallInputs(cfg); err == nil || !strings.Contains(err.Error(), "-recall-launcher") {
			t.Errorf("recall without its launcher returned %v, want a refusal naming -recall-launcher", err)
		}
		cfg.RecallLauncher = true
		if err := checkRecallInputs(cfg); err != nil {
			t.Errorf("recall with its launcher was refused: %v", err)
		}
		if err := checkRecallInputs(campaignConfig{}); err != nil {
			t.Errorf("a campaign without a recall check was refused: %v", err)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*testCampaign)
		names  string
	}{
		{"a recall command without its launcher", func(c *testCampaign) {
			c.start = slices.DeleteFunc(dropFlags(c.start, "-recall-goarch", "-recall-build-lock"), func(a string) bool { return a == "-recall-launcher" })
		}, "-recall-launcher"},
		{"a stub with no -query-delays", func(c *testCampaign) { c.tools.help = "usage: loadgen stub-embed\n" }, "-query-delays"},
		{"a private project's key", func(c *testCampaign) {
			if err := os.WriteFile(c.start[slices.Index(c.start, "-prepare-args")+1], []byte(`["--private-projects","ACME,BETA"]`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "--private-projects none alone, and it must be given. The copy finds by itself the projects that were private at the recovery point; for one switched to private since, restore from a newer recovery point"},
		{"an SQL file for every copy beside the A' copy's own", func(c *testCampaign) { giveBeforeMultiplySQL(t, c.start, "-prepare-args") }, "whose copy takes it from -aprime-sql"},
		{"an SQL file before the multiply for every Job", func(c *testCampaign) { giveBeforeMultiplySQL(t, c.start, "-up-args") }, "gives --before-multiply-sql, which the campaign sets itself"},
		{"no log view", func(c *testCampaign) { c.start = dropFlags(c.start, "-log-view") }, "-log-view is required"},
		{"a log view that is no view's name", func(c *testCampaign) { c.start = append(c.start, "-log-view", "example-view") }, `-log-view: -view "example-view" is not projects/`},
		{"no issue", func(c *testCampaign) { c.start = dropFlags(c.start, "-issue") }, "-issue is required"},
		{"an issue of no key", func(c *testCampaign) { c.start = append(c.start, "-issue", "EXAMPLE") }, `-issue "EXAMPLE" is not`},
		{"an issue over four digits", func(c *testCampaign) { c.start = append(c.start, "-issue", "EXAMPLE-10000") }, `-issue "EXAMPLE-10000" is not`},
		{"no list of the title check's columns", func(c *testCampaign) { c.start = dropFlags(c.start, "-title-check-accept") }, "-title-check-accept is required"},
		{"an empty list of the title check's columns", func(c *testCampaign) { c.start[slices.Index(c.start, "-title-check-accept")+1] = "" }, "names no column"},
		{"a pattern for the title check's columns", func(c *testCampaign) { c.start[slices.Index(c.start, "-title-check-accept")+1] = "comments.*" }, "no table.column"},
		{"the session titles among the title check's columns", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-title-check-accept")+1] = "comments.body,public.session_titles.title"
		}, "gap in the scrub"},
		{"no list of the public projects", func(c *testCampaign) { c.start = dropFlags(c.start, "-public-projects") }, "-public-projects is required"},
		{"a list of the public projects over 24 hours old", func(c *testCampaign) {
			c.public = nil
			if err := writeIndentedJSON(argAfter(c.start, "-public-projects"), publicProjects{ReadAt: c.clock.at.Add(-24*time.Hour - time.Second), Keys: testCopyProjects}); err != nil {
				t.Fatal(err)
			}
		}, "not within the 24 hours before"},
		{"a warm-up under 30 minutes", func(c *testCampaign) { c.start[slices.Index(c.start, "-warmup")+1] = "29m" }, "-warmup"},
		{"production's sessions of another hour", func(c *testCampaign) {
			if err := writeIndentedJSON(argAfter(c.start, "-session-spread"), testSessionSpread(testSchedule(46).Hour.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
		}, "is of the hour from 2026-11-30T23:00:00Z, and the load is of the hour from 2026-11-30T22:00:00Z"},
		{"a session's share in percent", func(c *testCampaign) { c.start = append(c.start, "-busiest-session-limit", "2.2") }, "-busiest-session-limit 2.2 is no share from 0 to 1"},
		{"a floor of sessions under none", func(c *testCampaign) { c.start = append(c.start, "-sessions-floor", "-1") }, "-sessions-floor -1 is no number of sessions"},
		{"no value of the version pass", func(c *testCampaign) { c.start = dropFlags(c.start, "-version-pass") }, "-version-pass is required"},
		{"a version pass that is on", func(c *testCampaign) { c.start = append(c.start, "-version-pass", "on") }, "-version-pass \"on\": every copy runs with DISPATCH_VERSION_PASS=off"},
		{"no session read rate", func(c *testCampaign) { c.start = append(c.start, "-prewarm-session-mibps", "0") }, "-prewarm-session-mibps"},
		{"no scope bytes for every run", func(c *testCampaign) { c.start[slices.Index(c.start, "-scope-bytes")+1] = "prod-32=3.6e12" }, "-scope-bytes"},
		{"no neighbour tier with a shape alone", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-tier")+1] = "" }, "-neighbour-tier"},
		{"a first-wave wait of no shape", func(c *testCampaign) { c.start = append(c.start, "-first-wave-waits", "db-huge-1") }, "-first-wave-waits"},
		{"a cold read rate of no shape", func(c *testCampaign) { c.start = append(c.start, "-cold-read-rate", "db-huge-1=2e9") }, "db-huge-1"},
		{"an older main commit as the base", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-base-commit")+1] = testOlderMainCommit
		}, testBaseCommit},
		{"shapes whose servers take out the rows of files", func(c *testCampaign) {
			table := testShapeTable()
			delete(testTableShapeAt(table, 1)["dispatch_env"].(map[string]any), campaignFileSearchEnv)
			testTableShapeAt(table, 3)["dispatch_env"].(map[string]any)[campaignFileSearchEnv] = "uploads"
			testTableShapeAt(table, 5)["restarts"] = []any{"restart:" + campaignFileSearchEnv + "=off"}
			c.start[slices.Index(c.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
		}, "the shape table's large-48, n4-48, ep-32-cache do not set DISPATCH_FILE_SEARCH to all"},
		{"a table with no rule", func(c *testCampaign) { c.tools.unruled = []string{"example_unruled"} }, "example_unruled"},
		{"no storage quota and no cap", func(c *testCampaign) { c.cluster.storage = 0 }, "-campaign-storage-cap"},
		{"a cap with no source", func(c *testCampaign) { c.start = append(c.start, "-campaign-storage-cap", "2052Gi") }, "-campaign-storage-cap-source"},
		{"a cap of no size", func(c *testCampaign) {
			c.start = append(c.start, "-campaign-storage-cap", "plenty", "-campaign-storage-cap-source", "dispatch://example/1")
		}, "-campaign-storage-cap"},
		{"no hub growth", func(c *testCampaign) {
			i := slices.Index(c.start, "-hub-growth")
			c.start = slices.Delete(c.start, i, i+2)
		}, "-hub-growth"},
		{"no dry run's collection time", func(c *testCampaign) { c.start = dropFlags(c.start, "-after-hour-collection") }, "-after-hour-collection"},
		{"no dry run's restart time", func(c *testCampaign) { c.start = dropFlags(c.start, "-after-hour-restart") }, "-after-hour-restart"},
		{"an item 2 bound of nothing", func(c *testCampaign) { c.start = append(c.start, "-after-hour-bound", "0s") }, "-after-hour-bound"},
		{"a hub growth with a stream of no growth", func(c *testCampaign) {
			hub := testHubStreams(testHubGrowth)
			delete(hub["streams"].([]any)[1].(map[string]any), "growth_bytes_per_hour")
			b, err := json.Marshal(hub)
			if err == nil {
				err = os.WriteFile(c.start[slices.Index(c.start, "-hub-growth")+1], b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "growth_bytes_per_hour"},
		{"no bound of a preparation's whole cost", func(c *testCampaign) { c.start = dropFlags(c.start, "-prepare-stop-first") }, "-prepare-stop-first"},
		{"none of the bounds of a preparation", func(c *testCampaign) {
			c.start = dropFlags(c.start, "-prepare-stop-first", "-prepare-hours", "-first-runs-by")
		}, "-prepare-stop-first"},
		{"a preparation's hours without a part", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-hours", strings.Replace(testPrepareHours, "fill=0.4/0.5/0.6,", "", 1))
		}, "-prepare-hours"},
		{"a preparation's slow hours under the expected ones", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-hours", strings.Replace(testPrepareHours, "indexes=0.5/0.8", "indexes=0.5/0.4", 1))
		}, "-prepare-hours"},
		{"a limit of a preparation's part under its slow hours", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-hours", strings.Replace(testPrepareHours, "indexes=0.5/0.8/1", "indexes=0.5/0.8/0.7", 1))
		}, "-prepare-hours"},
		{"a preparation's part without its limit", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-hours", strings.Replace(testPrepareHours, "indexes=0.5/0.8/1", "indexes=0.5/0.8", 1))
		}, "indexes=EXPECTED/SLOW/LIMIT"},
		{"limits that outlast the copy", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-hours", strings.Replace(testPrepareHours, "indexes=0.5/0.8/1", "indexes=0.5/0.8/81", 1))
		}, "takes 84.5 hours, and it ends after 72h0m0s"},
		{"limits whose copy costs more than its bound", func(c *testCampaign) {
			c.start = append(c.start, "-prepare-stop-first", "135")
		}, "costs $135.62, for its 4.5 hours and its 1x clone's -m1-life of 12h0m0s at $8.22 an hour each"},
		{"no time for the first runs", func(c *testCampaign) { c.start = dropFlags(c.start, "-first-runs-by") }, "-first-runs-by"},
		{"a bound of a copy's cost beside -recall-only", func(c *testCampaign) {
			c.start = append(testDryRunStart(c.start), "-recall-only", "-prepare-stop-first", "483")
		}, "prices no copy"},
		{"a hub growth beside -dry-run", func(c *testCampaign) { c.start = append(c.start, "-dry-run") }, "-hub-growth"},
		{"seed-shared's report beside -dry-run", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-hub-growth", "-recall-dry-run"), "-dry-run")
		}, "-dry-run-shared"},
		{"degraded causes of more answers than the route's", func(c *testCampaign) {
			testDegradedCauses(t, filepath.Dir(argAfter(c.start, "-dry-run-shared")), map[string]int64{searchClassBusy: testDegradedAnswers + 1})
		}, testDegradedRoute},
		{"a ruling on degraded causes at the start", func(c *testCampaign) {
			c.start = append(c.start, "-degraded-ruling", "dispatch://example/comment/degraded")
		}, "-degraded-ruling comes with -resume"},
		{"a window's ruling at the start", func(c *testCampaign) {
			c.start = append(c.start, "-window-ruling", "prod-32=first:dispatch://example/comment/window")
		}, "-window-ruling comes with -resume"},
		{"a ruling on a database's load at the start", func(c *testCampaign) {
			c.start = append(c.start, "-load-ruling", "dispatch://example/comment/load")
		}, "-load-ruling comes with -resume"},
		{"a catalog store beside a directory of snapshots", func(c *testCampaign) {
			c.start = append(c.start, "-catalog-store", "gs://example-bucket/catalog")
		}, "-catalog-store"},
		{"neither a catalog store nor a directory of snapshots", func(c *testCampaign) { c.start = dropFlags(c.start, "-catalog-snapshots") }, "-catalog-store"},
		{"a catalog store that is no Cloud Storage URL", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-catalog-snapshots"), "-catalog-store", "example-bucket/catalog")
		}, "gs://BUCKET"},
		{"the catalog flag neighbour-schema no longer takes", func(c *testCampaign) {
			b, err := json.Marshal([]string{"-schema-at", "0123456789abcdef", "-catalog", "/example/catalog.json"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-neighbour-schema-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-catalog"},
		{"snapshots among neighbour-schema's flags, which the campaign gives it", func(c *testCampaign) {
			b, err := json.Marshal([]string{"-schema-at", "0123456789abcdef", "-catalog-snapshots=/example/snapshots"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-neighbour-schema-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-catalog-snapshots"},
		{"no dry run's steps", func(c *testCampaign) { c.start = dropFlags(c.start, "-dry-run-steps") }, "-dry-run-steps"},
		{"a dry run's step with no end", func(c *testCampaign) {
			b, err := json.Marshal(map[string]any{"steps": []any{map[string]any{"step": "restore", "started_at": "2026-12-18T06:10:00Z", "ended_at": ""}}})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-dry-run-steps"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-dry-run-steps"},
		{"a ten-times record timing no step", func(c *testCampaign) {
			path := filepath.Join(t.TempDir(), "ten-times-prepare.json")
			if err := os.WriteFile(path, []byte(`{"steps": []}`), 0o644); err != nil {
				t.Fatal(err)
			}
			c.start = append(c.start, "-ten-times-steps", path)
		}, "-ten-times-steps"},
		{"a head whose store writes no leg's drop", func(c *testCampaign) {
			c.tools.migrations = map[string]string{campaignMigrations + "/20261222000000_related_checks_legs.up.sql": "ALTER TABLE related_checks ADD COLUMN cross_project_ms integer;\n"}
		}, "cross_project_dropped, cross_project_drop_reason"},
		{"a room too small for one least store", func(c *testCampaign) { c.cluster.storage = 400 << 30 }, "prod-32's first run's least store takes"},
		{"a quota of fewer claims than one hub beside the records claim", func(c *testCampaign) { c.cluster.claims = 3 }, "leaves the campaign 2 claims"},
		{"a given time whose attempt and rerun do not fit an instance's life", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-recall-time")+1] = "16h"
		}, "does not fit"},
		{"a depth with no constant", func(c *testCampaign) {
			i := slices.Index(c.start, "issue_x=api.issue_x")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "issue_x"},
		{"an empty neighbour prefix", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-prefix")+1] = "" }, "-neighbour-prefix"},
		{"no mark", func(c *testCampaign) { c.start = dropFlags(c.start, "-mark-sql") }, "-mark-sql"},
		{"a recall check from no commit", func(c *testCampaign) { c.start = dropFlags(c.start, "-recall-commit") }, "-recall-commit"},
		{"a check version no dry run ran", func(c *testCampaign) {
			if err := os.WriteFile(argAfter(c.start, "-recall-command"), []byte("synthetic launcher v2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "does not bind the prepared recall source's ordered content version"},
		{"a file split no dry run ran", func(c *testCampaign) {
			command := argAfter(c.start, "-recall-command")
			doc := filepath.Join(filepath.Dir(command), "meaning-recall-check.md")
			documentation, err := os.ReadFile(doc)
			if err != nil {
				t.Fatal(err)
			}
			launcher, err := os.ReadFile(command)
			if err != nil {
				t.Fatal(err)
			}
			writeRecallRetention(t, doc, documentation[:len(documentation)-1], 0o600)
			writeRecallRetention(t, command, append(slices.Clone(documentation[len(documentation)-1:]), launcher...), 0o600)
		}, "no dry run ran this check version"},
		{"a dry run that passed no documents' cap", func(c *testCampaign) {
			path := argAfter(c.start, "-recall-dry-run")
			proof, _, err := readStepFile[campaignCheckProof](path, "dry-run check", "a dry-run-check.json", false)
			if err == nil {
				proof.Inputs = slices.DeleteFunc(proof.Inputs, func(n string) bool { return n == "CB_RECALL_DOCUMENT_CAP" })
				var b []byte
				if b, err = json.Marshal(proof); err == nil {
					err = os.WriteFile(path, b, 0o644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "passed its check no CB_RECALL_DOCUMENT_CAP"},
		{"a matching recall-part proof whose check failed without an input refusal", func(c *testCampaign) {
			path := argAfter(c.start, "-recall-dry-run")
			proof, _, err := readStepFile[campaignCheckProof](path, "dry-run check", "a dry-run-check.json", false)
			if err != nil {
				t.Fatal(err)
			}
			proof.RecallOnly, proof.Failure = true, "has no result: the check exited 2"
			b, err := json.Marshal(proof)
			if err == nil {
				err = os.WriteFile(path, b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-recall-dry-run"},
		{"the filter count bound and cap of no kind, as the old check took them", func(c *testCampaign) {
			for _, name := range []string{"document_t", "document_cap", "comment_t", "comment_cap"} {
				i := slices.Index(c.start, name+"=api."+name)
				c.start = slices.Delete(c.start, i-1, i+1)
			}
			c.start = append(c.start, "-depth-constant", "t=api.t", "-depth-constant", "cap=api.cap")
		}, "document_t"},
		{"no constant for the documents' filter count bound", func(c *testCampaign) {
			i := slices.Index(c.start, "document_t=api.document_t")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "document_t"},
		{"no constant for the comments' cap", func(c *testCampaign) {
			i := slices.Index(c.start, "comment_cap=api.comment_cap")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "comment_cap"},
		{"no constant for the documents' row bound", func(c *testCampaign) {
			i := slices.Index(c.start, "document_r=api.document_r")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "document_r"},
		{"no constant for the comments' row bound", func(c *testCampaign) {
			i := slices.Index(c.start, "comment_r=api.comment_r")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "comment_r"},
		{"a malformed constant for the row bound", func(c *testCampaign) {
			c.start[slices.Index(c.start, "document_r=api.document_r")] = "document_r=document_r"
		}, "document_r=document_r"},
		{"request lines with no degraded mark", func(c *testCampaign) {
			path := filepath.Join(filepath.Dir(c.state), "request-lines.log")
			if err := os.WriteFile(path, []byte(strings.Join(searchAnswers(testCampaignSnapshot, 3, ""), "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}, searchDegradedField},
		{"no schedule", func(c *testCampaign) { c.start = dropFlags(c.start, "-schedule") }, "-schedule FILE is required"},
		{"no list of the other databases' releases", func(c *testCampaign) { c.start = dropFlags(c.start, "-neighbour-releases") }, "-neighbour-releases is required"},
		{"a dry run with no list of the other databases' releases", func(c *testCampaign) {
			c.start = dropFlags(testDryRunStart(c.start), "-neighbour-releases")
		}, "-neighbour-releases is required"},
		{"a release with no share", func(c *testCampaign) {
			if err := os.WriteFile(argAfter(c.start, "-neighbour-releases"), []byte(`[{"at":"2026-12-19T00:00:00Z","what":"example"}]`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "-neighbour-releases"},
		{"a full count with no schedule", func(c *testCampaign) {
			c.start = append(dropFlags(testDryRunStart(c.start), "-schedule"), "-rehearsal", "no schedule yet")
		}, "-schedule-full-count goes with -schedule"},
		{"a rehearsal that is no dry run", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-schedule", "-schedule-full-count"), "-rehearsal", "no schedule yet")
		}, "-rehearsal goes with -dry-run"},
		{"a schedule of an hour not wholly read", func(c *testCampaign) {
			doc := testSchedule(46)
			doc.Source.Complete = false
			b, err := json.Marshal(doc)
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-schedule"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "source.complete"},
		{"a scheduled window past the hour", func(c *testCampaign) { c.start[slices.Index(c.start, "-window")+1] = "61m" }, "-window 1h1m0s"},
		{"a scheduled window of part of a minute", func(c *testCampaign) { c.start[slices.Index(c.start, "-window")+1] = "90s" }, "-window 1m30s"},
		{"a reserve of no line of a quota", func(c *testCampaign) { c.start = append(c.start, "-room-reserve", "cpu=21,disks=3") }, "disks=3"},
		{"a reserve of no amount", func(c *testCampaign) { c.start = append(c.start, "-room-reserve", "memory=plenty") }, "memory=plenty"},
		{"a quota of fewer CPUs than a run asks for", func(c *testCampaign) { c.cluster.lines = campaignAsk{quotaCPU: 99} }, "100 CPUs of requests.cpu"},
		{"a quota that holds a run only without the reserve", func(c *testCampaign) {
			c.cluster.lines = campaignAsk{quotaMemory: 250 << 30}
			c.start = append(c.start, "-room-reserve", "cpu=21,memory=51Gi")
		}, "51Gi of it kept for others"},
		{"a dry run's quota of fewer Services than a run asks for", func(c *testCampaign) {
			c.start, c.cluster.lines = testDryRunStart(c.start), campaignAsk{quotaServices: 15}
		}, "16 of services"},
		{"a dry run's quota of fewer claims than one hub beside the records claim", func(c *testCampaign) {
			c.start, c.cluster.claims = testDryRunStart(c.start), 3
		}, "3 of persistentvolumeclaims"},
		{"no Auth Proxy", func(c *testCampaign) {
			c.start = dropFlags(c.start, "-sql-proxy-image", "-sql-proxy-service-account", "-sql-proxy-admin-address", "-sql-proxy-version")
		}, "-sql-proxy-image"},
		{"an Auth Proxy with no ServiceAccount", func(c *testCampaign) { c.start = dropFlags(c.start, "-sql-proxy-service-account") }, "-sql-proxy-service-account"},
		{"an Auth Proxy with no address of Google's APIs", func(c *testCampaign) { c.start = dropFlags(c.start, "-sql-proxy-admin-address") }, "-sql-proxy-admin-address"},
		{"no version of production's Auth Proxy", func(c *testCampaign) { c.start = dropFlags(c.start, "-sql-proxy-version") }, "-sql-proxy-version"},
		{"an Auth Proxy of another version than production's", func(c *testCampaign) { c.start[slices.Index(c.start, "-sql-proxy-version")+1] = "2.27.0" }, "2.27.0"},
		{"an Auth Proxy's image with no digest", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-sql-proxy-image")+1] = "registry.example.com/cloud-sql-proxy:" + testSQLProxyVersion
		}, "-sql-proxy-image"},
		{"an Auth Proxy's size that is no whole number of CPUs", func(c *testCampaign) { c.start = append(c.start, "-driver-sql-proxy-cpu", "500m") }, "-driver-sql-proxy-cpu"},
		{"a dry run's Auth Proxy with no ServiceAccount", func(c *testCampaign) {
			c.start = append(testDryRunStart(c.start), "-sql-proxy-image", argAfter(c.start, "-sql-proxy-image"), "-sql-proxy-admin-address", "192.0.2.8")
		}, "-sql-proxy-service-account"},
		{"an Auth Proxy's size with no Auth Proxy", func(c *testCampaign) { c.start = append(testDryRunStart(c.start), "-sql-proxy-cpu", "4") }, "-sql-proxy-cpu"},
		{"an Auth Proxy beside a driver on the default compute class", func(c *testCampaign) {
			path := filepath.Join(t.TempDir(), "up-args.json")
			if err := os.WriteFile(path, []byte(`["--listener-image", "example.invalid/listener"]`), 0o644); err != nil {
				t.Fatal(err)
			}
			c.start = append(dropFlags(c.start, "-up-args"), "-up-args", path)
		}, "--runner-compute-class"},
		{"the Auth Proxy among up's flags", func(c *testCampaign) {
			c.start = withCampaignArgs(t, c.start, "-up-args", "--sql-proxy-image", argAfter(c.start, "-sql-proxy-image"))
		}, "--sql-proxy-image"},
		{"a schedule start minute among the replay's flags", func(c *testCampaign) {
			b, err := json.Marshal([]string{"--mix", "/example/mix.json", "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak",
				"--schedule-start-minute", "3"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-replay-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "--schedule-start-minute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			tc.change(c)
			err := c.run(c.start...)
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the campaign with %s ended with %v, want a refusal naming %s", tc.name, err, tc.names)
			}
			if len(c.cluster.creates) != 0 {
				t.Errorf("the campaign with %s made %v", tc.name, c.cluster.creates)
			}
		})
	}
}

func TestCampaignTakesARestartOnlyInsideItsStepsWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at    string
		taken bool
	}{{"1200s", false}, {"1800s", false}, {"1801s", true}, {"2100s", true}, {"3599s", true}, {"3600s", false}} {
		t.Run(tc.at, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			c.start = append(testDryRunStart(c.start), "-warmup", "1800s", "-prewarm-duration", "1800s", "-prewarm-at", tc.at)
			c.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.State == jobCreating })
			}
			err := c.run(c.start...)
			if tc.taken {
				if !errors.Is(err, errFakeCampaignCrash) {
					t.Errorf("a restart %s into steps of a 1800s warm-up and a 1800s window ended the start with %v, want it taken", tc.at, err)
				}
				return
			}
			at, parseErr := time.ParseDuration(tc.at)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			for _, names := range []string{"-prewarm-at " + at.String(), "-warmup 30m0s", "-prewarm-duration 30m0s", "more than 30m0s and less than 1h0m0s"} {
				if err == nil || !strings.Contains(err.Error(), names) {
					t.Errorf("a restart %s into steps of a 1800s warm-up and a 1800s window ended the start with %v, want a refusal naming %q", tc.at, err, names)
				}
			}
			if len(c.cluster.creates) != 0 {
				t.Errorf("the refused start made %v", c.cluster.creates)
			}
		})
	}
}

func TestCampaignScheduledWindowHoldsTheBusiestMinuteEighth(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		busiest int
		window  time.Duration
		want    int
	}{{46, 15 * time.Minute, 39}, {3, 15 * time.Minute, 0}, {58, 15 * time.Minute, 45}, {46, time.Hour, 0}, {20, 5 * time.Minute, 16}, {59, time.Minute, 59}} {
		if got := scheduleWindowStart(c.busiest, c.window); got != c.want {
			t.Errorf("a %s window around the busiest minute %d starts at minute %d, want %d", c.window, c.busiest, got, c.want)
		}
	}
}

func TestCampaignRehearsalRunsWithNoScheduleAndSaysSo(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	why, passWhy := "the head carries no pass indexes yet", "no server packs a version, whatever production does"
	tc.start = append(dropFlags(testDryRunStart(tc.start), "-schedule", "-schedule-full-count", "-neighbour-releases"), "-rehearsal", why, "-version-pass-reason", passWhy)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the rehearsal ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Config.Rehearsal != why || st.Config.Schedule != "" {
		t.Errorf("the rehearsal's state records the rehearsal %q and the schedule %q, want %q and none", st.Config.Rehearsal, st.Config.Schedule, why)
	}
	runs := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		runs++
		for _, flag := range []string{"--schedule", "--schedule-start-minute", "--neighbour-start-minute"} {
			if slices.Contains(tc.cluster.jobs[j.Name].args, flag) {
				t.Errorf("the rehearsal's run %s takes %s: %v", j.Name, flag, tc.cluster.jobs[j.Name].args)
			}
		}
		rec, _, err := readStepFile[shapeRunRecord](filepath.Join(j.Dir, shapeRunRecordFile), "run", "a run's record", false)
		if pass, _ := rec.versionPass(); err != nil || pass.Value != "off" || pass.Rule != "the value given with -version-pass: "+passWhy {
			t.Errorf("the rehearsal's run %s records the version pass %+v (%v), want off for the reason given, %q", j.Name, pass, err, passWhy)
		}
	}
	if runs == 0 || len(tc.tools.reports) == 0 {
		t.Fatalf("the rehearsal made %d runs and %d shapes reports, want some of each", runs, len(tc.tools.reports))
	}
	if len(tc.tools.hours) != 0 || strings.Contains(testCampaignResult(t, tc), "no reading of the hours of the other databases' load") {
		t.Errorf("the rehearsal, given no releases, read the hours of the other databases' load %+v or was voided for want of them", tc.tools.hours)
	}
	for _, args := range tc.tools.reports {
		if argAfter(args, "-rehearsal") != why {
			t.Errorf("the rehearsal's shapes report took %v, want -rehearsal %q", args, why)
		}
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile)); err != nil || !strings.Contains(string(b), "a rehearsal ("+why+")") {
		t.Errorf("the rehearsal's %s does not say it is one: %v\n%s", campaignResultFile, err, b)
	}
}

func TestCampaignRehearsalRunsWithNoRecallCheckAndSaysSo(t *testing.T) {
	t.Parallel()
	const said = "no recall check ran, the plan asks for none, and recall was not measured at this size"
	tc := newTestCampaign(t, nil)
	if err := tc.run(testNoCheckRehearsal(tc, "a first try")...); err != nil {
		t.Fatalf("the rehearsal with no recall check ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	runs := 0
	for _, name := range tc.cluster.creates {
		switch tc.cluster.jobs[name].role {
		case campaignRoleRecall:
			t.Errorf("the rehearsal with no recall check made the check's Job %s", name)
		case campaignRoleShape:
			runs++
		}
	}
	if runs == 0 || len(tc.tools.reports) == 0 || len(st.Dumps[0].Copies) == 0 {
		t.Fatalf("the rehearsal made %d runs, %d reports and %d copies, want some of each", runs, len(tc.tools.reports), len(st.Dumps[0].Copies))
	}
	for _, cp := range st.Dumps[0].Copies {
		if cp.Recall == nil || cp.Recall.NotRun != said {
			t.Errorf("the state says of the copy %s's check %+v, want %q", cp.Key, cp.Recall, said)
		}
	}
	files := []string{filepath.Join(st.Reports[len(st.Reports)-1], shapesReportMarkdownFile), filepath.Join(st.Reports[len(st.Reports)-1], shapesReportFile)}
	for _, name := range []string{campaignStateFile, campaignResultFile, campaignPostDatabase, campaignPostStorage} {
		files = append(files, filepath.Join(tc.state, name))
	}
	for _, file := range files {
		if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), said) {
			t.Errorf("%s does not say %q (%v):\n%s", filepath.Base(file), said, err, b)
		}
	}
	if d := reportDecision(t, st.Reports[len(st.Reports)-1]); !strings.Contains(d, said) || strings.Contains(d, "has given no record") {
		t.Errorf("the last report's decision is %q, want it to say %q in place of a check that gave no record", d, said)
	}
}

func TestPaidCampaignPlansRunsAndNamesAShapeWithNoRecallCheck(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.shipped = true
	if err := tc.run(testNoCheckStart(tc.start)...); err != nil {
		t.Fatalf("the counted campaign with no recall check ended with %v; it printed:\n%s", err, &tc.out)
	}
	if st := tc.stateNow(); st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the counted campaign's outcome is %+v, want a named shape", st.Outcome)
	}
	var plan campaignPlan
	if err := readJSONFile(filepath.Join(tc.state, "estimate-plan.json"), &plan); err != nil || len(plan.Waves) == 0 || len(plan.Recalls) != 0 || plan.RecallS != 0 {
		t.Errorf("the plan (%v) has %d waves, the recall checks %+v and %g s for one, want waves alone", err, len(plan.Waves), plan.Recalls, plan.RecallS)
	}
	for name, j := range tc.cluster.jobs {
		if j.role == campaignRoleRecall || slices.ContainsFunc(j.args, func(a string) bool { return a == "--pause-after-measured" || strings.Contains(a, "recall") }) {
			t.Errorf("the Job %s, a %s's, runs or waits for a recall check: %v", name, j.role, j.args)
		}
	}
}

func TestCampaignRefusesAnOldStartFilesRecallCheck(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.shipped = true
	err := tc.run(tc.start...)
	if err == nil || len(tc.cluster.creates) != 0 {
		t.Fatalf("a start with the recall check's flags ended with %v and made %v, want its refusal", err, tc.cluster.creates)
	}
	for _, want := range []string{"no recall check", "-recall-command", "-recall-launcher", "-recall-time", "-depth-constant"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %s", err, want)
		}
	}
}

func TestStartAsksForTheRehearsalsReportAndACountedOneForSeedSharedsToo(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	rehearsal := argAfter(tc.start, "-rehearsal-report")
	refused := func(what, flag string, start []string) {
		t.Helper()
		if err := tc.run(start...); err == nil || !strings.Contains(err.Error(), flag+" SHAPES_JSON") || len(tc.cluster.creates) != 0 {
			t.Errorf("%s ended with %v and made %v, want a refusal that asks for %s SHAPES_JSON", what, err, tc.cluster.creates, flag)
		}
	}
	counted := testNoCheckStart(tc.start)
	refused("a counted start with seed-shared's report alone", "-rehearsal-report", dropFlags(counted, "-rehearsal-report"))
	refused("a counted start with the rehearsal's report alone", "-dry-run-shared", dropFlags(counted, "-dry-run-shared"))

	table := testShapeTable()
	table["shapes"].([]any)[0].(map[string]any)["name"] = "seed-shared"
	shared := append(testNoCheckStart(testDryRunStart(tc.start)), "-table", writeShapeTable(t, t.TempDir(), table), "-first-wave-waits", "seed-shared")
	refused("a start of seed-shared with no report", "-rehearsal-report", dropFlags(shared, "-rehearsal-report"))
	if err := tc.run(shared...); err != nil {
		t.Fatalf("seed-shared with the rehearsal's report ended with %v; it printed:\n%s", err, &tc.out)
	}
	b, err := os.ReadFile(rehearsal)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{testRehearsalRun, testRecallCommit, testBaseCommit, sha256Hex(b)} {
		if !strings.Contains(tc.out.String(), want) {
			t.Errorf("the start does not print %s of the rehearsal's report:\n%s", want, &tc.out)
		}
	}
}

func TestCampaignGivesEachRunTheAuthProxyAndKeepsItAcrossAResume(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"void-cpu"}})
	image := argAfter(tc.start, "-sql-proxy-image")
	tc.cluster.crashAt = 6
	if err := tc.run(append(tc.start, "-sql-proxy-cpu", "10", "-driver-sql-proxy-cpu", "20", "-driver-sql-proxy-memory", "6Gi")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the issue pod's loss", err)
	}
	tc.cluster.crashAt = 0
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the resumed campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	want := campaignSQLProxy{Image: image, ServiceAccount: "example-proxy", AdminAddress: "192.0.2.8", Version: testSQLProxyVersion, CPU: "10", DriverCPU: "20", DriverMemory: "6Gi"}
	if st.Config.SQLProxy == nil || *st.Config.SQLProxy != want {
		t.Errorf("the resumed campaign's state keeps the proxy %+v, want %+v", st.Config.SQLProxy, want)
	}
	for name, j := range tc.cluster.jobs {
		proxied := slices.ContainsFunc(j.args, func(a string) bool { return strings.Contains(a, "sql-proxy") })
		if j.role != campaignRoleShape {
			if proxied {
				t.Errorf("the %s Job %s, which drives no load, takes the proxy: %v", j.role, name, j.args)
			}
			continue
		}
		cpu := map[bool]string{true: "4", false: "10"}[argAfter(j.args, "--api-replicas") == "6"]
		for flag, value := range map[string]string{"--sql-proxy-image": image, "--sql-proxy-service-account": "example-proxy", "--sql-proxy-admin-address": "192.0.2.8",
			"--sql-proxy-cpu": cpu, "--driver-sql-proxy-cpu": "20", "--driver-sql-proxy-memory": "6Gi"} {
			if got := checkArgs(j.args, flag); !slices.Equal(got, []string{value}) {
				t.Errorf("%s's %s run of %s API servers took %s %q, want %s once", j.shape, j.kind, argAfter(j.args, "--api-replicas"), flag, got, value)
			}
		}
	}
	if jobOfState(st, "large-48", shapeKindRerun) == nil {
		t.Fatal("no run went on the larger fleet, whose own size of the proxy this test is of")
	}
	for _, args := range tc.tools.reports {
		if argAfter(args, "-sql-proxy-version") != testSQLProxyVersion {
			t.Errorf("a shapes report is not told production's version: %v", args)
		}
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the outcome is %+v, want prod-32 named: each run went through the proxy", st.Outcome)
	}
}

const testBeforeMultiplySQL = "create index example on example (id);\n"

func giveBeforeMultiplySQL(t *testing.T, start []string, flag string) {
	t.Helper()
	file := argAfter(start, flag)
	var args []string
	if err := readJSONFile(file, &args); err != nil {
		t.Fatal(err)
	}
	sql := filepath.Join(t.TempDir(), "before.sql")
	if err := os.WriteFile(sql, []byte(testBeforeMultiplySQL), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeIndentedJSON(file, append(args, "--before-multiply-sql", sql)); err != nil {
		t.Fatal(err)
	}
}

// TestCampaignGivesEachCopyTheSQLFileOfItsPrepareArgs reads the file that the copy's Job names, which must be
// the one that the campaign kept: the operator's own can change before the Job is made.
func TestCampaignGivesEachCopyTheSQLFileOfItsPrepareArgs(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	start := append(dropFlags(testDryRunStart(tc.start), "-aprime-sql"), testShapesNamed(t, "prod-32")...)
	giveBeforeMultiplySQL(t, start, "-prepare-args")
	if err := tc.run(start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	copies := 0
	for name, j := range tc.cluster.jobs {
		if j.role != campaignRolePrepare {
			if slices.Contains(j.args, "--before-multiply-sql") {
				t.Errorf("the Job %s, which prepares no copy, takes the SQL file: %v", name, j.args)
			}
			continue
		}
		copies++
		file := argAfter(j.args, "--before-multiply-sql")
		if b, err := os.ReadFile(file); err != nil || string(b) != testBeforeMultiplySQL || !strings.HasPrefix(file, tc.state) {
			t.Errorf("the copy's Job %s takes the SQL file %q, which holds %q, %v; want the one kept under %s", name, file, b, err, tc.state)
		}
	}
	if copies == 0 {
		t.Error("the campaign made no copy")
	}
}

func TestCampaignDryRunConnectsDirectlyAndSaysSo(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"void-cpu"}})
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	for name, j := range tc.cluster.jobs {
		if slices.ContainsFunc(j.args, func(a string) bool { return strings.Contains(a, "sql-proxy") }) {
			t.Errorf("the dry run's Job %s takes a proxy that the dry run was not given: %v", name, j.args)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil || !strings.Contains(string(b), "connected directly") || strings.Contains(string(b), "did not connect as production does") {
		t.Errorf("the dry run's %s does not say that it connected directly, or holds a run void for it: %v\n%s", campaignResultFile, err, b)
	}
	proxied := newTestCampaign(t, nil)
	if err := proxied.run(append(testDryRunStart(proxied.start), "-sql-proxy-image", argAfter(proxied.start, "-sql-proxy-image"),
		"-sql-proxy-service-account", "example-proxy", "-sql-proxy-admin-address", "192.0.2.8")...); err != nil {
		t.Fatalf("the dry run through the proxy ended with %v; it printed:\n%s", err, &proxied.out)
	}
	if b, err = os.ReadFile(filepath.Join(proxied.state, campaignResultFile)); err != nil || strings.Contains(string(b), "connected directly") {
		t.Errorf("the %s of a dry run through the proxy says that it connected directly: %v", campaignResultFile, err)
	}
}

func TestCampaignPlansStepFourAtItsOwnSessionCount(t *testing.T) {
	t.Parallel()
	table := testShapeTable()
	large := testTableShapeAt(table, 1)
	large["scope"], large["restarts"] = tableScopeRerank, []any{"restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs"}
	c := testStoreCampaign(t, table)
	c.st.Config.PrewarmProbeMs = 0.1
	for _, tc := range []struct {
		shape     string
		one       int
		rate, end float64
	}{{"prod-32", 3, 2e9, 1800}, {"large-48", 1, 6e9, 600}} {
		shape, _ := c.table.shape(tc.shape)
		p := c.prewarmPlan(shape, campaignPlannedRun{Shape: tc.shape, Kind: shapeKindFirst})
		s := p.step4
		if s == nil || s.Step != "restart" || s.Sessions != 3 || s.StepOneSessions != tc.one || s.StepOneRate != 2e9 || s.Rate != tc.rate || s.PlannedEndS != tc.end {
			t.Errorf("%s's step 4 is planned as %+v, want 3 sessions against step 1's %d, the 2 GB/s step-1 rate scaled to %g B/s, ending at %g s", tc.shape, s, tc.one, tc.rate, tc.end)
		}
	}
}

func TestCampaignPlansEachLaterStepWithItsOwnWarmUp(t *testing.T) {
	t.Parallel()
	const (
		headroomSteps = 2
		lists         = time.Hour
	)
	for _, tc := range []struct {
		shape                           string
		warmup, headroom, prewarm, want time.Duration
	}{
		{"prod-32", 30 * time.Minute, 15 * time.Minute, 30 * time.Minute, headroomSteps*(lists+45*time.Minute) + lists + time.Hour},
		{"prod-32", 30 * time.Minute, 15 * time.Minute, time.Hour, headroomSteps*(lists+45*time.Minute) + lists + 90*time.Minute},
		{"ep-32-cache", 30 * time.Minute, 15 * time.Minute, 30 * time.Minute, headroomSteps*(lists+45*time.Minute) + 3*(lists+time.Hour)},
		{"ep-32-cache", 30 * time.Minute, 15 * time.Minute, time.Hour, headroomSteps*(lists+45*time.Minute) + 3*(lists+90*time.Minute)},
		{"ep-32-cache", 30 * time.Minute, 15 * time.Minute, 20 * time.Minute, headroomSteps*(lists+45*time.Minute) + 3*lists + time.Hour + 2*50*time.Minute},
		{"ep-32-cache", time.Hour, 15 * time.Minute, 30 * time.Minute, headroomSteps*(lists+75*time.Minute) + 3*(lists+90*time.Minute)},
	} {
		c := testStoreCampaign(t, testShapeTable())
		cfg := &c.st.Config
		cfg.Warmup, cfg.HeadroomDuration, cfg.PrewarmDuration = campaignDuration(tc.warmup), campaignDuration(tc.headroom), campaignDuration(tc.prewarm)
		shape, _ := c.table.shape(tc.shape)
		if got := c.laterSteps(shape, campaignPlannedRun{Shape: tc.shape, Kind: shapeKindFirst, Headroom: true}); got != tc.want {
			t.Errorf("%s's steps after its window, %d headroom steps of %s and %d restart steps of %s, each after the hour of its lists and its own warm-up of %s, are planned at %s, want %s",
				tc.shape, headroomSteps, tc.headroom, len(shape.Restarts), tc.prewarm, tc.warmup, got, tc.want)
		}
		c.tools = podCampaignTools{}
		plan, err := c.plan(t.Context(), filepath.Join(t.TempDir(), "plan.json"), testCampaignSnapshot, testCampaignSnapshot,
			[]campaignPlannedRun{{Shape: tc.shape, Kind: shapeKindFirst}}, true, func(string) string { return "" }, nil)
		if err != nil {
			t.Fatal(err)
		}
		run := plan.Waves[0].Runs[0]
		if got := run.End.Sub(run.ReplayStart) - lists - time.Duration(cfg.Warmup+cfg.Window); got != tc.want {
			t.Errorf("campaign-plan holds %s's instance for %s after its window, want %s: %d headroom steps of %s and %d restart steps of %s, each after the hour of its lists and its own warm-up of %s",
				tc.shape, got, tc.want, headroomSteps, tc.headroom, len(shape.Restarts), tc.prewarm, tc.warmup)
		}
	}
}

func TestCampaignRecordsWhereItsVersionPassValueComesFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		config campaignConfig
		want   string
	}{
		{campaignConfig{}, "the value given with -version-pass"},
		{campaignConfig{DryRun: true}, "the value given with -version-pass, for a dry run"},
		{campaignConfig{DryRun: true, Rehearsal: "a first try"}, "the value given with -version-pass, for a rehearsal: a first try"},
		{campaignConfig{VersionPassReason: "the plan names it"}, "the value given with -version-pass: the plan names it"},
		{campaignConfig{DryRun: true, Rehearsal: "a first try", VersionPassReason: "the plan names it"}, "the value given with -version-pass: the plan names it"},
	} {
		tc.config.VersionPass = "off"
		c := &campaign{st: &campaignState{Config: tc.config}}
		if got := c.versionPass(); got.Value != "off" || got.Rule != tc.want {
			t.Errorf("a campaign (dry run %t, rehearsal %q, reason %q) records the version pass %q by the rule %q, want off by %q",
				tc.config.DryRun, tc.config.Rehearsal, tc.config.VersionPassReason, got.Value, got.Rule, tc.want)
		}
	}
}

func TestCampaignStartsEachRunWithProductionsSettingsForItsShape(t *testing.T) {
	t.Parallel()
	table := testShapeTable()
	prod, n4, inrow, small := testTableShapeAt(table, 0), testTableShapeAt(table, 3), testTableShapeAt(table, 4), testTableShapeAt(table, 6)
	prod["read_limit_iops"], prod["read_limit_mibps"] = 31920, 654.7
	n4["read_limit_iops"], n4["read_limit_mibps"] = 70000, 1200
	inrow["read_limit_iops"], inrow["read_limit_mibps"] = 6000, 1200
	small["tier"] = "db-custom-2-7680"
	n4["search_pages_warm_bytes"], testTableShapeAt(table, 2)["search_pages_warm_bytes"] = 69793218560, 69793218560
	c := testStoreCampaign(t, table)
	c.dir, c.now = t.TempDir(), func() time.Time { return testCampaignSnapshot }
	c.st.Config.Project, c.st.Config.DispatchImage, c.st.Config.Namespace = "example-project", "example.invalid/envoy@sha256:aa", "dispatch-scratch"
	c.st.Config.PrewarmAt = campaignDuration(35 * time.Minute)
	c.st.Config.PrepareArgs, c.st.Config.PublicProjects = []string{"--multiple", "10", "--private-projects", "none"}, "inputs/public-projects.json"
	c.st.Checks = &campaignChecks{BaseImage: "example.invalid/envoy@sha256:bb"}
	ready := testCampaignSnapshot.Add(time.Hour)
	d := &campaignDump{Index: 1, Copies: []*campaignCopy{
		{Key: tableCopyPrepared, Role: campaignRolePrepare, Instance: "loadtest-prep", Ready: &ready, Shapes: []string{"prod-32", "ep-32-cache", "shared-64", "alone-64"}},
		{Key: tableCopyAPrime, Role: campaignRolePrepare, Instance: "loadtest-aprime", Ready: &ready, Shapes: []string{"n4-48-inrow"}},
		{Key: "derived-1", Role: campaignRoleDerive, Instance: "loadtest-derived", Ready: &ready, Shapes: []string{"n4-48"}},
	}}
	writeTestGraphKinds(t, c, d.Index)
	pairs := func(args []string, flag string) map[string]string {
		out := map[string]string{}
		for k, a := range args {
			if a == flag && k+1 < len(args) {
				name, value, _ := strings.Cut(args[k+1], "=")
				out[name] = value
			}
		}
		return out
	}
	settings := func(memory, cpus, scope, sessions string) map[string]string {
		return map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": memory, "DISPATCH_MEANING_GRAPH_BUILD_CPUS": cpus,
			"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "0",
			"DISPATCH_MEANING_PREWARM_SCOPE":       scope, "DISPATCH_MEANING_PREWARM_SESSIONS": sessions, "DISPATCH_VERSION_PASS": "off"}
	}
	warmed := settings("96GB", "6", "graphs", "3")
	warmed[tableSearchPagesWarmEnv] = "69793218560"
	for _, tc := range []struct {
		shape string
		want  map[string]string
	}{
		{"prod-32", settings("52GB", "4", "graphs", "1")},
		{"n4-48", warmed},
		{"n4-48-inrow", settings("96GB", "6", "graphs", "2")},
		{"ep-32-cache", settings("64GB", "4", tableScopeRerank, "3")},
		{"shared-64", settings("1920MB", "1", "graphs", "3")},
		{"alone-64", settings("104GB", "8", "graphs", "3")},
	} {
		kind := shapeKindFirst
		if tc.shape == "alone-64" {
			kind = shapeKindLadder
		}
		args, restarts, _, err := c.shapeArgs(d, campaignPlannedRun{Shape: tc.shape, Kind: kind, Fleet: c.table.Fleet.Name, Job: "r-" + tc.shape}, 1, nil, false)
		if err != nil {
			t.Fatalf("%s: %v", tc.shape, err)
		}
		if private, public := argAfter(args, "--private-projects"), argAfter(args, "--public-projects"); private != "none" || public != c.st.Config.PublicProjects {
			t.Errorf("%s's run takes --private-projects %q and --public-projects %q, want none and the campaign's reading", tc.shape, private, public)
		}
		if got := pairs(args, "--production-env"); !maps.Equal(got, tc.want) {
			t.Errorf("%s's run starts its servers with production's settings %v, want %v", tc.shape, got, tc.want)
		}
		if got, want := pairs(args, "--dispatch-env"), map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": "on", "DISPATCH_FILE_SEARCH": "all"}; !maps.Equal(got, want) {
			t.Errorf("%s's run takes --dispatch-env %v, want its table entry's %v", tc.shape, got, want)
		}
		if len(restarts) == 0 {
			t.Errorf("%s's %s run takes no restart", tc.shape, kind)
		}
		for _, s := range restarts {
			if want := tc.want["DISPATCH_MEANING_PREWARM_SESSIONS"]; strconv.Itoa(s.Sessions) != want || !strings.Contains(s.Restart, "DISPATCH_MEANING_PREWARM_SESSIONS="+want) {
				t.Errorf("%s's restart %s carries %d sessions, want the first start's %s", tc.shape, s.Restart, s.Sessions, want)
			}
		}
	}
	args, _, _, err := c.shapeArgs(d, campaignPlannedRun{Shape: "prod-32", Kind: shapeKindControl, Fleet: c.table.Fleet.Name, Job: "r-control"}, 1, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pairs(args, "--production-env"), map[string]string{"DISPATCH_VERSION_PASS": "off", "DISPATCH_FILE_SEARCH": "all"}; !maps.Equal(got, want) {
		t.Errorf("the base's control takes --production-env %v, want %v alone: its build runs the version pass and holds the copy's rows of files too, and no other setting of the head's shape is its own", got, want)
	}
	if slices.Contains(args, "--dispatch-env") {
		t.Errorf("the base's control takes settings of the head's build: %v", args)
	}
}

func TestCampaignGivesEachRunTheServersAndConnectionsOfItsShape(t *testing.T) {
	t.Parallel()
	table := testShapeTable()
	own := testTableShapeAt(table, 2)
	own["fleet_args"], own["max_connections"] = []any{"--api-replicas", "3", "--api-pools", "DISPATCH_POOL_SIZE_SHARED=48"}, 2400
	testTableShapeAt(table, 0)["max_connections"] = 2300
	c := testStoreCampaign(t, table)
	given := []string{"--flag", "max_locks_per_transaction=1024", "--flag", "max_connections=2600", "--flag-differs", "max_connections=more web servers"}
	differs := " --flag-differs max_connections=more web servers"
	for _, tc := range []struct {
		shape, fleet string
		upArgs       []string
		want         string
	}{
		{"large-48", "sized", given, "--layout split --api-replicas 4 --flag max_locks_per_transaction=1024 --flag max_connections=2600" + differs},
		{"alone-32", "sized", given, "--layout split --api-replicas 3 --api-pools DISPATCH_POOL_SIZE_SHARED=48 --flag max_locks_per_transaction=1024 --flag max_connections=2400" + differs},
		{"alone-32", "larger", given, "--layout split --api-replicas 3 --api-pools DISPATCH_POOL_SIZE_SHARED=48 --flag max_locks_per_transaction=1024 --flag max_connections=2400" + differs},
		{"prod-32", "sized", nil, "--layout split --api-replicas 4 --flag max_connections=2300"},
	} {
		c.st.Config.UpArgs = tc.upArgs
		shape, _ := c.table.shape(tc.shape)
		args, _ := c.sizeArgs(shape, campaignPlannedRun{Shape: tc.shape, Kind: shapeKindFirst, Fleet: tc.fleet, Job: "r-" + tc.shape}, nil)
		got := strings.Join(args, " ")
		if _, got, _ = strings.Cut(got, "--layout"); !strings.HasPrefix("--layout"+got, tc.want+" --warmup ") {
			t.Errorf("%s's run on the fleet %s takes the servers and connections --layout%s, want %s", tc.shape, tc.fleet, got, tc.want)
		}
	}
	if want := []string{"--flag", "max_locks_per_transaction=1024", "--flag", "max_connections=2600"}; !slices.Equal(given[:4], want) {
		t.Errorf("one shape's connections changed the campaign's own up arguments: %v", given)
	}
}

func TestCampaignReadsBaseImageTags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		images  map[string]fakeCampaignImage
		tags    []string
		tag     string
		digest  string
		failure error
	}{
		{name: "bare tag", images: map[string]fakeCampaignImage{testBaseCommit: {digest: "example.invalid/base" + testDigest}},
			tags: []string{testBaseCommit}, tag: testBaseCommit, digest: "example.invalid/base" + testDigest},
		{name: "test tag after missing bare tag", images: map[string]fakeCampaignImage{testBaseCommit: {err: os.ErrNotExist}, "test-" + testBaseCommit: {digest: "example.invalid/test-base" + testDigest}},
			tags: []string{testBaseCommit, "test-" + testBaseCommit}, tag: "test-" + testBaseCommit, digest: "example.invalid/test-base" + testDigest},
		{name: "other bare tag failure", images: map[string]fakeCampaignImage{testBaseCommit: {err: os.ErrPermission}},
			tags: []string{testBaseCommit}, failure: os.ErrPermission},
		{name: "neither tag exists", images: map[string]fakeCampaignImage{testBaseCommit: {err: os.ErrNotExist}, "test-" + testBaseCommit: {err: os.ErrNotExist}},
			tags: []string{testBaseCommit, "test-" + testBaseCommit}, failure: os.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			c.tools.images = tc.images
			err := c.run(c.start...)
			if !slices.Equal(c.tools.imageTags, tc.tags) {
				t.Errorf("read image tags %v, want %v", c.tools.imageTags, tc.tags)
			}
			if tc.failure != nil {
				if !errors.Is(err, tc.failure) {
					t.Fatalf("campaign returned %v, want %v", err, tc.failure)
				}
				for _, tag := range tc.tags {
					if !strings.Contains(err.Error(), campaignEnvoyImages+":"+tag) {
						t.Errorf("refusal %v does not name %s:%s", err, campaignEnvoyImages, tag)
					}
				}
				if len(c.cluster.creates) != 0 {
					t.Errorf("refused image read created Jobs %v", c.cluster.creates)
				}
				return
			}
			if err != nil {
				t.Fatalf("campaign returned %v", err)
			}
			data, err := os.ReadFile(filepath.Join(c.state, "checks.json"))
			if err != nil {
				t.Fatal(err)
			}
			var checks map[string]json.RawMessage
			if err := json.Unmarshal(data, &checks); err != nil {
				t.Fatal(err)
			}
			var tag, digest string
			_ = json.Unmarshal(checks["base_image_tag"], &tag)
			_ = json.Unmarshal(checks["base_image"], &digest)
			if tag != tc.tag || digest != tc.digest {
				t.Errorf("checks record tag %q, digest %q; want %q, %q", tag, digest, tc.tag, tc.digest)
			}
			report, err := os.ReadFile(filepath.Join(c.state, campaignResultFile))
			if err != nil || !strings.Contains(string(report), campaignEnvoyImages+":"+tc.tag) || !strings.Contains(string(report), tc.digest) {
				t.Errorf("result does not name the selected image tag and digest: %v\n%s", err, report)
			}
		})
	}
}

func TestCampaignImageDigestClassifiesRegistryFailures(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			registry := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead || r.URL.Path != "/v2/example/envoy/manifests/base" {
					t.Errorf("unexpected registry request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(status)
			}))
			defer registry.Close()
			transport := http.DefaultTransport
			http.DefaultTransport = registry.Client().Transport
			defer func() { http.DefaultTransport = transport }()
			_, err := (podCampaignTools{}).ImageDigest(context.Background(), strings.TrimPrefix(registry.URL, "https://")+"/example/envoy", "base")
			if err == nil || errors.Is(err, os.ErrNotExist) != (status == http.StatusNotFound) || !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Errorf("registry %d returned %v; not-found classification %t", status, err, errors.Is(err, os.ErrNotExist))
			}
		})
	}
}

func TestCampaignNumbersEachRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashAt = 6
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod's loss; it printed:\n%s", err, &tc.out)
	}
	tc.cluster.crashAt = 0
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the resumed campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	number := regexp.MustCompile(`^i0002-[0-9]{1,6}$`)
	held := map[string]string{}
	counted := 0
	for _, j := range tc.stateNow().Jobs {
		made := tc.cluster.jobs[j.Name]
		if made != nil && made.logRun != j.LogRun {
			t.Errorf("the %s Job %s was made with the number %q, and the state records %q", j.Role, j.Name, made.logRun, j.LogRun)
		}
		if !slices.Contains([]string{campaignRolePrepare, campaignRoleDerive, campaignRoleShape}, j.Role) {
			if j.LogRun != "" {
				t.Errorf("the %s Job %s has the number %q", j.Role, j.Name, j.LogRun)
			}
			continue
		}
		counted++
		if other, twice := held[j.LogRun]; twice || !number.MatchString(j.LogRun) {
			t.Errorf("the %s Job %s has the number %q, want one of the form %s that no other Job has (%s)", j.Role, j.Name, j.LogRun, number, other)
		}
		held[j.LogRun] = j.Name
	}
	if counted < 6 {
		t.Errorf("the campaign numbered %d Jobs, want each copy and run", counted)
	}
}
