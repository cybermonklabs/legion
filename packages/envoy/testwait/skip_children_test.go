package testwait

import (
	"regexp"
	"testing"
)

func TestCombineSkip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, prior  string
		want, reject []string
	}{
		{
			name:   "keeps the prior alternatives",
			prior:  "^(?:TestA|TestB)$",
			want:   []string{"TestA", "TestB", "TestChild", "TestOther.Child"},
			reject: []string{"Test", "TestAB", "TestC", "TestAExtra", "TestChildExtra", "TestOtherXChild", "PreTestChild"},
		},
		{
			name:   "only child names when the prior pattern is empty",
			want:   []string{"TestChild", "TestOther.Child"},
			reject: []string{"", "TestA", "TestChildExtra", "TestOtherXChild", "PreTestChild"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pattern := combineSkip(tc.prior, []string{"TestChild", "TestOther.Child"})
			matcher, err := regexp.Compile(pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.want {
				if !matcher.MatchString(name) {
					t.Errorf("%q did not match %q", pattern, name)
				}
			}
			for _, name := range tc.reject {
				if matcher.MatchString(name) {
					t.Errorf("%q matched %q", pattern, name)
				}
			}
		})
	}

	prior := "^TestA$/^subtest$"
	pattern := combineSkip(prior, []string{"TestChild"})
	if want := prior + `|^(?:TestChild)$`; pattern != want {
		t.Errorf("combineSkip(%q) = %q, want %q", prior, pattern, want)
	}
}
