package gitx

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Hunk is one range of lines a change rewrites in a file: OldCount lines from OldStart at the
// base become NewCount lines from NewStart at the head. A range of no lines starts after the line
// it names, as git diff writes it (-5,0 is an insertion after base line 5).
type Hunk struct {
	OldStart, OldCount, NewStart, NewCount int
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// Hunks reads the ranges head rewrites in paths against base, from git diff --unified=0
// --histogram -M, keyed by each file's head path (its base path for a file the change deletes).
// --histogram anchors the diff on lines that occur once, so a function's own lines, rather than a
// line it shares with a sibling (an opener such as `useEffect(() => {`), decide where it went. A
// renamed file's old and new paths must both be in paths for git to pair them.
func Hunks(ctx context.Context, repo, base, head string, paths []string) (map[string][]Hunk, error) {
	args := []string{"-c", "core.quotePath=false", "diff", "--unified=0", "--histogram", "-M", "--no-color", "--no-ext-diff", base, head, "--"}
	out, err := Run(ctx, repo, nil, append(args, paths...)...)
	if err != nil {
		return nil, err
	}
	return parseHunks(out)
}

// parseHunks reads git diff's output: the file of each hunk is its +++ path, else its --- path.
func parseHunks(out []byte) (map[string][]Hunk, error) {
	hunks := map[string][]Hunk{}
	var oldPath, file string
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			oldPath, file = "", ""
		case strings.HasPrefix(line, "--- "):
			p, err := diffPath(line[4:], "a/")
			if err != nil {
				return nil, err
			}
			oldPath = p
		case strings.HasPrefix(line, "+++ "):
			p, err := diffPath(line[4:], "b/")
			if err != nil {
				return nil, err
			}
			if file = p; file == "" {
				file = oldPath
			}
		case strings.HasPrefix(line, "@@ "):
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil || file == "" {
				return nil, fmt.Errorf("git diff: a hunk header %q with no file or no ranges", line)
			}
			n := func(s string) int {
				if s == "" {
					return 1
				}
				v, _ := strconv.Atoi(s)
				return v
			}
			hunks[file] = append(hunks[file], Hunk{OldStart: n(m[1]), OldCount: n(m[2]), NewStart: n(m[3]), NewCount: n(m[4])})
		}
	}
	return hunks, scanner.Err()
}

// diffPath is the path of a ---/+++ line of git diff, prefix and all taken off: "" for
// /dev/null. git writes a path that holds a character it must escape in C quotes.
func diffPath(s, prefix string) (string, error) {
	s = strings.TrimSuffix(s, "\t")
	if s == "/dev/null" {
		return "", nil
	}
	if strings.HasPrefix(s, `"`) {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return "", fmt.Errorf("git diff: the path %s: %w", s, err)
		}
		s = unquoted
	}
	if !strings.HasPrefix(s, prefix) {
		return "", fmt.Errorf("git diff: the path %q has no %s prefix", s, prefix)
	}
	return s[len(prefix):], nil
}

// MapLine is the head line of base line line of a file whose ranges the change rewrote are
// hunks, in base order: the line moved by every range before it, and false where a range rewrote
// or deleted it.
func MapLine(hunks []Hunk, line int) (int, bool) {
	shift := 0
	for _, h := range hunks {
		if h.OldCount == 0 {
			if line <= h.OldStart {
				break
			}
			shift += h.NewCount
			continue
		}
		if line < h.OldStart {
			break
		}
		if line < h.OldStart+h.OldCount {
			return 0, false
		}
		shift += h.NewCount - h.OldCount
	}
	return line + shift, true
}
