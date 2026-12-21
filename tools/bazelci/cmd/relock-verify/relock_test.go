package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const (
	entryArg = entryDir + "/fixture.json"
	twinArg  = entryDir + "/twin.json"
	twinText = `{"lock_files": ["MODULE.bazel.lock"], "marker": "twin", "rows": null, "refresh": null}`
)

// markedModule is fixtureModule with its debian-security line, line 13, marked # relock:<list>.
func markedModule(date, list string) string {
	return strings.Replace(fixtureModule(date),
		`/debian-security/`+date+`"],  # relock:fixture`, `/debian-security/`+date+`"],  # relock:`+list, 1)
}

func TestNextMovesEveryMarkedDateToTheImportEveryArchiveHasFinishedAndKeepsTheVerifiedLock(t *testing.T) {
	w := newWorld(t)
	status, stdout, stderr := w.run(entryArg, "--snapshot", "next")
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	// debian-security's newest import is nextImport; debian's is later, so the older of the two.
	if stdout != "snapshot="+nextImport+"\n" {
		t.Fatalf("stdout %q, want snapshot=%s", stdout, nextImport)
	}
	if got := w.read("MODULE.bazel"); got != fixtureModule(nextImport) {
		t.Fatalf("MODULE.bazel is\n%s\nwant both marked lines at %s and every other byte kept", got, nextImport)
	}
	if lock := w.read(mainLock); !strings.Contains(lock, "libssl3t64_3.5.4-1~deb13u2_amd64.deb") {
		t.Fatalf("the kept lock does not lock the fixed libssl3t64:\n%s", lock)
	}
}

func TestAnExplicitDateIsWrittenAsGiven(t *testing.T) {
	w := newWorld(t)
	status, stdout, stderr := w.run("--snapshot", nextImport, entryArg)
	if status != 0 || stdout != "snapshot="+nextImport+"\n" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	if w.read("MODULE.bazel") != fixtureModule(nextImport) {
		t.Fatal("the marked lines do not hold the given date")
	}
}

func TestCommittedChecksTheCommittedLockAndGivesItBackByteForByte(t *testing.T) {
	w := newWorld(t)
	before := w.snapshotFiles()
	status, stdout, stderr := w.run(entryArg, "--snapshot", "committed")
	if status != 0 || stdout != "" {
		t.Fatalf("status %d, stdout %q, stderr %q; want 0 and nothing on stdout", status, stdout, stderr)
	}
	w.unchanged(before)
}

func TestRefusesAnInReleaseSignedByAnotherKey(t *testing.T) {
	w := newWorld(t)
	w.publishDebian("debian-security", nextImport, "trixie-security", "stable-security", rogue, w.debs["debian-security/"+nextImport]...)
	w.refused("is not signed by a key of bazel/image/keys/debian", entryArg, "--snapshot", "next")
}

func TestRefusesAnIndexWhoseHashDiffersFromItsSignedLine(t *testing.T) {
	w := newWorld(t)
	served := w.web["https://snapshot.debian.org/archive/debian-security/"+nextImport+"/dists/trixie-security/main/binary-amd64/Packages.xz"]
	w.publishDebian("debian-security", nextImport, "trixie-security", "stable-security", debianSigner,
		pkg{"libssl3t64", "3.5.4-1~deb13u2", "amd64", "pool/updates/main/o/openssl/libssl3t64_3.5.4-1~deb13u2_amd64.deb", debSum("another build")})
	w.web["https://snapshot.debian.org/archive/debian-security/"+nextImport+"/dists/trixie-security/main/binary-amd64/Packages.xz"] = served
	w.refused("and its verified InRelease gives", entryArg, "--snapshot", "next")
}

func TestRefusesALockRowAbsentFromTheIndex(t *testing.T) {
	w := newWorld(t)
	w.plant = func(lock map[string]any) {
		repos := lock["moduleExtensions"].(map[string]any)[aptExtension].(map[string]any)["general"].(map[string]any)["generatedRepoSpecs"].(map[string]any)
		repos["trixie-security_planted"] = map[string]any{
			"repoRuleId": debImportRule,
			"attributes": map[string]any{
				"urls":   []string{"https://snapshot.debian.org/archive/debian-security/" + nextImport + "/pool/updates/main/p/planted/planted_1_amd64.deb"},
				"sha256": debSum("planted"),
			},
		}
	}
	w.refused("planted_1_amd64.deb, which no verified index of", entryArg, "--snapshot", "next")
}

func TestRefusesALockRowWhoseSHA256DiffersFromItsIndexEntry(t *testing.T) {
	w := newWorld(t)
	w.plant = func(lock map[string]any) {
		repos := lock["moduleExtensions"].(map[string]any)[aptExtension].(map[string]any)["general"].(map[string]any)["generatedRepoSpecs"].(map[string]any)
		for _, spec := range repos {
			attributes := spec.(map[string]any)["attributes"].(map[string]any)
			attributes["sha256"] = debSum("not the indexed bytes")
		}
	}
	w.refused("and the verified index of", entryArg, "--snapshot", "next")
}

func TestCommittedRefusesALockWhoseIndexDigestDiffersFromItsSignedLine(t *testing.T) {
	w := newWorld(t)
	var lock map[string]any
	if err := json.Unmarshal([]byte(w.read(mainLock)), &lock); err != nil {
		t.Fatal(err)
	}
	indices := lock["facts"].(map[string]any)[aptExtension].(map[string]any)["indices"].(map[string]any)
	for key := range indices {
		if strings.HasPrefix(key, "trixie-security/") {
			indices[key], _ = hexToSRI(debSum("an index nobody signed"))
		}
	}
	data, _ := json.MarshalIndent(lock, "", "  ")
	w.write(mainLock, string(data)+"\n")
	w.refused("and its verified InRelease gives", entryArg, "--snapshot", "committed")
}

func TestCommittedRefusesALockThatDoesNotComeBackByteForByte(t *testing.T) {
	w := newWorld(t)
	w.plant = func(lock map[string]any) { lock["lockFileVersion"] = 29 }
	w.refused("did not give MODULE.bazel.lock back byte for byte", entryArg, "--snapshot", "committed")
}

func TestRefusesAnEntryThatLacksAField(t *testing.T) {
	w := newWorld(t)
	w.write(entryArg, `{"lock_files": ["MODULE.bazel.lock"], "marker": "fixture", "rows": null}`)
	w.refused(`lacks the field "refresh"`, entryArg, "--snapshot", "next")
}

func TestRefusesAMarkerThatNamesNoLine(t *testing.T) {
	w := newWorld(t)
	w.write(entryArg, `{"lock_files": ["MODULE.bazel.lock"], "marker": "listener", "rows": null, "refresh": null}`)
	w.refused("no line of MODULE.bazel is marked # relock:listener", entryArg, "--snapshot", "next")
}

func TestRefusesMarkedLinesThatNameNoSecuritySuite(t *testing.T) {
	w := newWorld(t)
	w.write("MODULE.bazel", strings.Replace(fixtureModule(committedDate),
		`/debian-security/`+committedDate+`"],  # relock:fixture`, `/debian-security/`+committedDate+`"],`, 1))
	w.refused("name no debian-security snapshot", entryArg, "--snapshot", "next")
}

func TestALineMarkedForTwoEntriesTakesTheDateTheRunOfBothWrites(t *testing.T) {
	w := newWorld(t)
	w.write("MODULE.bazel", markedModule(committedDate, "fixture,twin"))
	w.write(twinArg, twinText)
	status, stdout, stderr := w.run(entryArg, twinArg, "--snapshot", "next")
	if status != 0 || stdout != "snapshot="+nextImport+"\n" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	if got := w.read("MODULE.bazel"); got != markedModule(nextImport, "fixture,twin") {
		t.Fatalf("MODULE.bazel is\n%s\nwant both marked lines at %s and every other byte kept", got, nextImport)
	}
}

func TestRefusesALineThatNamesAMarkerOfNoEntryOfTheRun(t *testing.T) {
	w := newWorld(t)
	w.write("MODULE.bazel", markedModule(committedDate, "fixture,twin"))
	w.write(twinArg, twinText)
	w.refused("MODULE.bazel:13 is marked # relock:fixture,twin, and this run relocks the entry "+entryArg+
		", marked fixture, but no entry marked twin: it would move the line without relocking twin", entryArg, "--snapshot", "next")
}

func TestRefusesALineThatNamesOneMarkerTwice(t *testing.T) {
	w := newWorld(t)
	w.write("MODULE.bazel", markedModule(committedDate, "fixture,twin,fixture"))
	w.write(twinArg, twinText)
	w.refused("MODULE.bazel:13 is marked # relock:fixture,twin,fixture, which names fixture twice", entryArg, twinArg, "--snapshot", "committed")
}

func TestRefusesALockThatReadsNoSecuritySuite(t *testing.T) {
	w := newWorld(t)
	w.plant = func(lock map[string]any) {
		facts := lock["facts"].(map[string]any)[aptExtension].(map[string]any)
		for _, field := range []string{"indices", "formats"} {
			for key := range facts[field].(map[string]string) {
				if strings.HasPrefix(key, "trixie-security/") {
					delete(facts[field].(map[string]string), key)
				}
			}
		}
	}
	w.refused("reads no security suite", entryArg, "--snapshot", "next")
}

func TestRefusesAKeyFileThatIsNotTheKeyItsNamePins(t *testing.T) {
	w := newWorld(t)
	w.write(fmt.Sprintf("%s/%X.asc", debianKeys, debianSigner.PrimaryKey.Fingerprint), armoredKey(t, rogue))
	w.refused("not the one its name pins", entryArg, "--snapshot", "next")
}

func TestUsageErrors(t *testing.T) {
	w := newWorld(t)
	for name, args := range map[string][]string{
		"no snapshot":                {entryArg},
		"a snapshot of another form": {entryArg, "--snapshot", "2026-12-14"},
		"no entry":                   {"--snapshot", "next"},
		"an unknown flag":            {entryArg, "--snapshot", "next", "--push"},
	} {
		status, stdout, stderr := w.run(args...)
		if status != 2 || stdout != "" || !strings.Contains(stderr, usage) {
			t.Errorf("%s: status %d, stdout %q, stderr %q; want 2 and the usage", name, status, stdout, stderr)
		}
	}
}
