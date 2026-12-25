package sqllint

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

const (
	command       = "go run ./internal/dispatch/tables/cmd/sqllint "
	lowerCommand  = command + "-baseline"
	ruleCommand   = command + "-baseline-init "
	numberCommand = command + "-baseline-add-files <file-list> -pull-request <n>"
)

// numberedRules are the rules whose lines a pull request below the cutoff may add.
var numberedRules = []string{"place", "import", "dynamic", "owner"}

// judge compares the head's lists with its tree and with the base's lists.
type judge struct {
	census  *Census
	head    lists
	base    *base
	numbers []int
}

// refusals names each line that the tree or the base refuses. A nil base compares nothing.
func (j judge) refusals() []string {
	found := j.exact()
	if j.base != nil {
		found = append(found, j.onlyShorter()...)
	}
	slices.Sort(found)
	return found
}

func (j judge) exact() []string {
	var found []string
	for file, needs := range j.census.Lists {
		for key, need := range needs {
			if line, listed := j.head.files[file][key]; !listed || !covers(line, need) {
				entry := Entry{file, key}
				found = append(found, fmt.Sprintf("%s. %s admits %s of it, and the tree needs %q. %s",
					j.where(entry), listPath(file), admits(key, line, listed), formatLine(key, need), j.remedy(entry)))
			}
		}
	}
	for file, lines := range j.head.files {
		for key, line := range lines {
			if need, held := j.census.Lists[file][key]; !held || !covers(need, line) {
				found = append(found, fmt.Sprintf("%s: the line %q admits more than the tree holds, which is %s. In packages/envoy, lower it: `%s`",
					listPath(file), formatLine(key, line), admits(key, need, held), lowerCommand))
			}
		}
	}
	return found
}

func admits(key tables.BaselineKey, line tables.Allowance, held bool) string {
	if !held {
		return "nothing"
	}
	return fmt.Sprintf("%q", formatLine(key, line))
}

func (j judge) onlyShorter() []string {
	var found []string
	if head, base := j.head.cutoff, j.base.cutoff; head.PullRequest > base.PullRequest || head.Migration > base.Migration {
		found = append(found, fmt.Sprintf("%s: the cutoff rose from pull-request=%d migration=%d to pull-request=%d migration=%d, and it may only go down",
			listPath(tables.CutoffFile), base.PullRequest, base.Migration, head.PullRequest, head.Migration))
	}
	for rule := range j.base.rules {
		if !j.head.rules[rule] {
			found = append(found, fmt.Sprintf("%s: the rule %q left the list, and a rule stays: put it back", listPath(tables.RulesFile), rule))
		}
	}
	base := byIdentity(j.base.files)
	for identity, lines := range byIdentity(j.head.files) {
		if !j.base.rules[identity.Rule] {
			continue
		}
		compare := j.unmatched
		if identity.Rule == "import" {
			compare = j.importGrowth
		}
		for _, line := range compare(lines, base[identity]) {
			found = append(found, fmt.Sprintf("%s. The line %q of %s is more than the base's lists admit: %s. %s",
				j.where(line.Entry), formatLine(line.Key, line.Allowance), listPath(line.File), j.unnumbered(line), j.remedy(line.Entry)))
		}
	}
	return found
}

type listLine struct {
	Entry
	tables.Allowance
}

// byIdentity groups lines by their rule and their function's own name. A receiver and a file are no
// part of it, so a line follows its function to another type, file or package.
func byIdentity(files map[string]tables.Baseline) map[tables.BaselineKey][]listLine {
	groups := map[tables.BaselineKey][]listLine{}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		for key, line := range files[file] {
			identity := identityOf(key)
			groups[identity] = append(groups[identity], listLine{Entry{file, key}, line})
		}
	}
	for _, lines := range groups {
		slices.SortFunc(lines, func(a, b listLine) int {
			return strings.Compare(a.File+" "+a.Key.Kind+" "+a.Key.Name, b.File+" "+b.Key.Kind+" "+b.Key.Name)
		})
	}
	return groups
}

func identityOf(key tables.BaselineKey) tables.BaselineKey {
	if key.Kind == "func" {
		key.Name = key.Name[strings.LastIndex(key.Name, ".")+1:]
	}
	if key.Rule == "import" {
		return tables.BaselineKey{Rule: key.Rule}
	}
	return key
}

func (j judge) numberedAtBase(line listLine) bool {
	for _, lines := range j.base.files {
		for key, old := range lines {
			if identityOf(key) == identityOf(line.Key) && old.PullRequest == line.PullRequest {
				return true
			}
		}
	}
	return false
}

// unmatched gives each line that no number admits a base line of its own, and returns the lines that
// get none.
func (j judge) unmatched(lines, base []listLine) []listLine {
	var needs []listLine
	for _, line := range lines {
		if j.unnumbered(line) == "" {
			base = slices.DeleteFunc(slices.Clone(base), func(old listLine) bool { return old.Entry == line.Entry })
			continue
		}
		need := line
		if line.Key.Rule == "owner" {
			need.Allowance = j.withoutReowned(line)
			if len(need.Writes) == 0 {
				continue
			}
		}
		needs = append(needs, need)
	}
	// A line that the base holds in the same place claims first, so the refusal names the new one.
	slices.SortStableFunc(needs, func(a, b listLine) int { return j.moved(a) - j.moved(b) })
	holder := make([]int, len(base))
	var claim func(need int, tried []bool) bool
	claim = func(need int, tried []bool) bool {
		for i, old := range base {
			if tried[i] || !covers(old.Allowance, needs[need].Allowance) {
				continue
			}
			tried[i] = true
			if holder[i] == 0 || claim(holder[i]-1, tried) {
				holder[i] = need + 1
				return true
			}
		}
		return false
	}
	var refused []listLine
	for i, need := range needs {
		if !claim(i, make([]bool, len(base))) {
			refused = append(refused, need)
		}
	}
	return refused
}

func (j judge) moved(line listLine) int {
	if _, same := j.base.files[line.File][line.Key]; same {
		return 0
	}
	return 1
}

// importGrowth compares the number of files that import pgx in all packages, since an import has no
// function that a line could follow.
func (j judge) importGrowth(lines, base []listLine) []listLine {
	left := 0
	for _, old := range base {
		left += old.Sites
	}
	var grown []listLine
	for _, line := range lines {
		more := line.Sites - j.base.files[line.File][line.Key].Sites
		if more > 0 && j.unnumbered(line) == "" {
			left += more
		} else if more > 0 {
			grown = append(grown, line)
		}
		left -= line.Sites
	}
	if left >= 0 {
		return nil
	}
	return grown
}

// withoutReowned takes from an owner line the writes to tables whose record the change gave to
// another owner.
func (j judge) withoutReowned(line listLine) tables.Allowance {
	reowned := func(table string) bool {
		owner, held := j.base.owners[table]
		record, exists := j.census.Set.Records[table]
		return held && exists && owner != record.Owner
	}
	need := line.Allowance
	need.Writes = slices.DeleteFunc(slices.Clone(line.Writes), reowned)
	for _, site := range j.census.Sites[line.Entry] {
		if need.Sites > 0 && !slices.ContainsFunc(site.Writes, func(table string) bool { return !reowned(table) }) {
			need.Sites--
		}
	}
	return need
}

// unnumbered says why the line's pull request number does not admit it, or nothing where it does.
func (j judge) unnumbered(line listLine) string {
	cutoff := j.base.cutoff.PullRequest
	number := line.PullRequest
	switch {
	case !slices.Contains(numberedRules, line.Key.Rule):
		return fmt.Sprintf("no number admits a line of the rule %q", line.Key.Rule)
	case number == 0:
		return "it has no pull request number"
	case number >= cutoff:
		return fmt.Sprintf("pr=%d is not below the base's cutoff %d", number, cutoff)
	case !slices.Contains(j.numbers, number):
		return fmt.Sprintf("pr=%d is no pull request of this run", number)
	case j.numberedAtBase(line):
		return fmt.Sprintf("the base holds the line with pr=%d, and such a line may only shrink", number)
	case !slices.ContainsFunc(j.census.Sites[line.Entry], j.changed):
		return "the file that holds it equals the base's copy"
	}
	return ""
}

func (j judge) changed(site sqlsites.Site) bool {
	data, err := fs.ReadFile(j.census.Repo, site.Position.Filename)
	oid, held := j.base.blobs[site.Position.Filename]
	return err == nil && (!held || oid != blobID(data, len(oid)))
}

// where names the sites of entry. A package can have hundreds of files that import pgx, so against
// a base it names only the files that the change adds or changes.
func (j judge) where(entry Entry) string {
	sites := j.census.Sites[entry]
	if entry.Key.Rule == "import" && j.base != nil {
		if changed := slices.DeleteFunc(slices.Clone(sites), func(site sqlsites.Site) bool { return !j.changed(site) }); len(changed) > 0 {
			sites = changed
		}
	}
	const most = 5
	var text []string
	for i, site := range sites {
		if i == most {
			text = append(text, fmt.Sprintf("and %d more", len(sites)-most))
			break
		}
		holder := entry.Key.Kind + " " + entry.Key.Name + ": "
		if entry.Key.Rule == "import" {
			holder = ""
		}
		text = append(text, fmt.Sprintf("%s: %s: %s%s", site.Position, entry.Key.Rule, holder, site.Detail))
	}
	if len(text) == 0 {
		return listPath(entry.File) + ": " + entry.Key.Rule + ": " + entry.Key.Kind + " " + entry.Key.Name
	}
	return strings.Join(text, "; ")
}

func (j judge) remedy(entry Entry) string {
	cutoff := j.head.cutoff.PullRequest
	if j.base != nil {
		cutoff = j.base.cutoff.PullRequest
	}
	text := fmt.Sprintf("In packages/envoy, a function that moved, the first lines of a rule and a write to a table that this change gives to another owner: `%s%s`.", ruleCommand, entry.Key.Rule)
	if slices.Contains(numberedRules, entry.Key.Rule) {
		text += fmt.Sprintf(" A pull request below the cutoff %d may list the sites of the files that it changes: delete a line that has no number or a wrong one, write the files' paths from the repository's root to <file-list>, one on each line, and run `%s` with its number", cutoff, numberCommand)
	}
	return text
}
