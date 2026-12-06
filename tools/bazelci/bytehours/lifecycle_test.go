package bytehours_test

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bytehours"
)

func TestTheSpecLifecycleParses(t *testing.T) {
	rules, err := bytehours.ParseLifecycle(bytehours.SpecLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"ac/": 30, "cas/": 31, "index/": 45, "scratch/": 7}
	if len(rules) != len(want) {
		t.Fatalf("%d expiration rules, want %d (the multipart rule expires nothing): %+v", len(rules), len(want), rules)
	}
	for _, r := range rules {
		if days, ok := want[r.Prefix]; !ok || r.Days != days || len(r.Tags) != 1 || r.Tags["legion-expire"] != "yes" {
			t.Errorf("rule %+v, want prefix %q with %d days and the tag legion-expire=yes", r, r.Prefix, days)
		}
	}
}

func TestExpiry(t *testing.T) {
	tagged := map[string]string{"legion-expire": "yes"}
	rules := bytehours.SpecRules()
	for _, c := range []struct {
		name, key string
		tags      map[string]string
		created   string
		want      string // "" for none
	}{
		{"a pass entry: its creation plus 30 days, rounded up to midnight", "ac/ee/eeee", tagged, "2026-10-30T15:30:00Z", "2026-11-30T00:00:00Z"},
		{"a time that is already midnight stays", "ac/ee/eeee", tagged, "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"a failure entry has no tag", "ac/ee/eeee", nil, "2026-10-30T15:30:00Z", ""},
		{"another tag value", "ac/ee/eeee", map[string]string{"legion-expire": "no"}, "2026-10-30T15:30:00Z", ""},
		{"a blob: 31 days", "cas/ab/abcd", tagged, "2026-11-20T08:00:00Z", "2026-12-22T00:00:00Z"},
		{"an index row: 45 days", "index/v1/k/d/r.json", tagged, "2026-11-20T08:00:00Z", "2027-01-05T00:00:00Z"},
		{"a drill's entry: the scratch/ rule alone", "scratch/ac/ab/abcd", tagged, "2026-11-20T08:00:00Z", "2026-11-28T00:00:00Z"},
		{"a marker matches no prefix", "uploads/1-1", tagged, "2026-11-20T08:00:00Z", ""},
		{"a time in another zone is read in UTC", "ac/ee/eeee", tagged, "2026-10-30T23:30:00-02:00", "2026-12-01T00:00:00Z"},
	} {
		got, ok := bytehours.Expiry(rules, c.key, c.tags, mustTime(c.created))
		switch {
		case c.want == "" && ok:
			t.Errorf("%s: expires %s, want never", c.name, got)
		case c.want != "" && (!ok || !got.Equal(mustTime(c.want))):
			t.Errorf("%s: expires %s (%v), want %s", c.name, got, ok, c.want)
		}
	}
}

func TestTheEarliestMatchingRuleWins(t *testing.T) {
	rules := []bytehours.Rule{{Prefix: "ac/", Days: 30}, {Prefix: "ac/x", Days: 2}}
	got, ok := bytehours.Expiry(rules, "ac/xy", nil, mustTime("2026-11-01T12:00:00Z"))
	if want := mustTime("2026-11-04T00:00:00Z"); !ok || !got.Equal(want) {
		t.Errorf("expires %s, want %s", got, want)
	}
}

func TestParseLifecycleReadsWhatS3Answers(t *testing.T) {
	// get-bucket-lifecycle-configuration's answer adds TransitionDefaultMinimumObjectSize; a rule
	// that is disabled expires nothing; a Tag filter alone and the deprecated Prefix both read.
	rules, err := bytehours.ParseLifecycle([]byte(`{"TransitionDefaultMinimumObjectSize": "all_storage_classes_128K", "Rules": [
		{"ID": "off", "Filter": {"Prefix": "ac/"}, "Status": "Disabled", "Expiration": {"Days": 1}},
		{"ID": "tag", "Filter": {"Tag": {"Key": "k", "Value": "v"}}, "Status": "Enabled", "Expiration": {"Days": 3}},
		{"ID": "old", "Prefix": "logs/", "Status": "Enabled", "Expiration": {"Days": 9}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[0].Tags["k"] != "v" || rules[0].Prefix != "" || rules[0].Days != 3 || rules[1].Prefix != "logs/" || rules[1].Days != 9 {
		t.Errorf("%+v", rules)
	}
	if _, ok := bytehours.Expiry(rules, "ac/x", nil, time.Now()); ok {
		t.Error("a disabled rule expired an object")
	}
}

func TestParseLifecycleRefusesWhatItDoesNotMeter(t *testing.T) {
	for name, raw := range map[string]string{
		"a transition":         `{"Rules": [{"ID": "t", "Filter": {"Prefix": ""}, "Status": "Enabled", "Transitions": [{"Days": 30, "StorageClass": "GLACIER"}]}]}`,
		"an expiration date":   `{"Rules": [{"ID": "d", "Filter": {"Prefix": ""}, "Status": "Enabled", "Expiration": {"Date": "2027-01-01T00:00:00Z"}}]}`,
		"a size filter":        `{"Rules": [{"ID": "s", "Filter": {"And": {"Prefix": "a/", "ObjectSizeGreaterThan": 10}}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
		"no days":              `{"Rules": [{"ID": "z", "Filter": {"Prefix": ""}, "Status": "Enabled", "Expiration": {"Days": 0}}]}`,
		"an unknown status":    `{"Rules": [{"ID": "u", "Filter": {"Prefix": ""}, "Status": "enabled", "Expiration": {"Days": 1}}]}`,
		"Prefix and Filter":    `{"Rules": [{"ID": "p", "Prefix": "a/", "Filter": {"Prefix": "b/"}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
		"noncurrent versions":  `{"Rules": [{"ID": "n", "Filter": {"Prefix": ""}, "Status": "Enabled", "NoncurrentVersionExpiration": {"NoncurrentDays": 1}}]}`,
		"two JSON values":      `{"Rules": []} {"Rules": []}`,
		"delete markers alone": `{"Rules": [{"ID": "m", "Filter": {"Prefix": ""}, "Status": "Enabled", "Expiration": {"ExpiredObjectDeleteMarker": true}}]}`,
	} {
		if rules, err := bytehours.ParseLifecycle([]byte(raw)); err == nil {
			t.Errorf("%s: read as %+v", name, rules)
		}
	}
}
