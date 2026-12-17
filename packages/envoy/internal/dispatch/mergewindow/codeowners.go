package mergewindow

import (
	"regexp"
	"slices"
	"strings"
)

// CodeOwners is a CODEOWNERS file as GitHub reads it (ParseCodeOwners): its lines in order, each
// a pattern and the owners it names.
type CodeOwners struct {
	lines []codeOwnersLine
}

type codeOwnersLine struct {
	pattern *regexp.Regexp
	owners  []string
}

// ParseCodeOwners reads content as GitHub reads a CODEOWNERS file
// (https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners):
// one pattern and its owners on each line, `#` starting a comment, and a blank line or a comment
// alone nothing. A line GitHub cannot read is skipped, as GitHub skips it: one whose pattern
// negates (`!`) or holds a character range (`[ ]`), neither of which CODEOWNERS supports.
func ParseCodeOwners(content string) CodeOwners {
	var c CodeOwners
	for line := range strings.Lines(content) {
		if i := strings.Index(line, "#"); i >= 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "!") || strings.ContainsAny(fields[0], "[]") {
			continue
		}
		pattern, err := regexp.Compile(codeOwnersPattern(fields[0]))
		if err != nil {
			continue
		}
		c.lines = append(c.lines, codeOwnersLine{pattern: pattern, owners: fields[1:]})
	}
	return c
}

// codeOwnersPattern is the regular expression of a CODEOWNERS pattern, by gitignore's rules as
// GitHub applies them (the rules github.com/hmarr/codeowners implements): a pattern with no slash
// but a trailing one matches at any depth, as a leading `**/` does, and any other is anchored at
// the root, a leading slash dropped; a trailing slash matches everything under a directory of
// that name; `**` alone as a segment matches any run of segments; a last segment `*` matches one
// path segment and nothing under it, while any other last segment matches a file of that name and
// everything under a directory of that name; within a segment `*` matches any run of characters
// but `/` and `?` one character but `/`; and `\` takes the next character as it is.
func codeOwnersPattern(pattern string) string {
	segments := strings.Split(pattern, "/")
	if segments[0] == "" {
		segments = segments[1:]
	} else if (len(segments) == 1 || len(segments) == 2 && segments[1] == "") && segments[0] != "**" {
		segments = append([]string{"**"}, segments...)
	}
	if len(segments) > 1 && segments[len(segments)-1] == "" {
		segments[len(segments)-1] = "**"
	}
	var re strings.Builder
	re.WriteString(`\A`)
	last := len(segments) - 1
	slash := false
	for i, segment := range segments {
		switch {
		case segment == "**" && i == 0 && i == last:
			re.WriteString(`.+`)
		case segment == "**" && i == 0:
			re.WriteString(`(?:.+/)?`)
			slash = false
		case segment == "**" && i == last:
			re.WriteString(`/.*`)
		case segment == "**":
			re.WriteString(`(?:/.+)?`)
			slash = true
		case segment == "*":
			if slash {
				re.WriteString(`/`)
			}
			re.WriteString(`[^/]+`)
			slash = true
		default:
			if slash {
				re.WriteString(`/`)
			}
			escaped := false
			for _, ch := range segment {
				switch {
				case escaped:
					escaped = false
					re.WriteString(regexp.QuoteMeta(string(ch)))
				case ch == '\\':
					escaped = true
				case ch == '*':
					re.WriteString(`[^/]*`)
				case ch == '?':
					re.WriteString(`[^/]`)
				default:
					re.WriteString(regexp.QuoteMeta(string(ch)))
				}
			}
			if i == last {
				re.WriteString(`(?:/.*)?`)
			}
			slash = true
		}
	}
	re.WriteString(`\z`)
	return re.String()
}

// Owners is the owners of path, a path from the repository's root: those of the last line whose
// pattern matches it, as written, and none where no line matches or the last that matches names no
// owner.
func (c CodeOwners) Owners(path string) []string {
	for _, line := range slices.Backward(c.lines) {
		if line.pattern.MatchString(path) {
			if len(line.owners) == 0 {
				return nil
			}
			return line.owners
		}
	}
	return nil
}

// Teams is each team the file names as an owner, org/team lower-cased, once each, sorted.
func (c CodeOwners) Teams() []string {
	var teams []string
	for _, line := range c.lines {
		for _, owner := range line.owners {
			if team, ok := codeOwnersTeam(owner); ok && !slices.Contains(teams, team) {
				teams = append(teams, team)
			}
		}
	}
	slices.Sort(teams)
	return teams
}

// codeOwnersTeam is owner as a team, org/team lower-cased, where it names one (@org/team).
func codeOwnersTeam(owner string) (string, bool) {
	name, ok := strings.CutPrefix(owner, "@")
	if !ok || !strings.Contains(name, "/") {
		return "", false
	}
	return strings.ToLower(name), true
}

// Sets is, of files, one CodeOwnerSet for each distinct set of owners the files' last matching
// lines name, files no line owns left out: Path is the first file in path order with those owners,
// Owners the line's owners as written, and Members each login that approves for the set, every
// named user and every member of each named team (members, keyed as Teams keys a team), lower-
// cased and sorted; an email names no login and adds none. The sets are in the order of their
// paths. missing names the first team members holds no entry for, and the sets are then none.
func (c CodeOwners) Sets(files []string, members map[string][]string) ([]CodeOwnerSet, string) {
	files = slices.Sorted(slices.Values(files))
	var sets []CodeOwnerSet
	seen := map[string]bool{}
	for _, file := range files {
		owners := c.Owners(file)
		if len(owners) == 0 {
			continue
		}
		key := strings.ToLower(strings.Join(owners, " "))
		if seen[key] {
			continue
		}
		seen[key] = true
		set := CodeOwnerSet{Path: file, Owners: slices.Clone(owners)}
		for _, owner := range owners {
			var logins []string
			if team, ok := codeOwnersTeam(owner); ok {
				known, read := members[team]
				if !read {
					return nil, team
				}
				logins = known
			} else if login, ok := strings.CutPrefix(owner, "@"); ok {
				logins = []string{login}
			}
			for _, login := range logins {
				if login = strings.ToLower(login); !slices.Contains(set.Members, login) {
					set.Members = append(set.Members, login)
				}
			}
		}
		slices.Sort(set.Members)
		sets = append(sets, set)
	}
	return sets, ""
}
