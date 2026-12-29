package main

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheDriverDrawsEveryReaderOfTheSeed(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "readers.txt")
	seeded := make(map[string]bool)
	var lines strings.Builder
	for i := range 200 {
		login := fmt.Sprintf("reader-%03d", i)
		fmt.Fprintln(&lines, login)
		seeded[login] = true
	}
	if err := os.WriteFile(path, []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	mix, err := parseRouteMix("test", "1 browser person GET /api/v1/me/replies\n1 cli agent GET /api/v1/asks/open")
	if err != nil {
		t.Fatal(err)
	}
	defaults := map[string]bool{
		"person-0": true, "person-1": true, "person-2": true, "person-3": true,
		"person-4": true, "person-5": true, "person-6": true,
	}
	for _, tc := range []struct {
		name, path string
		want       map[string]bool
	}{
		{"seeded", path, seeded}, {"default", "", defaults},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readers, err := readReaders(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if len(readers) != len(tc.want) {
				t.Fatalf("reader count = %d, want %d", len(readers), len(tc.want))
			}
			rng := rand.New(rand.NewPCG(1, 2))
			got := make(map[string]bool)
			for range 20_000 {
				rt := mix.pick(rng.Float64())
				id := rt.reader(readers, rng)
				if rt.Identity == identityPerson {
					got[id.person] = true
				} else if id.person != "" {
					t.Fatalf("an agent route drew person %q", id.person)
				}
			}
			if !maps.Equal(got, tc.want) {
				for login := range tc.want {
					if !got[login] {
						t.Errorf("never drew %s", login)
					}
				}
				for login := range got {
					if !tc.want[login] {
						t.Errorf("drew an unexpected login %q", login)
					}
				}
			}
		})
	}
}
