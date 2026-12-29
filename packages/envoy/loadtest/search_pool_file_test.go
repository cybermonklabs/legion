package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSearchPoolFileIsPrivateAndCopyBound(t *testing.T) {
	p := &searchPools{total: 19, source: "kept counts", bytes: 300, projects: []searchProjectPool{{key: "EX", items: 19}}}
	p.terms[2] = []string{"queue"}
	p.projects[0].keys[2] = []searchKey{{text: "EX-1", class: 3, lexemes: []string{"ex", "-1"}}}
	path := filepath.Join(t.TempDir(), "private", "pools.json")
	if err := writeSearchPoolFile(path, p, "copy-a", "profile-a"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("pool file permission is %o", info.Mode().Perm())
	}
	got, err := readSearchPoolFile(path, "copy-a", "profile-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.total != p.total || !reflect.DeepEqual(got.terms, p.terms) || !reflect.DeepEqual(got.projects, p.projects) {
		t.Fatal("cached pool lost copy words or keys")
	}
	for _, identity := range [][2]string{{"other-copy", "profile-a"}, {"copy-a", "other-profile"}} {
		if _, err := readSearchPoolFile(path, identity[0], identity[1]); err == nil {
			t.Fatal("pool file accepted another copy/profile")
		}
	}
}
