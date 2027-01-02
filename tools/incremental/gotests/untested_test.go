package main

import (
	"maps"
	"strings"
	"testing"
)

// TestPackagesWithoutTestsAreCompiled has a command and a package that only the command imports, both without tests.
func TestPackagesWithoutTestsAreCompiled(t *testing.T) {
	files := maps.Clone(calm)
	maps.Copy(files, map[string]string{
		"tool/main.go": "package main\n\nimport \"example.com/m/lib\"\n\nfunc main() { println(lib.Lib()) }\n",
		"lib/lib.go":   "package lib\n\nfunc Lib() string { return \"lib\" }\n",
	})
	h := newHost(t, files)
	h.pattern = "./..."
	h.expect("nothing was there", unitUntested, "program m", "m TestCalm", "m TestOther", "program m/far", "m/far TestFar")
	h.expect("no edit")
	h.write("other.go", strings.Replace(calm["other.go"], `"other"`, `"another"`, 1))
	h.expect("an edit of a package with tests", "program m", "m TestOther")
	h.write("lib/lib.go", strings.Replace(files["lib/lib.go"], `"lib"`, `1`, 1))
	for range 2 {
		h.expect("an edit that does not compile", "failed "+unitUntested)
		if !strings.Contains(h.said, "failed    "+unitUntested+": example.com/m/lib, example.com/m/tool: not compiled") {
			t.Error("nobody says which packages do not compile")
		}
	}
	h.write("lib/lib.go", files["lib/lib.go"])
	h.expect("the repair, and there is a result from before")
	h.write("lib/more.go", "package lib\n\nfunc More() string { return \"more\" }\n")
	h.expect("a file more", unitUntested)
	h.write("lib/new/new.go", "package new\n")
	h.expect("a package more", unitUntested)
	h.write("lib/new/new_test.go", "package new\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) {}\n")
	h.expect("it has a test now, and the directory of another one holds more than when there was a result for the others", unitUntested, "program m/lib/new", "m/lib/new TestNew")
	h.expect("no edit, once more")
}
