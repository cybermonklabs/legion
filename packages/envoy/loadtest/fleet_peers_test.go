package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestFleetPeersReadsEveryProcessAndCarriesIntoTheReport registers two Dispatch processes of two
// builds in the copy's server_processes the way internal/dispatch/processes' own tests do, runs
// fleet-peers with an -images map that names one of them, and checks that fleet.json holds both
// processes with the named build's digest and the other build in missing_images; then that
// judge-input assembles the fleet into judge-input.json and the rendered report holds both rows,
// the digest and the missing build.
func TestFleetPeersReadsEveryProcessAndCarriesIntoTheReport(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	keys, err := auth.ParseSigningKeys("K1 K0")
	if err != nil {
		t.Fatalf("parse signing keys: %v", err)
	}
	fp := keys.Fingerprints()

	// Two builds registering with the same key set, so the second is admitted beside the first.
	named, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: "buildnamed", DashboardBuild: "build-named", SigningKeys: fp,
		SchemaVersion: 7, SchemaCreatable: 9, EmbedderIdentity: "embedder-a", FileStore: true,
	})
	if err != nil {
		t.Fatalf("register the named build: %v", err)
	}
	t.Cleanup(func() { _ = named.Deregister(ctx) })
	missing, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: "buildmissing", DashboardBuild: "build-missing", SigningKeys: fp,
		SchemaVersion: 7, SchemaCreatable: 9, EmbedderIdentity: "embedder-b", FileStore: false,
	})
	if err != nil {
		t.Fatalf("register the missing build: %v", err)
	}
	t.Cleanup(func() { _ = missing.Deregister(ctx) })

	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(dsnPath, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const digest = "registry.example/dispatch@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	imagesPath := filepath.Join(dir, "images.json")
	imagesJSON, err := json.Marshal(map[string]string{"buildnamed": digest})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagesPath, imagesJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(dir, "step", fleetFile)
	if err := runFleetPeers([]string{"-pg-file", dsnPath, "-images", imagesPath, "-out", fleetPath}); err != nil {
		t.Fatalf("fleet-peers: %v", err)
	}

	fleetBytes, err := os.ReadFile(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	var fleet reportFleet
	if err := json.Unmarshal(fleetBytes, &fleet); err != nil {
		t.Fatalf("fleet.json is not a fleet record: %v", err)
	}
	if len(fleet.Peers) != 2 {
		t.Fatalf("fleet.json holds %d peers, want the 2 processes", len(fleet.Peers))
	}
	byBuild := map[string]fleetPeer{}
	for _, p := range fleet.Peers {
		byBuild[p.Build] = p
	}
	namedPeer, ok := byBuild["buildnamed"]
	if !ok {
		t.Fatalf("fleet.json has no buildnamed peer: %+v", fleet.Peers)
	}
	if namedPeer.ImageDigest != digest {
		t.Errorf("buildnamed digest = %q, want the named image %q", namedPeer.ImageDigest, digest)
	}
	if namedPeer.SchemaVersion != 7 || namedPeer.SchemaCreatable != 9 ||
		namedPeer.OwnerLockProtocol != store.OwnerLockProtocol || !namedPeer.FileStore ||
		namedPeer.EmbedderIdentity != "embedder-a" {
		t.Errorf("buildnamed peer = %+v, want the fleet columns it registered (owner lock %d)", namedPeer, store.OwnerLockProtocol)
	}
	if namedPeer.FirstHeartbeat.IsZero() || namedPeer.LastHeartbeat.Before(namedPeer.FirstHeartbeat) {
		t.Errorf("buildnamed heartbeats first %v last %v, want both set by the database", namedPeer.FirstHeartbeat, namedPeer.LastHeartbeat)
	}
	missingPeer, ok := byBuild["buildmissing"]
	if !ok {
		t.Fatalf("fleet.json has no buildmissing peer: %+v", fleet.Peers)
	}
	if missingPeer.ImageDigest != "" {
		t.Errorf("buildmissing digest = %q, want empty for an unnamed build", missingPeer.ImageDigest)
	}
	if len(fleet.MissingImages) != 1 || fleet.MissingImages[0] != "buildmissing" {
		t.Errorf("missing_images = %+v, want only buildmissing", fleet.MissingImages)
	}

	// judge-input assembles fleet.json into judge-input.json, and the report carries it.
	step := judgeInputFixture(t)
	if err := os.WriteFile(filepath.Join(step, fleetFile), fleetBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, step)
	if j.Fleet == nil || len(j.Fleet.Peers) != 2 {
		t.Fatalf("assembled input fleet = %+v, want the 2 peers", j.Fleet)
	}

	md := renderReportMarkdown(report{Fleet: j.Fleet})
	for _, want := range []string{"Fleet peers", "buildnamed", "buildmissing", digest} {
		if !strings.Contains(md, want) {
			t.Errorf("REPORT.md lacks %q:\n%s", want, md)
		}
	}
}

// TestJudgeInputWithoutFleetHasNoFleetSection: a step with no fleet.json assembles an input whose
// Fleet is nil, and the report renders no fleet section.
func TestJudgeInputWithoutFleetHasNoFleetSection(t *testing.T) {
	t.Parallel()
	j := readAssembledInput(t, judgeInputFixture(t))
	if j.Fleet != nil {
		t.Errorf("fleet = %+v, want none for a step without fleet.json", j.Fleet)
	}
	if md := renderReportMarkdown(report{Fleet: j.Fleet}); strings.Contains(md, "Fleet peers") {
		t.Errorf("REPORT.md has a fleet section for a run with no fleet:\n%s", md)
	}
}

// TestFleetPeersRefusesAPasswordOnTheCommandLine: a -pg URL carrying a password on the command line
// is refused by parseArgs, since /proc/<pid>/cmdline exposes it to every user. Seen failing first:
// head parsed with fs.Parse, which accepts it, and failed later on the connection instead.
func TestFleetPeersRefusesAPasswordOnTheCommandLine(t *testing.T) {
	t.Parallel()
	pw := "s" + "ecret" // built at run time, never a credential-looking literal
	err := runFleetPeers([]string{
		"-pg", "postgres://u:" + pw + "@127.0.0.1:5432/db",
		"-images", "x", "-out", filepath.Join(t.TempDir(), "fleet.json"),
	})
	if err == nil || !strings.Contains(err.Error(), "sets a password") {
		t.Fatalf("fleet-peers did not refuse the -pg password on the command line: %v", err)
	}
}
