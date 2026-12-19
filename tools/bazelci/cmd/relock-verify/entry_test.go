package main

import (
	"strings"
	"testing"
)

func TestReadsTheSharedFixtureEntry(t *testing.T) {
	w := &world{t: t, root: t.TempDir()}
	w.write(entryArg, readFile(t, "testdata/shared/fixture.json"))
	e, err := readEntry(w.root, entryArg)
	if err != nil {
		t.Fatal(err)
	}
	if e.name != "fixture" || e.Marker != "fixture" || e.Rows.Archive.URI != "https://apt-archive.postgresql.org/pub/repos/apt" ||
		e.Rows.Rows["pgdg_libpq5"] != "newest" || e.Refresh.Outputs[0] != "image/postinst" {
		t.Fatalf("read %+v", e)
	}
}

func TestRefusesAnEntryOfAnotherShape(t *testing.T) {
	const good = `{"lock_files": ["MODULE.bazel.lock"], "marker": "fixture", "rows": null, "refresh": {"test": "//image:parity_test", "outputs": ["image/postinst"]}}`
	for name, c := range map[string]struct{ path, text, want string }{
		"a missing field":                       {entryArg, `{"lock_files": ["MODULE.bazel.lock"], "rows": null, "refresh": null}`, `lacks the field "marker"`},
		"a field no entry has":                  {entryArg, strings.Replace(good, `"rows": null`, `"rows": null, "push": true`, 1), `holds the field "push"`},
		"no MODULE.bazel.lock":                  {entryArg, strings.Replace(good, `"MODULE.bazel.lock"`, `"other.lock"`, 1), "does not name MODULE.bazel.lock"},
		"a lock outside the tree":               {entryArg, strings.Replace(good, `["MODULE.bazel.lock"]`, `["MODULE.bazel.lock", "../x.lock"]`, 1), "is not a clean path"},
		"a marker of another form":              {entryArg, strings.Replace(good, `"fixture"`, `"Fix ture"`, 1), "is not a name"},
		"an output outside its test's package":  {entryArg, strings.Replace(good, `"image/postinst"`, `"MODULE.bazel"`, 1), "not a clean path under the test's package"},
		"a refresh step missing its outputs":    {entryArg, strings.Replace(good, `, "outputs": ["image/postinst"]`, "", 1), `lacks the field "outputs"`},
		"an entry outside the relock directory": {"bazel/image/fixture.json", good, "is not bazel/image/relock/<name>.json"},
		"rows missing a suite":                  {entryArg, strings.Replace(good, `"rows": null`, `"rows": {"file": "image/rows.MODULE.bazel", "key": "bazel/image/keys/pgdg", "main": {"uri": "https://a.example", "dist": "d", "component": "main", "architecture": "amd64"}, "rows": {"r": "newest"}}`, 1), `lacks the field "archive"`},
		"a row of an unknown bound":             {entryArg, strings.Replace(good, `"rows": null`, `"rows": {"file": "image/rows.MODULE.bazel", "key": "bazel/image/keys/pgdg", "main": {"uri": "https://a.example", "dist": "d", "component": "main", "architecture": "amd64"}, "archive": {"uri": "https://b.example", "dist": "d", "component": "main", "architecture": "amd64"}, "rows": {"r": "latest"}}`, 1), `has the bound "latest"`},
	} {
		t.Run(name, func(t *testing.T) {
			w := &world{t: t, root: t.TempDir()}
			w.write(c.path, c.text)
			_, err := readEntry(w.root, c.path)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want one naming %q", err, c.want)
			}
		})
	}
}
