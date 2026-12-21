package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The lines this command writes, and `.github/scripts/release-push.sh relock-tree` writes from a
// relock run's upload by the same rules, so the two give the same bytes (the shared fixture under
// testdata/shared holds them to it):
//
//   - a line of MODULE.bazel is marked for an entry when it ends with
//     ` # relock:<marker>[,<marker>...]`, a list of entry markers joined by `,` with no space,
//     that holds the entry's marker. A marked line holds exactly one snapshot.debian.org address
//     with its date, `https://snapshot.debian.org/archive/<archive>/<YYYYMMDDTHHMMSSZ>`; the date
//     is the one thing written. A list that names one marker twice is refused, and so is a line
//     marked for an entry of the run whose list names a marker of no entry of the run, since the
//     run would move that line without relocking the other entry;
//   - a row of a rows file is the lines from `name = "<row>",`, which one line of the file holds,
//     to the next line that is `)`: among them one line `urls = ["<url>"],` and one line
//     `sha256 = "<hex>",`, whose values are the two things written, with every other byte kept.
var (
	datePattern    = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
	snapshotSource = regexp.MustCompile(`https://snapshot\.debian\.org/archive/([a-z0-9-]+)/([0-9]{8}T[0-9]{6}Z)`)
	markList       = regexp.MustCompile(` # relock:([a-z0-9][a-z0-9_-]*(?:,[a-z0-9][a-z0-9_-]*)*)$`)
	urlsLine       = regexp.MustCompile(`^([ \t]*)urls = \["([^"]+)"\],$`)
	sha256Line     = regexp.MustCompile(`^([ \t]*)sha256 = "([^"]*)",$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// markedSource is one snapshot address a marked line holds.
type markedSource struct {
	archive string
	date    string
}

func (s markedSource) uri() string {
	return "https://snapshot.debian.org/archive/" + s.archive + "/" + s.date
}

// marks gives the list a marked line ends with, as written and as its markers, or nothing for a
// line that is not marked.
func marks(line string) (list string, markers []string) {
	m := markList.FindStringSubmatch(line)
	if m == nil {
		return "", nil
	}
	return m[1], strings.Split(m[1], ",")
}

func isMarked(line, marker string) bool {
	_, markers := marks(line)
	return slices.Contains(markers, marker)
}

// checkMarks refuses a marked line of MODULE.bazel whose list names one marker twice, or names a
// marker of the run beside one of no entry of the run. run maps each marker of the run to the path
// of its entry.
func checkMarks(module string, run map[string]string) error {
	for i, line := range strings.Split(module, "\n") {
		list, markers := marks(line)
		ours, stranger := "", ""
		for j, m := range markers {
			if slices.Contains(markers[:j], m) {
				return fmt.Errorf("MODULE.bazel:%d is marked # relock:%s, which names %s twice", i+1, list, m)
			}
			if _, ok := run[m]; !ok {
				stranger = cmp.Or(stranger, m)
			} else {
				ours = cmp.Or(ours, m)
			}
		}
		if ours != "" && stranger != "" {
			return fmt.Errorf("MODULE.bazel:%d is marked # relock:%s, and this run relocks the entry %s, marked %s, but no entry marked %s: it would move the line without relocking %s", i+1, list, run[ours], ours, stranger, stranger)
		}
	}
	return nil
}

// markedSources reads the snapshot addresses of the lines of MODULE.bazel marked for marker.
func markedSources(module, marker string) ([]markedSource, error) {
	var sources []markedSource
	for i, line := range strings.Split(module, "\n") {
		if !isMarked(line, marker) {
			continue
		}
		matches := snapshotSource.FindAllStringSubmatch(line, -1)
		if len(matches) != 1 {
			return nil, fmt.Errorf("MODULE.bazel:%d is marked # relock:%s but holds %d snapshot.debian.org addresses, not one", i+1, marker, len(matches))
		}
		sources = append(sources, markedSource{archive: matches[0][1], date: matches[0][2]})
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("no line of MODULE.bazel is marked # relock:%s", marker)
	}
	return sources, nil
}

// writeDate writes date into each line of MODULE.bazel marked for marker.
func writeDate(module, marker, date string) (string, error) {
	if !datePattern.MatchString(date) {
		return "", fmt.Errorf("the snapshot %q is not a date YYYYMMDDTHHMMSSZ", date)
	}
	if _, err := markedSources(module, marker); err != nil {
		return "", err
	}
	lines := strings.Split(module, "\n")
	for i, line := range lines {
		if !isMarked(line, marker) {
			continue
		}
		m := snapshotSource.FindStringSubmatchIndex(line)
		lines[i] = line[:m[4]] + date + line[m[5]:]
	}
	return strings.Join(lines, "\n"), nil
}

// row is one row of a rows file as it stands.
type row struct {
	url     string
	sha256  string
	urlLine int
	shaLine int
	indent  [2]string
}

// rowMove is a row's new URL and sha256: one row of a rows record.
type rowMove struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// readRows reads the named rows of a rows file.
func readRows(text, file string, names []string) (map[string]row, error) {
	lines := strings.Split(text, "\n")
	rows := map[string]row{}
	for _, name := range names {
		nameLine := regexp.MustCompile(`^[ \t]*name = "` + regexp.QuoteMeta(name) + `",$`)
		start := -1
		for i, line := range lines {
			if nameLine.MatchString(line) {
				if start >= 0 {
					return nil, fmt.Errorf("%s holds the row %s twice (lines %d and %d)", file, name, start+1, i+1)
				}
				start = i
			}
		}
		if start < 0 {
			return nil, fmt.Errorf("%s holds no row %s: no line `name = %q,`", file, name, name)
		}
		r := row{urlLine: -1, shaLine: -1}
		end := -1
		for i := start + 1; i < len(lines); i++ {
			line := lines[i]
			if line == ")" {
				end = i
				break
			}
			if m := urlsLine.FindStringSubmatch(line); m != nil {
				if r.urlLine >= 0 {
					return nil, fmt.Errorf("%s:%d: the row %s holds a second urls line", file, i+1, name)
				}
				r.urlLine, r.indent[0], r.url = i, m[1], m[2]
			}
			if m := sha256Line.FindStringSubmatch(line); m != nil {
				if r.shaLine >= 0 {
					return nil, fmt.Errorf("%s:%d: the row %s holds a second sha256 line", file, i+1, name)
				}
				r.shaLine, r.indent[1], r.sha256 = i, m[1], m[2]
			}
		}
		if end < 0 {
			return nil, fmt.Errorf("%s:%d: the row %s ends at no line `)`", file, start+1, name)
		}
		if r.urlLine < 0 || r.shaLine < 0 {
			return nil, fmt.Errorf("%s:%d: the row %s holds no line `urls = [\"<url>\"],` and `sha256 = \"<hex>\",`", file, start+1, name)
		}
		if !sha256Pattern.MatchString(r.sha256) {
			return nil, fmt.Errorf("%s:%d: the row %s's sha256 %q is not 64 lower-case hex digits", file, r.shaLine+1, name, r.sha256)
		}
		rows[name] = r
	}
	return rows, nil
}

// writeRows writes each move into the row it names.
func writeRows(text, file string, moves []rowMove) (string, error) {
	names := make([]string, len(moves))
	for i, m := range moves {
		names[i] = m.Name
	}
	rows, err := readRows(text, file, names)
	if err != nil {
		return "", err
	}
	lines := strings.Split(text, "\n")
	for _, m := range moves {
		r := rows[m.Name]
		lines[r.urlLine] = r.indent[0] + `urls = ["` + m.URL + `"],`
		lines[r.shaLine] = r.indent[1] + `sha256 = "` + m.SHA256 + `",`
	}
	return strings.Join(lines, "\n"), nil
}
