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
		{"a queue", map[string]string{"one-time": "a-planted-word_owed=wait"}, nil, nil, "a line of one-time"},
		{"another word", map[string]string{"one-time": "a_repair=close"}, nil, nil, "a line of one-time"},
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
