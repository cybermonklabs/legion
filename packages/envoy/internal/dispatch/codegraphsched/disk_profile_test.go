package codegraphsched

import (
	"errors"
	"strings"
	"testing"
)

const (
	profileEngine      = "8a0deea41c4355ba1ed25974d96bb254adb949b6927bdfdb52d0a613230cf0b3"
	otherProfileEngine = "6db82624db7dcf340104bab8d98340107addfd7e658abd1c34385bc70ff0cade"
	updateDiskJSON     = `{"version":1,"repositoryId":91,"engineHash":"` + profileEngine + `","mode":"update","computeClass":"fixture-spot","requiredBytes":13,"requestBytes":17,"limitBytes":19,"availableBytes":23}`
	fullDiskJSON       = `{"version":1,"repositoryId":91,"engineHash":"` + profileEngine + `","mode":"full","computeClass":"fixture-standard","requiredBytes":29,"requestBytes":31,"limitBytes":37,"availableBytes":41}`
	initializeDiskJSON = `{"version":1,"repositoryId":91,"engineHash":"` + profileEngine + `","mode":"initialize-index","computeClass":"fixture-spot","requiredBytes":13,"requestBytes":17,"limitBytes":19,"availableBytes":23}`
	listDiskJSON       = `{"version":1,"mode":"list","computeClass":"fixture-spot","requiredBytes":13,"requestBytes":17,"limitBytes":19,"availableBytes":23}`
)

func TestDiskProfilesMatchActualJobExactly(t *testing.T) {
	t.Parallel()
	catalog, err := ParseDiskProfiles("[" + updateDiskJSON + "," + fullDiskJSON + "," + listDiskJSON + "]")
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Lookup(91, profileEngine, KindUpdate, "fixture-spot")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.RequiredBytes != 13 || got.RequestBytes != 17 || got.LimitBytes != 19 || got.AvailableBytes != 23 {
		t.Fatalf("update profile lost measured quantities: %+v", got)
	}
	for _, tc := range []struct {
		name  string
		repo  int64
		hash  string
		mode  JobKind
		class string
	}{
		{"recreated repository", 92, profileEngine, KindUpdate, "fixture-spot"},
		{"new engine hash", 91, otherProfileEngine, KindUpdate, "fixture-spot"},
		{"wrong compute class", 91, profileEngine, KindUpdate, "fixture-standard"},
		{"absent mode", 91, profileEngine, KindBucketGC, "fixture-spot"},
		{"list with repository identity", 91, profileEngine, KindList, "fixture-spot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := catalog.Lookup(tc.repo, tc.hash, tc.mode, tc.class); !errors.Is(err, ErrJobRefused) {
				t.Fatalf("lookup returned %+v, %v; want a Job refusal", got, err)
			}
		})
	}
	if got, err := catalog.Lookup(0, "", KindList, "fixture-spot"); err != nil || got.RequestBytes != 17 {
		t.Fatalf("tenant-wide list lookup returned %+v, %v", got, err)
	}
}

func TestDiskProfilesRequireBuildAndInitializerModesForEnrollment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		rows        string
		wantInvalid bool
	}{
		{"every mode qualified", updateDiskJSON + "," + fullDiskJSON + "," + initializeDiskJSON, false},
		{"initializer measured for another repository", updateDiskJSON + "," + fullDiskJSON + "," + strings.Replace(initializeDiskJSON, `"repositoryId":91`, `"repositoryId":90`, 1), true},
		{"initializer missing", updateDiskJSON + "," + fullDiskJSON, true},
		{"only update", updateDiskJSON, true},
		{"only full", fullDiskJSON, true},
		{"full measured for a different class", updateDiskJSON + "," + strings.Replace(fullDiskJSON, "fixture-standard", "fixture-spot", 1), true},
		{"full measured for the previous repository", updateDiskJSON + "," + strings.Replace(fullDiskJSON, `"repositoryId":91`, `"repositoryId":90`, 1), true},
		{"full measured for the previous engine", updateDiskJSON + "," + strings.Replace(fullDiskJSON, profileEngine, otherProfileEngine, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog, err := ParseDiskProfiles("[" + tc.rows + "]")
			if err != nil {
				t.Fatal(err)
			}
			err = catalog.RequireChainProfiles(91, profileEngine, "fixture-spot", "fixture-standard")
			if tc.wantInvalid && !errors.Is(err, ErrInvalid) || !tc.wantInvalid && err != nil {
				t.Fatalf("enrollment validation: got %v, want refusal %t", err, tc.wantInvalid)
			}
		})
	}
}

func TestDiskProfilesRejectInvalidCatalog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"null catalog", "null"},
		{"empty catalog", "[]"},
		{"duplicate tuple with different evidence", "[" + updateDiskJSON + "," + strings.Replace(updateDiskJSON, `"availableBytes":23`, `"availableBytes":24`, 1) + "]"},
		{"duplicate JSON member", `[ {"version":1,` + updateDiskJSON[1:] + "]"},
		{"unknown member", `[ {"default":true,` + updateDiskJSON[1:] + "]"},
		{"unsupported version", "[" + strings.Replace(updateDiskJSON, `"version":1`, `"version":2`, 1) + "]"},
		{"invalid compute class", "[" + strings.Replace(updateDiskJSON, "fixture-spot", "fixture/spot", 1) + "]"},
		{"invalid mode", "[" + strings.Replace(updateDiskJSON, `"update"`, `"updates"`, 1) + "]"},
		{"invalid repository ID", "[" + strings.Replace(updateDiskJSON, `"repositoryId":91`, `"repositoryId":0`, 1) + "]"},
		{"invalid engine hash", "[" + strings.Replace(updateDiskJSON, profileEngine, "bogus", 1) + "]"},
		{"list with repository ID", `[ {"repositoryId":0,` + listDiskJSON[1:] + "]"},
		{"list with engine hash", `[ {"engineHash":"` + strings.Repeat("0", 64) + `",` + listDiskJSON[1:] + "]"},
		{"no measured working set", "[" + strings.Replace(updateDiskJSON, `"requiredBytes":13`, `"requiredBytes":0`, 1) + "]"},
		{"request below working set", "[" + strings.Replace(updateDiskJSON, `"requestBytes":17`, `"requestBytes":12`, 1) + "]"},
		{"limit below request", "[" + strings.Replace(updateDiskJSON, `"limitBytes":19`, `"limitBytes":16`, 1) + "]"},
		{"measured capacity below limit", "[" + strings.Replace(updateDiskJSON, `"availableBytes":23`, `"availableBytes":18`, 1) + "]"},
		{"fractional byte count", "[" + strings.Replace(updateDiskJSON, `"requestBytes":17`, `"requestBytes":17.5`, 1) + "]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog, err := ParseDiskProfiles(tc.raw)
			if err == nil {
				t.Fatal("invalid catalog was accepted")
			}
			if got, lookupErr := catalog.Lookup(91, profileEngine, KindUpdate, "fixture-spot"); !errors.Is(lookupErr, ErrJobRefused) {
				t.Fatalf("a partially loaded catalog retained %+v, %v", got, lookupErr)
			}
		})
	}
}

func TestDiskProfilesAdmissionUsesQualifiedShapeForRequestedKindAndClass(t *testing.T) {
	t.Parallel()
	larger := strings.Replace(updateDiskJSON, `"repositoryId":91`, `"repositoryId":92`, 1)
	larger = strings.Replace(larger, `"requestBytes":17`, `"requestBytes":18`, 1)
	catalog, err := ParseDiskProfiles("[" + updateDiskJSON + "," + larger + "," + fullDiskJSON + "," + listDiskJSON + "]")
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.AdmissionProfile(KindUpdate, "fixture-spot")
	if err != nil || got.RepositoryID != 92 || got.RequestBytes != 18 {
		t.Fatalf("update dry run should use the largest qualified request in its class: %+v, %v", got, err)
	}
	got, err = catalog.AdmissionProfile(KindList, "fixture-spot")
	if err != nil || got.RepositoryID != 0 || got.EngineHash != "" || got.RequestBytes != 17 {
		t.Fatalf("list dry run should use the tenant-wide measured profile: %+v, %v", got, err)
	}
	if got, err := catalog.AdmissionProfile(KindUpdate, "fixture-standard"); !errors.Is(err, ErrJobRefused) {
		t.Fatalf("dry run fell back to a different kind or class: %+v, %v", got, err)
	}
}
