package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// runUntilWorld runs sim run over a start file holding start until the run stops at its first
// connection to the hub, which nothing serves, after it wrote world.json; it returns world.json's
// traffic start and the moments just before and after the run.
func runUntilWorld(t *testing.T, start string) (traffic, before, after time.Time) {
	t.Helper()
	dir := t.TempDir()
	_, pemText := githubtest.Key(t)
	for name, text := range map[string]string{"app.pem": pemText, "secret": "ci-repair-test-secret", "start": start} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	before = time.Now()
	err := runCmd(t.Context(), []string{
		"-listener", "http://127.0.0.1:1/webhook/github", "-secret-file", filepath.Join(dir, "secret"),
		"-key", filepath.Join(dir, "app.pem"), "-addr", "127.0.0.1:0", "-database", "postgres://127.0.0.1:1/none",
		"-nats", "nats://127.0.0.1:1", "-dispatch", "http://127.0.0.1:1", "-out", out,
		"-start-file", filepath.Join(dir, "start"), "-fixtures", DefaultConfig(1, time.Time{}).Fixtures, "-phases", "1x=1m",
	})
	after = time.Now()
	if err == nil {
		t.Fatal("the run went on past its connection to a hub that nothing serves")
	}
	var world WorldSummary
	if readErr := readJSONFile(filepath.Join(out, "world.json"), &world); readErr != nil {
		t.Fatalf("the run stopped (%v) before it wrote world.json: %v", err, readErr)
	}
	return world.Start, before, after
}

// The harness records the CI lane's activation, then writes into the start file the time 6 minutes
// after the activation command returned. The traffic starts no earlier than that time, so every
// GitHub time of the traffic is more than 5 minutes after the activation's database time, and the
// record counts no traffic fact as made before the activation (INFRA-7179 spec v26). A start file
// that holds no time starts the traffic -lead (3 minutes) after the world is generated.
func TestTheTrafficStartsNoEarlierThanTheTimeInTheStartFile(t *testing.T) {
	notBefore := time.Now().Add(time.Hour).Truncate(time.Second).Add(250 * time.Millisecond)
	traffic, _, _ := runUntilWorld(t, notBefore.Format(time.RFC3339Nano)+"\n")
	if traffic.Before(notBefore) || !traffic.Before(notBefore.Add(time.Second)) {
		t.Errorf("with %s in the start file the traffic starts at %s, want the first whole second at or after it", notBefore.Format(time.RFC3339Nano), traffic.Format(time.RFC3339Nano))
	}
	traffic, before, after := runUntilWorld(t, "")
	if traffic.Before(before.Add(3*time.Minute).Truncate(time.Second)) || traffic.After(after.Add(3*time.Minute+time.Second)) {
		t.Errorf("with an empty start file the traffic starts at %s, want 3 minutes after the world was generated (between %s and %s)",
			traffic.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
}

// The world's start bounds every GitHub time of its traffic that the activation rule reads: a
// suite's created_at (its run's first attempt's start, which a check run's time is too) and each
// attempt's run_started_at. So a start more than 5 minutes after the activation puts every traffic
// fact after it.
func TestNoGitHubTimeOfTheTrafficIsBeforeTheWorldsStart(t *testing.T) {
	w := runWorld(t)
	if len(w.Runs) == 0 {
		t.Fatal("the world holds no run, so no start was checked")
	}
	early := 0
	for _, run := range w.Runs {
		for _, a := range run.Attempts {
			if a.Start.Before(w.Config.Start) {
				early++
			}
		}
	}
	if early > 0 {
		t.Errorf("%d run attempts start before the world's start %s", early, w.Config.Start)
	}
}
