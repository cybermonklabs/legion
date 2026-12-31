package testwait

import (
	"flag"
	"regexp"
	"testing"
)

// TestSkipChildTestsAddsTheNamesToTheSkipFlag runs alone, not in parallel: it changes the
// binary's -test.skip, which testing read before any test ran, and sets it back when it ends,
// before the examples read it again.
func TestSkipChildTestsAddsTheNamesToTheSkipFlag(t *testing.T) {
	skip := flag.Lookup("test.skip")
	if skip == nil {
		t.Fatal("this binary has no -test.skip flag")
	}
	prior := skip.Value.String()
	t.Cleanup(func() {
		if err := flag.Set("test.skip", prior); err != nil {
			t.Errorf("setting -test.skip back to %q: %v", prior, err)
		}
	})
	if err := flag.Set("test.skip", "^TestA$"); err != nil {
		t.Fatal(err)
	}
	SkipChildTests("TestChild", "TestOther.Child")
	if got, want := skip.Value.String(), `^TestA$|^(?:TestChild|TestOther\.Child)$`; got != want {
		t.Errorf("-test.skip after SkipChildTests = %q, want %q", got, want)
	}
}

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
