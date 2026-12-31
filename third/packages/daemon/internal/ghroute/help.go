package ghroute

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type ghFlag struct {
	value, optional, uncertain bool
	placeholder, description   string
	selects                    string
}

type ghArg struct {
	name  string
	kind  ghArgKind
	known bool
}

type ghSlot struct {
	args     []ghArg
	variadic bool
}

type ghCommand struct {
	path                          []string
	aliases                       map[string]bool
	group, runs                   bool
	listed, ghAliases, extensions map[string]bool
	flags                         map[string]ghFlag
	shorts                        map[byte]string
	slots                         []ghSlot
	passthrough, passesGitFlags   bool
}

var (
	ghFlagLine      = regexp.MustCompile(`^\s+(?:-([A-Za-z0-9]), )?--([A-Za-z0-9][A-Za-z0-9-]*)(\[=true\|false\])?(?: (\S+))?(?:\s{2,}(.*)|\s*)$`)
	ghCommandWord   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	ghSlotName      = regexp.MustCompile(`<([^>]+)>`)
	ghListedCommand = regexp.MustCompile(`^\s+(\S+):(?:\s|$)`)
)

var ghRunsAnotherProgram = map[string]bool{"copilot": true, "extension exec": true}

func readGhCommand(path []string, what string, help func(path []string) (string, error)) (ghCommand, error) {
	text, err := help(path)
	if err != nil {
		return ghCommand{}, fmt.Errorf("cannot read %s: %w; run gh's own command, and pass -R <owner>/<repo> to name its repository", what, err)
	}
	return parseGhHelp(path, what, text)
}

func parseGhHelp(requested []string, what, text string) (ghCommand, error) {
	spelled := strings.Join(append([]string{"gh"}, requested...), " ")
	lines := strings.Split(text, "\n")
	var usage, section string
	ownOptions := false
	cmd := ghCommand{
		aliases: map[string]bool{}, listed: map[string]bool{}, ghAliases: map[string]bool{}, extensions: map[string]bool{},
		flags: map[string]ghFlag{}, shorts: map[byte]string{},
	}
	for i, line := range lines {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			entry := strings.TrimSpace(line)
			switch {
			case entry == "":
			case section == "FLAGS" || section == "INHERITED FLAGS":
				if !strings.HasPrefix(entry, "-") {
					return ghCommand{}, fmt.Errorf("cannot read the options of %s: a line %q of its %s names no option; pass -R <owner>/<repo>", what, entry, section)
				}
				if err := cmd.addFlag(line); err != nil {
					return ghCommand{}, fmt.Errorf("cannot read the options of %s: %w; pass -R <owner>/<repo>", what, err)
				}
				if section == "FLAGS" {
					ownOptions = true
				}
			case section == "ALIASES":
				for _, alias := range strings.Split(entry, ",") {
					cmd.aliases[strings.TrimSpace(alias)] = true
				}
			case strings.HasSuffix(section, "COMMANDS") || section == "HELP TOPICS":
				listed := ghListedCommand.FindStringSubmatch(line)
				if listed == nil {
					return ghCommand{}, fmt.Errorf("cannot read %s's %s: %q; run gh's own commands, with -R <owner>/<repo>", what, section, entry)
				}
				cmd.listed[listed[1]] = true
				switch section {
				case "ALIAS COMMANDS":
					cmd.ghAliases[listed[1]] = true
				case "EXTENSION COMMANDS":
					cmd.extensions[listed[1]] = true
				}
			}
			continue
		}
		if (section == "FLAGS" || section == "INHERITED FLAGS") && strings.HasPrefix(line, "-") {
			return ghCommand{}, fmt.Errorf("cannot read the options of %s: a line %q at the margin of its %s; pass -R <owner>/<repo>", what, strings.TrimSpace(line), section)
		}
		section = strings.TrimSpace(line)
		if strings.HasSuffix(section, "COMMANDS") {
			cmd.group = true
		}
		if section == "USAGE" && usage == "" {
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) != "" {
					usage = strings.TrimSpace(next)
					break
				}
			}
		}
	}
	words := strings.Fields(usage)
	if len(words) == 0 || words[0] != "gh" {
		return ghCommand{}, fmt.Errorf("cannot read %s: its help names no usage; run gh's own command, and pass -R <owner>/<repo> to name its repository", what)
	}
	n := 1
	for n < len(words) && ghCommandWord.MatchString(words[n]) {
		n++
	}
	cmd.path = words[1:n]
	switch {
	case len(cmd.path) < len(requested) && slices.Equal(cmd.path, requested[:len(cmd.path)]):
		return ghCommand{}, fmt.Errorf("gh has no command %s, so it sends no token; pass -R <owner>/<repo>", what)
	case !slices.Equal(cmd.path, requested) && !cmd.aliases[spelled]:
		return ghCommand{}, fmt.Errorf("cannot tell which repository the command targets: %s prints the help of `gh %s`, which lists no such alias, so it is a gh alias, whose expansion may name a repository of its own, and it sends no token; run the gh command it stands for, with -R <owner>/<repo>", what, strings.Join(cmd.path, " "))
	}
	args := strings.Join(words[n:], " ")
	switch {
	case ghUsageNamesSubcommands(args):
		cmd.group = true
	case cmd.group && ownOptions:
		cmd.runs = true
	}
	if cmd.group && !cmd.runs {
		return cmd, nil
	}
	if _, ok := cmd.flags["help"]; !ok {
		return ghCommand{}, fmt.Errorf("cannot read the options of %s: its help lists no --help, so it is no command's whole help; pass -R <owner>/<repo>", what)
	}
	for name, flag := range cmd.flags {
		flag.selects = ghOptionKind(cmd.path, name, flag)
		cmd.flags[name] = flag
	}
	cmd.slots, cmd.passthrough = ghSlots(cmd.path, args)
	if cmd.passthrough {
		placeholder := ""
		if match := ghPassedOnRule.FindStringSubmatch(args); match != nil {
			placeholder = match[1]
		}
		gitFlags, known := ghPassedOnPlaceholders[placeholder]
		leaf := strings.Join(cmd.path, " ")
		switch {
		case ghCloneLeaves[leaf]:
			cmd.passesGitFlags = true
		case !known:
			return ghCommand{}, fmt.Errorf("%s passes %q on after `--`, which is none this command reads (%s), so it cannot tell what gh hands on; it sends nothing", what, placeholder, strings.Join(slices.Sorted(maps.Keys(ghPassedOnPlaceholders)), ", "))
		default:
			cmd.passesGitFlags = gitFlags
		}
	}
	return cmd, nil
}

var ghPassedOnRule = regexp.MustCompile(`\[--[\s\[]+(<[^>]*>)`)

var ghPassedOnPlaceholders = map[string]bool{"<gitflags>": true, "<ssh-flags>": false, "<scp flags>": false}

var ghCloneLeaves = map[string]bool{"repo clone": true, "repo fork": true, "gist clone": true}

func ghUsageNamesSubcommands(args string) bool {
	return strings.HasPrefix(args, "<command>") || strings.HasPrefix(args, "[subcommand]") || strings.HasPrefix(args, "<subcommand>")
}

func ghHelpTarget(words []string, help func(path []string) (string, error)) (path []string, err error) {
	walk := ghWalk{help: help}
	for i, word := range words {
		if strings.HasPrefix(word, "-") {
			return nil, cannotPlace(Shown(word, "an option given to gh help"), "is refused: `gh help` takes only the names of commands", false)
		}
		if err := walk.check(word); err != nil {
			return nil, err
		}
		if i == len(words)-1 {
			break
		}
		read, err := walk.read(word)
		if err != nil {
			return nil, err
		}
		if !read.group || (read.runs && !read.listed[words[i+1]]) {
			return words[:i+1], nil
		}
	}
	return words, nil
}

type ghWalk struct {
	help   func(path []string) (string, error)
	parent *ghCommand
	path   []string
}

func (w *ghWalk) check(word string) error {
	if w.parent == nil {
		gh, err := readGhCommand(nil, "`gh`", w.help)
		if err != nil {
			return err
		}
		w.parent = &gh
	}
	if path := strings.Join(append(slices.Clone(w.path), word), " "); ghRunsAnotherProgram[path] {
		return fmt.Errorf("cannot tell which repository the command targets: `gh %s` runs another program, which reads gh's token itself, so it sends no token; run gh's own commands, with -R <owner>/<repo>", path)
	}
	if err := w.parent.mayRead(word); err != nil {
		return err
	}
	if len(w.path) == 0 && !w.parent.listed[word] {
		return fmt.Errorf("cannot tell which repository the command targets: %s is no command gh's own help lists, and gh may answer it by installing an extension, so it sends no token; run gh's own commands, with -R <owner>/<repo>",
			Shown(word, "the command's first word"))
	}
	return nil
}

func (w *ghWalk) read(word string) (ghCommand, error) {
	cmd, err := readGhCommand(append(slices.Clone(w.path), word), w.named(word), w.help)
	if err != nil {
		return ghCommand{}, err
	}
	w.path = cmd.path
	if cmd.group {
		w.parent = &cmd
	}
	return cmd, nil
}

func (w *ghWalk) named(word string) string {
	path := "`" + strings.Join(append([]string{"gh"}, w.path...), " ") + "`"
	if w.parent.listed[word] {
		return path + " and " + strconv.Quote(word)
	}
	return path + " and " + Shown(word, "a subcommand its help does not list")
}

func (c *ghCommand) mayRead(word string) error {
	switch {
	case c.ghAliases[word]:
		return fmt.Errorf("cannot tell which repository the command targets: %q is a gh alias, whose expansion may name a repository of its own, so it sends no token; run the gh command it stands for, with -R <owner>/<repo>", word)
	case c.extensions[word]:
		return fmt.Errorf("cannot tell which repository the command targets: %q is a gh extension, which reads gh's token itself, so it sends no token; run gh's own commands, with -R <owner>/<repo>", word)
	}
	return nil
}

func (c *ghCommand) addFlag(line string) error {
	match := ghFlagLine.FindStringSubmatch(line)
	if match == nil {
		return fmt.Errorf("an option line %q", strings.TrimSpace(line))
	}
	if match[3] != "" && match[4] != "" {
		return fmt.Errorf("an option line %q, which marks its option boolean and names a value", strings.TrimSpace(line))
	}
	if strings.HasPrefix(match[4], "[=") {
		return fmt.Errorf("an option line %q, whose optional-value marker names no type", strings.TrimSpace(line))
	}
	if _, repeated := c.flags[match[2]]; repeated {
		return fmt.Errorf("an option line %q, which lists --%s again", strings.TrimSpace(line), match[2])
	}
	if match[1] != "" {
		if prior, repeated := c.shorts[match[1][0]]; repeated {
			return fmt.Errorf("an option line %q, whose -%s the help already gives --%s", strings.TrimSpace(line), match[1], prior)
		}
	}
	flag := ghFlag{placeholder: match[4], description: match[5]}
	if flag.placeholder != "" {
		flag.value = true
		if before, _, found := strings.Cut(flag.placeholder, "[="); found && before != "" {
			flag.optional, flag.placeholder = true, before
		}
		if strings.HasPrefix(flag.placeholder, "-") || flag.placeholder == "count" {
			flag.uncertain = true
		}
	}
	c.flags[match[2]] = flag
	if match[1] != "" {
		c.shorts[match[1][0]] = match[2]
	}
	return nil
}

func ghSlots(path []string, args string) (slots []ghSlot, passthrough bool) {
	var groups []string
	depth, start := 0, -1
	for i, r := range args {
		switch {
		case r == '[' || r == '{':
			if depth == 0 {
				start = i
			}
			depth++
		case r == ']' || r == '}':
			depth--
			if depth == 0 && start >= 0 {
				groups = append(groups, args[start:i+1])
				start = -1
			}
		case r == ' ' && depth == 0:
			if start >= 0 {
				groups = append(groups, args[start:i])
				start = -1
			}
		default:
			if depth == 0 && start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		groups = append(groups, args[start:])
	}
	for _, group := range groups {
		inner := strings.Trim(group, "[]{}")
		switch {
		case group == "[flags]":
		case strings.HasPrefix(inner, "-- ") || inner == "--":
			passthrough = true
		case strings.HasPrefix(inner, "-"):
		default:
			var names []string
			for _, m := range ghSlotName.FindAllStringSubmatch(group, -1) {
				names = append(names, m[1])
			}
			if len(names) == 0 {
				names = strings.Fields(strings.ReplaceAll(inner, "|", " "))
			}
			slot := ghSlot{variadic: strings.Contains(group, "...")}
			for _, name := range names {
				kind, known := ghArgKindOf(path, name)
				slot.args = append(slot.args, ghArg{name: name, kind: kind, known: known})
			}
			slots = append(slots, slot)
		}
	}
	return slots, passthrough
}

type ghArgKind struct {
	kind string
	many bool
}

var ghSlotKinds = map[string]ghArgKind{
	"repository":             {kind: "repository"},
	"destination-repo":       {kind: "second-repository"},
	"destination-repository": {kind: "second-repository"},
	"source-repository":      {kind: "second-repository"},
	"owner":                  {kind: "owner"},
	"url":                    {kind: "url"},
	"urls":                   {kind: "url", many: true},
	"pr-url":                 {kind: "url"},
	"discussion-url":         {kind: "url"},
	"comment-url":            {kind: "url"},
	"query":                  {kind: "query", many: true},
	"number":                 {kind: "number"},
	"numbers":                {kind: "number", many: true},
	"pr-number":              {kind: "number"},
	"files":                  {many: true}, "sources": {many: true},
	"alias": {}, "asset-name": {}, "branch": {}, "cache-id": {}, "cache-key": {}, "comment-id": {},
	"commit-sha": {}, "commit-SHA": {}, "dest": {}, "directory": {}, "expansion": {}, "file-path": {},
	"filename": {}, "flag": {}, "gist": {}, "id": {}, "image-uri": {}, "key": {}, "key-file": {kind: "file"},
	"key-id": {}, "keyPrefix": {}, "license-key": {}, "local-port": {}, "name": {}, "new-filename": {},
	"newFilename": {}, "new-name": {}, "old-filename": {}, "oldFilename": {}, "path": {}, "pattern": {},
	"pr-branch": {}, "prompt": {}, "remote-port": {}, "ruleset-id": {}, "run-id": {}, "secret-name": {},
	"session-id": {}, "shell": {}, "skill": {}, "skill[@version]": {}, "spdx-id": {}, "SPDX-ID": {},
	"tag": {}, "task description": {}, "template": {}, "type": {}, "urlTemplate": {}, "value": {},
	"variable-name": {}, "workflow-id": {}, "workflow-name": {},
}

type ghLeafQuirk struct {
	readsGHRepo, readsAllRemotes, pullRequestFinder bool
	targetOption                                    string
	slotKinds                                       map[string]ghArgKind
}

var ghLeafQuirks = map[string]ghLeafQuirk{
	"project link":     {readsGHRepo: true, targetOption: "team"},
	"project unlink":   {readsGHRepo: true, targetOption: "team"},
	"repo set-default": {readsAllRemotes: true},
	"repo create":      {slotKinds: map[string]ghArgKind{"name": {kind: "new-repository"}}},
}

func quirkOf(path []string) ghLeafQuirk {
	quirk := ghLeafQuirks[strings.Join(path, " ")]
	if len(path) > 0 && path[0] == "pr" {
		quirk.pullRequestFinder = true
	}
	return quirk
}

func ghArgKindOf(path []string, name string) (ghArgKind, bool) {
	if kind, ok := quirkOf(path).slotKinds[name]; ok {
		return kind, true
	}
	kind, ok := ghSlotKinds[name]
	return kind, ok
}

var ghKindRank = map[string]int{"": 0, "number": 1, "new-repository": 2, "url": 3, "query": 4, "owner": 5, "second-repository": 6, "repository": 7}

func (s ghSlot) kind() (kind, unknown string) {
	if len(s.args) == 0 {
		return "", "an argument with no name"
	}
	for _, arg := range s.args {
		if !arg.known {
			return "", arg.name
		}
		if ghKindRank[arg.kind.kind] > ghKindRank[kind] {
			kind = arg.kind.kind
		}
	}
	return kind, ""
}

func (s ghSlot) takes(kind string) bool {
	return slices.ContainsFunc(s.args, func(arg ghArg) bool { return arg.kind.kind == kind })
}

func (s ghSlot) takesMany() bool {
	return s.variadic || slices.ContainsFunc(s.args, func(arg ghArg) bool { return arg.kind.many })
}

func (c *ghCommand) slotsFor(n int) ([]ghSlot, bool) {
	indexes, ok := c.slotIndexes(n)
	placed := make([]ghSlot, len(indexes))
	for i, index := range indexes {
		placed[i] = c.slots[index]
	}
	return placed, ok
}

func (c *ghCommand) slotIndexes(n int) ([]int, bool) {
	many := slices.IndexFunc(c.slots, ghSlot.takesMany)
	if many < 0 && n > len(c.slots) {
		return nil, false
	}
	after := len(c.slots) - many - 1
	indexes := make([]int, n)
	for i := range indexes {
		switch {
		case many < 0 || i < many:
			indexes[i] = i
		case i >= max(n-after, many+1):
			indexes[i] = len(c.slots) - (n - i)
		default:
			indexes[i] = many
		}
	}
	return indexes, true
}

func (c *ghCommand) readsOwnRepository(n int) bool {
	if c.readsGHRepo() {
		return true
	}
	indexes, _ := c.slotIndexes(n)
	for index, slot := range c.slots {
		if (slot.takes("repository") || slot.takes("second-repository")) && !slices.Contains(indexes, index) {
			return true
		}
	}
	return false
}

var ghOptionKinds = map[string]string{
	"--repo [HOST/]OWNER/REPO":     "repository",
	"--repo OWNER/REPO":            "repository",
	"--repo string":                "repository",
	"--repo strings":               "repository",
	"--branch-repo string":         "repository",
	"--template repository":        "repository",
	"--project owner/number":       "owner/name",
	"repo sync --source string":    "repository",
	"--repos repositories":         "org-repositories",
	"--owner string":               "owner",
	"--owner strings":              "owner",
	"--org string":                 "owner",
	"--org organization":           "owner",
	"--org login":                  "owner",
	"--repo-owner string":          "owner",
	"--source-owner string":        "owner",
	"--target-owner string":        "owner",
	"--hostname string":            "host",
	"--url string":                 "url",
	"--add-blocked-by number":      "url",
	"--add-blocking number":        "url",
	"--remove-blocked-by number":   "url",
	"--remove-blocking number":     "url",
	"--add-sub-issue number":       "url",
	"--remove-sub-issue number":    "url",
	"--parent number":              "url",
	"--duplicate-of string":        "url",
	"--blocked-by numbers":         "url",
	"--blocking numbers":           "url",
	"project link --team string":   "owner/name",
	"project unlink --team string": "owner/name",
	"--team-mentions string":       "nothing",
	"--reviewer handle":            "nothing",
	"--review-requested user":      "nothing",
	"--signer-repo string":         "nothing",
	"--signer-workflow string":     "nothing",
	"--source-digest string":       "nothing",
	"--source-ref string":          "nothing",
	"--tuf-url string":             "nothing",
	"--exclude strings":            "nothing",
	"--head string":                "nothing",
	"--branch string":              "nothing",
	"--homepage URL":               "nothing",
	"--team name":                  "nothing",
	"repo create --source string":  "nothing",
	"--fork-name string":           "nothing",
	"--remote string":              "nothing",
	"--description string":         "nothing",
	"--gitignore string":           "nothing",
	"--license string":             "nothing",
	"--default-branch name":        "nothing",
	"--add-topic strings":          "nothing",
	"--remove-topic strings":       "nothing",
	"--visibility string":          "nothing",
	"--visibility strings":         "nothing",
	"--limit int":                  "nothing",
	"--order string":               "nothing",
	"--sort string":                "nothing",
	"--match strings":              "nothing",
	"--include-forks string":       "nothing",
	"--user username":              "nothing",
}

var ghMentionsSelector = regexp.MustCompile(`(?i)repositor|owner|organi[sz]ation|\borg\b|\burls?\b|\brepo\b|\bteams?\b`)

func ghOptionKind(path []string, name string, flag ghFlag) string {
	if !flag.value {
		return "nothing"
	}
	key := "--" + name + " " + flag.placeholder
	if kind, ok := ghOptionKinds[strings.Join(path, " ")+" "+key]; ok {
		return kind
	}
	if kind, ok := ghOptionKinds[key]; ok {
		return kind
	}
	if ghMentionsSelector.MatchString(flag.description) || ghMentionsSelector.MatchString(flag.placeholder) {
		return "unknown"
	}
	return ""
}

func (c *ghCommand) readsGHRepo() bool {
	return c.flags["repo"].placeholder == "[HOST/]OWNER/REPO" || quirkOf(c.path).readsGHRepo
}

var ghDefaultMarkerGroups = map[string]bool{
	"agent-task": true, "browse": true, "discussion": true, "pr": true, "org": true, "issue": true, "release": true,
	"repo": true, "ruleset": true, "run": true, "workflow": true, "label": true, "cache": true, "api": true,
}

func (c *ghCommand) honoursDefaultMarker(parsed ghArgs) bool {
	if !ghDefaultMarkerGroups[c.path[0]] {
		return false
	}
	if !quirkOf(c.path).readsAllRemotes {
		return true
	}
	return slices.Equal(c.path, []string{"repo", "set-default"}) && (parsed.booleans["view"] || parsed.booleans["unset"])
}

func (c *ghCommand) isAPI() bool { return slices.Equal(c.path, []string{"api"}) }

func (c *ghCommand) quoted() string { return "`gh " + strings.Join(c.path, " ") + "`" }
