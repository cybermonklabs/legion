package censusdump_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	censusMachine = "census-m"
	censusProject = "CENSUS"
)

func TestGrantCensusDump(t *testing.T) {
	path := os.Getenv("GRANT_CENSUS_OUT")
	if path == "" {
		t.Skip("GRANT_CENSUS_OUT is unset")
	}
	grants, err := censusGrants()
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	dump := map[string][]string{}
	for name, grant := range grants {
		dump["builder "+name] = censusRights(grant)
	}
	for name, rights := range censusEntries() {
		dump["entry "+name] = rights
	}
	data, err := json.MarshalIndent(dump, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d grants to %s", len(dump), path)
}

func censusRights(grant natsgrant.Permissions) []string {
	var rights []string
	for _, side := range []struct {
		prefix   string
		subjects []string
	}{
		{"pub allow ", grant.Publish},
		{"pub deny ", grant.PublishDeny},
		{"sub allow ", grant.Subscribe},
		{"sub deny ", grant.SubscribeDeny},
	} {
		for _, subject := range side.subjects {
			rights = append(rights, side.prefix+subject)
		}
	}
	slices.Sort(rights)
	return slices.Compact(rights)
}
