package onesource_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheAnswersAreTheFilesOfADirectory(t *testing.T) {
	t.Parallel()
	const first, second = "-- rows public.asks=3 public.a_queue=any\nselect 'a-planted-word';\n", "-- rows public.comments=1\nselect 1\n"
	sum := func(file string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(file))) }
	both := map[string]onesource.Word{"a_repair": onesource.WaitForIt, "b_repair": onesource.BesideIt}
	for _, c := range []struct {
		name    string
		files   map[string]string
		repairs []string
		oneTime map[string]onesource.Word
		says    string
	}{
		{"nobody has answered", nil, nil, map[string]onesource.Word{}, ""},
		{"each answer", map[string]string{"one-time": "a_repair=wait\nb_repair=beside\n", "repair-1.sql": first, "repair-1.sha256": sum(first) + "  a file\n", "repair-2.sql": second, "repair-2.sha256": sum(second)},
			[]string{first, second}, both, ""},
		{"an hour that is none", map[string]string{"enough": "graph-1 a-planted-word"}, nil, nil, "not the name of an hour"},
		{"a queue", map[string]string{"one-time": "a-planted-word_owed=wait"}, nil, nil, "a line of one-time"},
		{"another word", map[string]string{"one-time": "a_repair=close"}, nil, nil, "a line of one-time"},
		{"a confirmation without its place", map[string]string{"confirmed": "a-planted-word=yes"}, nil, nil, "a line of confirmed"},
		{"a number is left out", map[string]string{"repair-2.sql": second, "repair-2.sha256": sum(second)}, nil, nil, "the numbers from 1 on"},
		{"no SHA-256", map[string]string{"repair-1.sql": first}, nil, nil, "no SHA-256"},
		{"another file", map[string]string{"repair-1.sql": first + "\n", "repair-1.sha256": sum(first)}, nil, nil, "not the one of its SHA-256"},
		{"a file that names no rows", map[string]string{"repair-1.sql": "select 'a-planted-word'", "repair-1.sha256": sum("select 'a-planted-word'")}, nil, nil, "the first line"},
		{"a file that names only what its triggers change", map[string]string{"repair-1.sql": "-- rows public.a_queue=any\n", "repair-1.sha256": sum("-- rows public.a_queue=any\n")}, nil, nil, "names no number"},
	} {
		dir := t.TempDir()
		for name, content := range c.files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := onesource.AnswersIn(dir)
		if c.says != "" {
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "planted") {
				t.Errorf("%s: %v; want %q", c.name, err, c.says)
			}
			continue
		}
		if err != nil || !slices.Equal(got.Repairs, c.repairs) || !maps.Equal(got.OneTime, c.oneTime) {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
	}
}

func TestTheAnswersNameTheHourThatIsEnough(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "enough"), []byte("graph-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := onesource.AnswersIn(dir); err != nil || got.Enough != "graph-1" {
		t.Errorf("enough is %q, %v", got.Enough, err)
	}
}

func TestAConfirmationNamesWhereItWasGiven(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const place = "dispatch://ACME-1/comment/0197c5a4-1111-7abc-8def-0123456789ab"
	if err := os.WriteFile(filepath.Join(dir, "confirmed"), []byte("the routes of search, write="+place+"\n\nPOST /api/v1/a-route/{id}="+place+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := onesource.AnswersIn(dir)
	if want := map[string]string{"the routes of search, write": place, "POST /api/v1/a-route/{id}": place}; err != nil || !maps.Equal(got.Confirmed, want) {
		t.Errorf("confirmed are %v, %v; want %v", got.Confirmed, err, want)
	}
}
