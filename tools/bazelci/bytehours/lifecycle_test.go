package bytehours_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/bytehours"
)

// someBytes is the size of an object whose size a case does not vary: above 0, so a rule with
// ObjectSizeGreaterThan 0 holds it.
const someBytes = 100

func TestTheSpecLifecycleParses(t *testing.T) {
	rules, err := bytehours.ParseLifecycle(bytehours.SpecLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	tagged := map[string]string{"legion-expire": "yes"}
	want := map[string]struct {
		days int
		tags map[string]string
	}{"ac/": {30, nil}, "cas/": {31, nil}, "index/": {45, tagged}, "scratch/": {7, nil}}
	if len(rules) != len(want) {
		t.Fatalf("%d expiration rules, want %d (the multipart rule expires nothing): %+v", len(rules), len(want), rules)
	}
	for _, r := range rules {
		if w, ok := want[r.Prefix]; !ok || r.Days != w.days || !maps.Equal(r.Tags, w.tags) {
			t.Errorf("rule %+v, want prefix %q with %d days and the tags %v", r, r.Prefix, w.days, w.tags)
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
		{"a failure entry has no tag, and the ac/ rule expires it all the same", "ac/ee/eeee", nil, "2026-10-30T15:30:00Z", "2026-11-30T00:00:00Z"},
		{"another tag value", "ac/ee/eeee", map[string]string{"legion-expire": "no"}, "2026-10-30T15:30:00Z", "2026-11-30T00:00:00Z"},
		{"a blob: 31 days", "cas/ab/abcd", tagged, "2026-11-20T08:00:00Z", "2026-12-22T00:00:00Z"},
		{"an index row: 45 days", "index/v1/k/d/r.json", tagged, "2026-11-20T08:00:00Z", "2027-01-05T00:00:00Z"},
		{"an index row with no tag, a failure's, matches no rule", "index/v1/k/d/r.json", nil, "2026-11-20T08:00:00Z", ""},
		{"a drill's entry: the scratch/ rule alone", "scratch/ac/ab/abcd", tagged, "2026-11-20T08:00:00Z", "2026-11-28T00:00:00Z"},
		{"a marker matches no prefix", "uploads/1-1", tagged, "2026-11-20T08:00:00Z", ""},
		{"a time in another zone is read in UTC", "ac/ee/eeee", tagged, "2026-10-30T23:30:00-02:00", "2026-12-01T00:00:00Z"},
	} {
		got, ok := bytehours.Expiry(rules, c.key, someBytes, c.tags, mustTime(c.created))
		switch {
		case c.want == "" && ok:
			t.Errorf("%s: expires %s, want never", c.name, got)
		case c.want != "" && (!ok || !got.Equal(mustTime(c.want))):
			t.Errorf("%s: expires %s (%v), want %s", c.name, got, ok, c.want)
		}
	}
}

// lifecycle.json's rules expire each object the upload writes by the name the bucket package
// gives it (bucket.Namespace) and the tag it sets (bucket.ExpireTag). Under ac/, cas/ and scratch/
// no tag counts: an action-cache entry expires 30 days after its creation, a failure entry as a
// pass entry, a blob 31, and each object of the drills' scratch/ namespace 7, its rows and markers
// included. Under index/ the tag decides: the row of a pass expires at 45 days, and a row without
// the tag (the row of a failure) never; nor does the shared namespace's marker, whose prefix no
// rule names. TestExpiry holds the rules on keys of its own; this holds them to the names the
// upload writes.
func TestTheSpecRulesExpireTheUploadsNames(t *testing.T) {
	expire := map[string]string{bucket.ExpireTag: "yes"}
	digest, key := strings.Repeat("ab", 32), strings.Repeat("1", 64)
	created := time.Date(2026, 12, 6, 10, 30, 0, 0, time.UTC)
	rules := bytehours.SpecRules()
	for _, c := range []struct {
		name string
		tags map[string]string
		days int // 0 for never
	}{
		{bucket.Shared.AC(digest), expire, 30},
		{bucket.Shared.CAS(digest), expire, 31},
		{bucket.Shared.IndexRow(key, digest, 1, 1, "u", 0), expire, 45},
		{bucket.Scratch.AC(digest), expire, 7},
		{bucket.Scratch.CAS(digest), map[string]string{bucket.ExpireTag: "yes", "other": "x"}, 7},
		{bucket.Shared.AC(digest), nil, 30},
		{bucket.Shared.IndexRow(key, digest, 1, 1, "u", 0), nil, 0},
		{bucket.Shared.IndexRow(key, digest, 1, 1, "u", 0), map[string]string{bucket.ExpireTag: "no"}, 0},
		{bucket.Scratch.AC(digest), nil, 7},
		{bucket.Scratch.IndexRow(key, digest, 1, 1, "u", 0), nil, 7},
		{bucket.Shared.Marker(1, 1), expire, 0},
		{bucket.Scratch.Marker(1, 1), nil, 7},
	} {
		at, ok := bytehours.Expiry(rules, c.name, someBytes, c.tags, created)
		switch {
		case c.days == 0 && ok:
			t.Errorf("%s with tags %v expires at %s, and no rule matches it", c.name, c.tags, at)
		case c.days == 0:
		case !ok:
			t.Errorf("%s with tags %v never expires, want %d days", c.name, c.tags, c.days)
		case !at.Equal(time.Date(2026, 12, 7+c.days, 0, 0, 0, 0, time.UTC)):
			t.Errorf("%s expires at %s, want midnight after %d days from %s", c.name, at, c.days, created)
		}
	}
}

func TestTheEarliestMatchingRuleWins(t *testing.T) {
	rules := []bytehours.Rule{{Prefix: "ac/", Days: 30}, {Prefix: "ac/x", Days: 2}}
	got, ok := bytehours.Expiry(rules, "ac/xy", someBytes, nil, mustTime("2026-11-01T12:00:00Z"))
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
	if _, ok := bytehours.Expiry(rules, "ac/x", someBytes, nil, time.Now()); ok {
		t.Error("a disabled rule expired an object")
	}
}

// Rules in the shape get-bucket-lifecycle-configuration answers: lifecycle.json's, with
// "ObjectSizeGreaterThan": 0 inside the index/ rule's Filter.And, which the AWS provider of the
// owner's stack adds to a tagged rule, and the prefix alone as the filter of the ac/, cas/ and
// scratch/ rules. They read as lifecycle.json's rules, the index/ rule with that size and the
// others with none, so under them a tagged index row of 0 bytes never expires and one of a byte
// expires on its rule's day, while an empty blob expires on the cas/ rule's; lifecycle.json itself, which the package
// embeds, names no size, so under it the empty index row expires too. A size alone as a filter
// reads the same way.
func TestParseLifecycleReadsTheAppliedSizeFilter(t *testing.T) {
	applied, err := bytehours.ParseLifecycle([]byte(`{"TransitionDefaultMinimumObjectSize": "all_storage_classes_128K", "Rules": [
		{"Expiration": {"Days": 30}, "ID": "expire-ac", "Filter": {"Prefix": "ac/"}, "Status": "Enabled"},
		{"Expiration": {"Days": 31}, "ID": "expire-cas", "Filter": {"Prefix": "cas/"}, "Status": "Enabled"},
		{"Expiration": {"Days": 45}, "ID": "expire-index-pass", "Filter": {"And": {"Prefix": "index/", "Tags": [{"Key": "legion-expire", "Value": "yes"}], "ObjectSizeGreaterThan": 0}}, "Status": "Enabled"},
		{"Expiration": {"Days": 7}, "ID": "expire-scratch", "Filter": {"Prefix": "scratch/"}, "Status": "Enabled"},
		{"ID": "abort-multipart", "Filter": {"Prefix": ""}, "Status": "Enabled", "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 1}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	spec := bytehours.SpecRules()
	if len(applied) != len(spec) {
		t.Fatalf("%d applied rules, want lifecycle.json's %d: %+v", len(applied), len(spec), applied)
	}
	for i, r := range applied {
		s := spec[i]
		if r.ID != s.ID || r.Prefix != s.Prefix || r.Days != s.Days || !maps.Equal(r.Tags, s.Tags) {
			t.Errorf("applied rule %+v, want lifecycle.json's %+v", r, s)
		}
		switch sized := r.SizeGreaterThan != nil; {
		case r.Prefix == "index/" && (!sized || *r.SizeGreaterThan != 0):
			t.Errorf("the applied index/ rule %+v reads with no size above 0", r)
		case r.Prefix != "index/" && sized:
			t.Errorf("the applied rule %s reads with a size above %d, and its filter names none", r.ID, *r.SizeGreaterThan)
		}
		if s.SizeGreaterThan != nil {
			t.Errorf("lifecycle.json's rule %s reads with a size above %d, and lifecycle.json names none", s.ID, *s.SizeGreaterThan)
		}
	}
	tagged := map[string]string{"legion-expire": "yes"}
	created := mustTime("2026-11-01T12:00:00Z")
	row, rowGone, blobGone := "index/v1/k/d/r.json", mustTime("2026-12-17T00:00:00Z"), mustTime("2026-12-03T00:00:00Z")
	if at, ok := bytehours.Expiry(applied, row, 0, tagged, created); ok {
		t.Errorf("an empty index row expires at %s under the applied rules, whose index/ rule keeps an object of 0 bytes", at)
	}
	if at, ok := bytehours.Expiry(applied, row, 1, tagged, created); !ok || !at.Equal(rowGone) {
		t.Errorf("an index row of a byte expires at %s (%v) under the applied rules, want %s", at, ok, rowGone)
	}
	if at, ok := bytehours.Expiry(spec, row, 0, tagged, created); !ok || !at.Equal(rowGone) {
		t.Errorf("an empty index row expires at %s (%v) under lifecycle.json, want %s", at, ok, rowGone)
	}
	if at, ok := bytehours.Expiry(applied, "cas/ab/abcd", 0, nil, created); !ok || !at.Equal(blobGone) {
		t.Errorf("an empty blob expires at %s (%v) under the applied rules, whose cas/ rule names no size, want %s", at, ok, blobGone)
	}
	alone, err := bytehours.ParseLifecycle([]byte(`{"Rules": [{"ID": "big", "Filter": {"ObjectSizeGreaterThan": 10}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bytehours.Expiry(alone, "logs/x", 10, nil, created); ok {
		t.Error("an object of 10 bytes expired under a rule for objects above 10")
	}
	if _, ok := bytehours.Expiry(alone, "logs/x", 11, nil, created); !ok {
		t.Error("an object of 11 bytes did not expire under a rule for objects above 10")
	}
}

func TestParseLifecycleRefusesWhatItDoesNotMeter(t *testing.T) {
	for name, raw := range map[string]string{
		"a transition":         `{"Rules": [{"ID": "t", "Filter": {"Prefix": ""}, "Status": "Enabled", "Transitions": [{"Days": 30, "StorageClass": "GLACIER"}]}]}`,
		"an expiration date":   `{"Rules": [{"ID": "d", "Filter": {"Prefix": ""}, "Status": "Enabled", "Expiration": {"Date": "2027-01-01T00:00:00Z"}}]}`,
		"a largest size":       `{"Rules": [{"ID": "s", "Filter": {"And": {"Prefix": "a/", "ObjectSizeLessThan": 10}}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
		"a largest size alone": `{"Rules": [{"ID": "l", "Filter": {"ObjectSizeLessThan": 10}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
		"a size below 0":       `{"Rules": [{"ID": "b", "Filter": {"And": {"Prefix": "a/", "ObjectSizeGreaterThan": -1}}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
		"a size beside Prefix": `{"Rules": [{"ID": "x", "Filter": {"Prefix": "a/", "ObjectSizeGreaterThan": 0}, "Status": "Enabled", "Expiration": {"Days": 1}}]}`,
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
