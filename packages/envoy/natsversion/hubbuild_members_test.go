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
	second := HubBuild{Version: build.Version, GitCommit: "0123456"}
	digest, otherDigest := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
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
		{"two images of a build", []HubBuildMark{{Build: build, Members: []string{member}, Images: []string{digest, otherDigest}}}, nil},
		{"an image by its name", []HubBuildMark{{Build: build, Images: []string{"example.com/nats@" + digest}}}, []string{"example.com/nats@" + digest, "no digest"}},
		{"an image digest in capitals", []HubBuildMark{{Build: build, Images: []string{strings.ToUpper(digest)}}}, []string{"no digest"}},
		{"an image twice in one mark", []HubBuildMark{{Build: build, Images: []string{digest, digest}}}, []string{digest, "twice"}},
		{"an image in two marks", []HubBuildMark{{Build: build, Images: []string{digest}}, {Build: second, Images: []string{digest}}}, []string{digest, "twice"}},
		{"duplicate marked build", []HubBuildMark{{Build: build, Members: []string{member}}, {Build: build, Members: []string{"future-member"}}}, []string{"duplicate", build.Version, build.GitCommit}},
	} {
		t.Run("invalid/"+row.name, func(t *testing.T) {
			err := (HubRule{Patched: []HubBuild{build, second}, Marks: row.marks}).Invalid()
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
	if len(hubRule.Marks) != 0 {
		t.Fatal("the compiled hub rule must mark no build")
	}
	cloned := rule.clone()
	cloned.Marks[0].Members[0] = "changed"
	cloned.Marks[0].Build.GitCommit = "changed"
	if !rule.Carries(build, member) {
		t.Fatal("mutating a copied rule changed the source rule")
	}
}

// A deploy knows its image and no build, so it asks by the image's reference. A tag of our own vouches
// for the image from the first build with the member on, by version first, then by its number, and then by a further
// number, which counts as 0 where the tag has none. A digest
// vouches where a mark lists it, whose build is a listed patched build and carries the member, whatever
// the name before the digest is.
func TestAnImageCarriesWhatTheBuildInItCarries(t *testing.T) {
	t.Parallel()
	build := HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	other := HubBuild{Version: "2.15.4", GitCommit: "def5678"}
	digest, otherDigest := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	rebuilt, unknown := "sha256:"+strings.Repeat("c", 64), "sha256:"+strings.Repeat("d", 64)
	rule := HubRule{
		Patched: []HubBuild{build, other},
		Marks: []HubBuildMark{
			{Build: build, Members: []string{MemberGlobalAccount}, Images: []string{digest, rebuilt}},
			{Build: other, Members: []string{"fix-another-member"}, Images: []string{otherDigest}},
		},
	}
	unlisted := rule.clone()
	unlisted.Patched = []HubBuild{other}
	for _, row := range []struct {
		name  string
		rule  HubRule
		image string
		want  bool
	}{
		{"the listed digest", rule, "example.com/nats@" + digest, true},
		{"the listed digest under another name", rule, "mirror.example.com:5000/a/nats:2@" + digest, true},
		{"a second image of the build", rule, "example.com/nats@" + rebuilt, true},
		{"an image of a build without the member", rule, "example.com/nats@" + otherDigest, false},
		{"a digest that no mark lists", rule, "example.com/nats@" + unknown, false},
		{"the digest of a build that is no patched build", unlisted, "example.com/nats@" + digest, false},
		{"a tag of NATS's own", rule, "example.com/nats:2.15.4", false},
		{"a tag of NATS's own beside a digest", rule, "example.com/nats:2.15.6-alpine@" + unknown, false},
		{"our tag alone", rule, "example.com/nats:2.15.4-legion.5", true},
		{"our tag beside a digest that no mark lists", rule, "example.com/nats:2.15.4-legion.5@" + unknown, true},
		{"our tag with no rule", HubRule{}, "registry.example.com:5000/a/nats:2.15.4-legion.6@" + unknown, true},
		{"our tenth build", rule, "example.com/nats:2.15.4-legion.10@" + unknown, true},
		{"our first build of a later version", rule, "example.com/nats:2.15.5-legion.1@" + unknown, true},
		{"our first build of a later minor version", rule, "example.com/nats:2.16.0-legion.1@" + unknown, true},
		{"our build before the first with the member", rule, "example.com/nats:2.15.4-legion.4@" + unknown, false},
		{"our later build of an earlier version", rule, "example.com/nats:2.15.3-legion.9@" + unknown, false},
		{"an earlier tag of ours beside a listed digest", rule, "example.com/nats:2.15.4-legion.4@" + digest, true},
		{"our tag without a number", rule, "example.com/nats:2.15.4-legion@" + unknown, false},
		{"our tag with a word for a number", rule, "example.com/nats:2.15.4-legion.x@" + unknown, false},
		{"our tag with more behind the number", rule, "example.com/nats:2.15.4-legion.5-test@" + unknown, false},
		{"our tag with a leading zero", rule, "example.com/nats:2.15.4-legion.05@" + unknown, false},
		{"our tag with a further number", rule, "example.com/nats:2.15.4-legion.6.1@" + unknown, true},
		{"the first tag with the member, with a further number", rule, "example.com/nats:2.15.4-legion.5.1@" + unknown, true},
		{"our later build of an earlier version, with a further number", rule, "example.com/nats:2.15.3-legion.9.1@" + unknown, false},
		{"our tag before the first with the member, with a further number", rule, "example.com/nats:2.15.4-legion.4.9@" + unknown, false},
		{"our tag with two further numbers", rule, "example.com/nats:2.15.4-legion.6.1.1@" + unknown, false},
		{"our tag with a leading zero in the further number", rule, "example.com/nats:2.15.4-legion.6.01@" + unknown, false},
		{"our tag with a word for the further number", rule, "example.com/nats:2.15.4-legion.6.x@" + unknown, false},
		{"our tag with a dot at the end", rule, "example.com/nats:2.15.4-legion.6.@" + unknown, false},
		{"our tag's words in the name", rule, "example.com/2.15.4-legion.5/nats@" + unknown, false},
		{"our tag's words at the end of the name", rule, "example.com/nats-2.15.4-legion.5@" + unknown, false},
		{"no image", rule, "", false},
		{"no rule", HubRule{}, "example.com/nats@" + digest, false},
	} {
		if got := row.rule.ImageCarries(row.image, MemberGlobalAccount); got != row.want {
			t.Errorf("%s: ImageCarries(%q) = %v, want %v", row.name, row.image, got, row.want)
		}
	}
	if rule.ImageCarries("example.com/nats:2.15.4-legion.5@"+unknown, "fix-another-member") {
		t.Error("our tag vouches for a member other than the one that the tag is known for")
	}
	for _, row := range []struct{ earlier, later string }{
		{":2.15.4-legion.4.9", ":2.15.4-legion.5"},
		{":2.15.4-legion.6", ":2.15.4-legion.6.1"},
		{":2.15.4-legion.6.9", ":2.15.4-legion.6.10"},
		{":2.15.4-legion.6.1", ":2.15.4-legion.7"},
	} {
		if !tagFrom(row.later, row.earlier) || tagFrom(row.earlier, row.later) {
			t.Errorf("%s does not come before %s", row.earlier, row.later)
		}
	}
	cloned := rule.clone()
	cloned.Marks[0].Images[0] = "changed"
	if !rule.ImageCarries("example.com/nats@"+digest, MemberGlobalAccount) {
		t.Error("mutating a copied rule's images changed the source rule")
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
