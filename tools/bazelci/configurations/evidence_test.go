package configurations

import (
	"strings"
	"testing"
)

func TestTheEvidenceAttemptKeepsItsResultsUncachedAndExceptsOnlyConfigurationsOfTheCatalog(t *testing.T) {
	t.Parallel()
	catalog := []Configuration{{Name: "unit"}, {Name: "browser"}}
	valid := func() EvidenceAttempt {
		return EvidenceAttempt{Flags: []string{"--nocache_test_results", "--noremote_upload_local_results"}, Branches: []string{"force-march/"}, Except: []string{"browser"}}
	}
	if err := valid().validate(catalog); err != nil {
		t.Fatalf("the valid attempt: %v", err)
	}
	for _, c := range []struct {
		name   string
		change func(*EvidenceAttempt)
		want   string
	}{
		{"its results cached", func(e *EvidenceAttempt) { e.Flags = []string{"--noremote_upload_local_results"} }, "--nocache_test_results"},
		{"its results uploaded", func(e *EvidenceAttempt) { e.Flags = []string{"--nocache_test_results"} }, "--noremote_upload_local_results"},
		{"an exception the catalog does not hold", func(e *EvidenceAttempt) { e.Except = []string{"browser", "dispatch-browser-gone"} }, `"dispatch-browser-gone"`},
		{"a branch pattern", func(e *EvidenceAttempt) { e.Branches = []string{"force-march/*"} }, "hold no pattern"},
		{"a flag that changes a key", func(e *EvidenceAttempt) { e.Flags = append(e.Flags, "--test_env=X=1") }, `"--test_env=X=1"`},
	} {
		e := valid()
		c.change(&e)
		if err := e.validate(catalog); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal naming %s", c.name, err, c.want)
		}
	}
}
