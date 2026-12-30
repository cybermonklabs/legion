package natsversion

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHubRuleCarriesOnlyMarkedPatchedBuilds(t *testing.T) {
	t.Parallel()
	build := HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}
	other := HubBuild{Version: build.Version, GitCommit: "def5678"}
	const member = "fix-closed-client-teardown"
	for _, row := range []struct {
		name   string
		rule   HubRule
		build  HubBuild
		member string
		want   bool
	}{
		{"exact mark", HubRule{Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{member}}}}, build, member, true},
		{"exact mark with minimum set", HubRule{Minimum: "2.15.5", Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{member}}}}, build, member, true},
		{"unmarked listed build with minimum set", HubRule{Minimum: "2.15.5", Patched: []HubBuild{build}}, build, member, false},
		{"missing commit", HubRule{Patched: []HubBuild{{Version: build.Version}}, Marks: []HubBuildMark{{Build: HubBuild{Version: build.Version}, Members: []string{member}}}}, HubBuild{Version: build.Version}, member, false},
		{"wrong commit", HubRule{Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{member}}}}, other, member, false},
		{"unmarked listed build", HubRule{Patched: []HubBuild{build}}, build, member, false},
		{"another member", HubRule{Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{"fix-another-member"}}}}, build, member, false},
		{"another build's mark", HubRule{Patched: []HubBuild{build, other}, Marks: []HubBuildMark{{Build: other, Members: []string{member}}}}, build, member, false},
		{"unlisted marked build", HubRule{Marks: []HubBuildMark{{Build: build, Members: []string{member}}}}, build, member, false},
		{"minimum", HubRule{Minimum: "2.15.5"}, HubBuild{Version: "2.15.5", GitCommit: "123abcd"}, member, false},
		{"higher upstream release", HubRule{Minimum: "2.15.5"}, HubBuild{Version: "3.0.0", GitCommit: "123abcd"}, member, false},
		{"empty member", HubRule{Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{""}}}}, build, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.rule.Carries(row.build, row.member); got != row.want {
				t.Errorf("Carries(%+v, %q) = %v, want %v", row.build, row.member, got, row.want)
			}
		})
	}
	for _, row := range []struct {
		name  string
		marks []HubBuildMark
		wants []string
	}{
		{"listed", []HubBuildMark{{Build: build, Members: []string{member}}}, nil},
		{"unfamiliar nonempty member", []HubBuildMark{{Build: build, Members: []string{"future-member"}}}, nil},
		{"unlisted build", []HubBuildMark{{Build: other, Members: []string{member}}}, []string{"unlisted", other.Version, other.GitCommit}},
		{"empty member", []HubBuildMark{{Build: build, Members: []string{""}}}, []string{"empty"}},
		{"duplicate member", []HubBuildMark{{Build: build, Members: []string{member, member}}}, []string{"duplicate", member}},
		{"duplicate marked build", []HubBuildMark{{Build: build, Members: []string{member}}, {Build: build, Members: []string{"future-member"}}}, []string{"duplicate", build.Version, build.GitCommit}},
	} {
		t.Run("invalid/"+row.name, func(t *testing.T) {
			err := (HubRule{Patched: []HubBuild{build}, Marks: row.marks}).Invalid()
			if len(row.wants) == 0 {
				if err != nil {
					t.Errorf("Invalid() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Invalid() = nil, want error naming %v", row.wants)
			}
			for _, want := range row.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Invalid() = %q, want it to name %q", err.Error(), want)
				}
			}
		})
	}
	decoder := json.NewDecoder(strings.NewReader(`{"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}],"Marks":[{"Build":{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"},"Members":["fix-closed-client-teardown"]}]}`))
	decoder.DisallowUnknownFields()
	var rule HubRule
	if err := decoder.Decode(&rule); err != nil {
		t.Fatal(err)
	}
	if !rule.Carries(build, member) {
		t.Fatal("the decoded mark does not admit its exact listed build")
	}
	cut := HubBuild{Version: "2.15.4", GitCommit: "d9b21ea"}
	for _, fix := range []string{member, "fix-loadlastseq-load-error", "fix-numbered-old-block-get"} {
		if !hubRule.Carries(cut, fix) {
			t.Errorf("the compiled hub rule %+v does not mark %+v with %s, which this cut carries", hubRule, cut, fix)
		}
	}
	for _, service := range []Service{ServiceCatchUp, ServiceFanOut} {
		if !hubRule.SetFor(service) {
			t.Errorf("the compiled hub rule %+v does not hold %s on the listed cut", hubRule, service)
		}
	}
	cloned := rule.clone()
	cloned.Marks[0].Members[0] = "changed"
	cloned.Marks[0].Build.GitCommit = "changed"
	if !rule.Carries(build, member) {
		t.Fatal("mutating a copied rule changed the source rule")
	}
}

//nolint:paralleltest // sets hubRule, which CurrentHubRule and HubRefusal read in the parallel tests
func TestCurrentHubRuleReturnsACopyOfItsMarks(t *testing.T) {
	build := HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}
	const member = "fix-closed-client-teardown"
	compiled := hubRule
	t.Cleanup(func() { hubRule = compiled })
	hubRule = HubRule{Patched: []HubBuild{build}, Marks: []HubBuildMark{{Build: build, Members: []string{member}}}}
	got := CurrentHubRule()
	if len(got.Marks) != 1 || len(got.Marks[0].Members) != 1 {
		t.Fatalf("CurrentHubRule() = %+v, want the hub rule's one mark", got)
	}
	got.Marks[0].Members[0] = "changed"
	got.Marks[0].Build.GitCommit = "changed"
	if !CurrentHubRule().Carries(build, member) {
		t.Fatal("mutating CurrentHubRule's returned rule changed the hub rule")
	}
}
