package textcheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	ownKeyPattern = regexp.MustCompile(`\[(?:A-Z|a-zA-Z|a-z\]\[a-z0-9)[^\]]*\]\S{0,12}-\(?(?:\[[01]-9\]|\\d)|\[A-Z\]\[A-Z0-9\]\{1,`)
	ownUnits16    = regexp.MustCompile(`"unicode/utf16"|>\s*0x(?i:ffff)\b|>=\s*0x1_?0000\b|0x(?i:d[89a-f][0-9a-f]{2})\b|\[[^\]\n]*\\u\{?(?i:d[89a-f][0-9a-f]{2})`)
)

func TestAnIssueKeyAndAUTF16UnitAreReadByTheSharedRulesAlone(t *testing.T) {
	t.Parallel()
	const moved = "../../../../dispatch/internal"
	units16 := []string{"../dispatchref", "../dispatch/text/units16cases", moved + "/text", moved + "/text/units16cases"}
	for _, root := range []string{"../dispatch", "../dispatchref", moved, "../../cmd/dispatch", "../../going", "../codesurvival", "../../../dispatch/web/src"} {
		read := 0
		err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if slices.Contains([]string{"apitest", "storetest", "testdata", "__tests__"}, entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if !slices.Contains([]string{".go", ".ts", ".tsx"}, filepath.Ext(at)) || strings.HasSuffix(at, "_test.go") || strings.Contains(entry.Name(), ".test.") {
				return nil
			}
			source, err := os.ReadFile(at)
			if err != nil {
				return err
			}
			read++
			if found := ownKeyPattern.Find(source); found != nil {
				t.Errorf("%s writes the key pattern %q: take the shape from internal/contracts/keyshape, or from @legion/contracts in web code", at, found)
			}
			if found := ownUnits16.Find(source); found != nil && !slices.Contains(units16, filepath.ToSlash(filepath.Dir(at))) {
				t.Errorf("%s reads UTF-16 units by itself (%q): call internal/dispatchref, or @legion/contracts/text-cut in web code", at, found)
			}
			return nil
		})
		if err != nil || read == 0 {
			t.Errorf("read %d files of %s: %v", read, root, err)
		}
	}
}

func TestEachCopyOfASharedRuleIsSeen(t *testing.T) {
	t.Parallel()
	for source, rule := range map[string]*regexp.Regexp{
		"regexp.MustCompile(`\\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\\b`)": ownKeyPattern,
		"regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)":          ownKeyPattern,
		"regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)":                 ownKeyPattern,
		`/\b[A-Za-z][A-Za-z0-9]+-\d+\b/gu`:                           ownKeyPattern,
		`\b[a-zA-Z][a-zA-Z0-9]+-[0-9]+\b`:                            ownKeyPattern,
		`/^[a-z][a-z0-9]*-\d+$/i`:                                    ownKeyPattern,
		`import "unicode/utf16"`:                                     ownUnits16,
		"if r > 0xffff { units++ }":                                  ownUnits16,
		"(text.codePointAt(at) ?? 0) >= 0x10000":                     ownUnits16,
		"unit >= 0xd800 && unit <= 0xdbff":                           ownUnits16,
		"unit >= 0xd800 && unit <= 0xdfff":                           ownUnits16,
		"unit >= 0xDC00 && unit < 0xE000":                            ownUnits16,
		"(unit & 0xf800) === 0xd800":                                 ownUnits16,
		`/[\uD800-\uDBFF]$/`:                                         ownUnits16,
	} {
		if !rule.MatchString(source) {
			t.Errorf("no copy of a shared rule is seen in %q", source)
		}
	}
}
