package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

type fakeCampaignRecords struct {
	mu        sync.Mutex
	owner     campaignRecordsOwner
	made, pod bool
	podsMade  int
	writes    int
	manifest  []byte
	blobs     map[string][]byte
	fault     func(write int) string
	refuseUID func(claim string) bool
	reader    *campaignRecords
	// renewed is the digest of the reading of the public projects that the test wrote into the state
	// directory by itself, where no write of the campaign could store it.
	renewed string
}

func (f *fakeCampaignRecords) Make(_ context.Context, owner campaignRecordsOwner) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.made {
		return errors.New("the records claim exists already")
	}
	f.owner, f.made, f.pod, f.podsMade, f.blobs = owner, true, true, 1, map[string][]byte{}
	return nil
}

func (f *fakeCampaignRecords) Owner(context.Context) (campaignRecordsOwner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.made {
		return campaignRecordsOwner{}, errCampaignRecordsLost
	}
	return f.owner, nil
}

func (f *fakeCampaignRecords) Open(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.made {
		return false, errCampaignRecordsLost
	}
	if f.pod {
		return false, nil
	}
	f.pod, f.podsMade = true, f.podsMade+1
	return true, nil
}

func (f *fakeCampaignRecords) Read(_ context.Context, dir string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.pod {
		return nil, errors.New("the records pod is gone")
	}
	if dir != "" {
		for name, b := range f.blobs {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				return nil, err
			}
		}
	}
	return slices.Clone(f.manifest), nil
}

func (f *fakeCampaignRecords) Write(_ context.Context, held string, manifest []byte, blobs map[string][]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	fault := ""
	if f.fault != nil {
		fault = f.fault(f.writes)
	}
	switch {
	case fault == "drop":
		return nil
	case fault == "lose pod":
		f.pod = false
	case fault == "refuse":
		return errors.New("the claim takes no write")
	}
	if !f.pod {
		return errors.New("the records pod is gone")
	}
	if have := f.sha(); have != held {
		return fmt.Errorf("the claim holds the manifest %q, not %q", have, held)
	}
	var m campaignRecordsManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return err
	}
	maps.Copy(f.blobs, blobs)
	named := map[string]bool{}
	for name, file := range m.Files {
		if named[file.SHA256] = true; f.blobs[file.SHA256] == nil {
			return fmt.Errorf("the claim lacks the bytes of %s", name)
		}
	}
	maps.DeleteFunc(f.blobs, func(sum string, _ []byte) bool { return !named[sum] })
	f.manifest = slices.Clone(manifest)
	if fault == "lose answer" {
		return errors.New("the answer was lost")
	}
	return nil
}

func (f *fakeCampaignRecords) Stop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pod = false
	return nil
}

func (f *fakeCampaignRecords) UID(_ context.Context, claim string) (string, error) {
	if f.refuseUID != nil && f.refuseUID(claim) {
		return "", errors.New("the claim's read was refused")
	}
	return "uid-of-" + claim, nil
}

func (f *fakeCampaignRecords) sha() string {
	if f.manifest == nil {
		return ""
	}
	return campaignRecordsSHA(f.manifest)
}

func (f *fakeCampaignRecords) files(t *testing.T) map[string][]byte {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]byte{}
	if f.manifest == nil {
		return out
	}
	var m campaignRecordsManifest
	if err := json.Unmarshal(f.manifest, &m); err != nil {
		t.Fatal(err)
	}
	for name, file := range m.Files {
		out[name] = f.blobs[file.SHA256]
	}
	return out
}

func (f *fakeCampaignRecords) state(t *testing.T) *campaignState {
	t.Helper()
	b := f.files(t)[campaignStateFile]
	if b == nil {
		return &campaignState{}
	}
	var st campaignState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

func (f *fakeCampaignRecords) renew(reading []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewed = campaignRecordsSHA(reading)
}

func (f *fakeCampaignRecords) lacks(t *testing.T, dir string) []string {
	t.Helper()
	if f.reader == nil {
		f.reader = newCampaignRecords(context.Background(), f, dir, "")
	}
	f.mu.Lock()
	manifest, renewed := slices.Clone(f.manifest), f.renewed
	f.mu.Unlock()
	f.reader.held = campaignRecordsManifest{}
	if manifest != nil {
		if err := json.Unmarshal(manifest, &f.reader.held); err != nil {
			t.Fatal(err)
		}
	}
	local, _, err := f.reader.scan()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for name, file := range local {
		if name == "inputs/"+campaignPublicProjectsFile && file.SHA256 == renewed {
			continue
		}
		if stored, ok := f.reader.held.Files[name]; !ok || stored.SHA256 != file.SHA256 {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func testRecordsOf(t *testing.T, dir, campaign string) *campaignRecords {
	t.Helper()
	store := &fakeCampaignRecords{}
	if err := store.Make(context.Background(), campaignRecordsOwner{Campaign: campaign, StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	return newCampaignRecords(context.Background(), store, dir, campaign)
}

func (tc *testCampaign) resume(args ...string) []string {
	return append([]string{"-state", tc.state, "-resume", "-namespace", "example-namespace", "-campaign", tc.records.owner.Campaign}, args...)
}

func (tc *testCampaign) losePod() {
	tc.t.Helper()
	keep := []string{"cluster.sh", "loadgen", "repository", "seed.dsn"}
	entries, err := os.ReadDir(filepath.Dir(tc.state))
	if err != nil {
		tc.t.Fatal(err)
	}
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) {
			if err := os.RemoveAll(filepath.Join(filepath.Dir(tc.state), e.Name())); err != nil {
				tc.t.Fatal(err)
			}
		}
	}
	for _, flag := range []string{"-catalog-snapshots", "-recall-command"} {
		dir := argAfter(tc.start, flag)
		if dir == "" {
			continue
		}
		if flag == "-recall-command" {
			dir = filepath.Dir(dir)
		}
		if err := os.RemoveAll(dir); err != nil {
			tc.t.Fatal(err)
		}
	}
}
