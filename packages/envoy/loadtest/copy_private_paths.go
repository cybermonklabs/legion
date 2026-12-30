package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	copyPathDraws  = 4096
	copyPathDigits = "0123456789abcdefghijklmnopqrstuvwxyz"
	copyPathFolder = "\x00\x00\x00\x00\x00\x00\x00"
	copyTitleBytes = 255
	copyPathsWhy   = "; a file path that only a private repository, a pull request of a private or author-only issue or a private project holds takes one " +
		"replacement in every column that names it (scrubPrivatePaths), and a path that a public row holds stays. In a replaced path, a folder of a public " +
		"path stays, and so does a name, or the part of a name, that a pattern of a public CODEOWNERS shows; where all of a path would stay, its " +
		"last folder that no pattern names is replaced, or a folder is added. Each file keeps the owners that its repository's CODEOWNERS gives it, " +
		"or the copy refuses: before its first write, or before it writes the private projects' new keys where a pattern shows a part of one (keepCopyOwners). " +
		"Replaced names keep their order among themselves where a pattern lets them, and not beside the " +
		"names that stay, since a replacement between two public names would tell how the private one is spelt"
)

var copyPathColumns = map[string][]string{
	"architecture_snapshots":    {"files"},
	"ci_check_maps":             {"workflows"},
	"merge_window_code_owners":  {"content"},
	"delivery_settings":         {"deploy_workflow_path", "pr_checks_workflow_path"},
	"pull_request_window_files": {"files"},
}

var (
	copyOwnersComment = regexp.MustCompile(`(?m)(^|[^\\])#.*`)
	copyOwnersLabel   = regexp.MustCompile(`(?s)^(?:|.*?: )the owners of (.+?)(?: in #([0-9]+))?$`)
)

type copyPathHeld struct {
	path, table, owner string
	private            bool
}

type copyPathOwners struct {
	content string
	private bool
}

type copyPathInput struct {
	held   []copyPathHeld
	owners map[string]copyPathOwners
	names  func(string) string
}

type copyPathPlan struct {
	shown, literals, taken map[string]bool
	globs                  map[string]*regexp.Regexp
	images, paths          map[string]string
	content                map[string]string
	before                 map[string]mergewindow.CodeOwners
}

func planCopyPaths(in copyPathInput) (*copyPathPlan, error) {
	p := &copyPathPlan{
		shown: map[string]bool{}, literals: map[string]bool{}, taken: map[string]bool{}, globs: map[string]*regexp.Regexp{},
		images: map[string]string{}, paths: map[string]string{}, content: map[string]string{},
		before: map[string]mergewindow.CodeOwners{},
	}
	private, files := map[string]copyPathHeld{}, map[string]map[string]bool{}
	for _, held := range in.held {
		if held.table == "pull_request_window_files" {
			if files[held.owner] == nil {
				files[held.owner] = map[string]bool{}
			}
			files[held.owner][held.path] = true
		}
		for name := range strings.SplitSeq(held.path, "/") {
			p.taken[name] = true
		}
		if !held.private {
			p.show(held.path)
		} else if _, ok := private[held.path]; !ok {
			private[held.path] = held
		}
	}
	for repo, owners := range in.owners {
		p.before[repo] = mergewindow.ParseCodeOwners(owners.content)
		if !owners.private {
			p.showPatterns(owners.content)
		}
	}
	keeps := func(path, image string) bool {
		for repo, held := range files {
			if held[path] && !in.owners[repo].private && !slices.Equal(p.before[repo].Owners(path), p.before[repo].Owners(image)) {
				return false
			}
		}
		return true
	}
	if err := p.replace(private, keeps); err != nil {
		return nil, err
	}
	for _, repo := range slices.Sorted(maps.Keys(in.owners)) {
		p.content[repo] = in.owners[repo].content
		owners := mergewindow.ParseCodeOwners(in.names(p.content[repo])).Owners
		if in.owners[repo].private && p.content[repo] != "" {
			lines := p.ownerLines(repo, files[repo])
			p.content[repo], owners = copyOwnersContent(lines), copyLineOwners(lines, in.names)
		}
		for path := range files[repo] {
			if !sameCopyOwners(p.before[repo].Owners(path), owners(in.names(p.path(path))), in.names) {
				return nil, copyPathRefusal("merge_window_code_owners", repo)
			}
		}
	}
	return p, nil
}

func sameCopyOwners(before, after []string, names func(string) string) bool {
	return slices.EqualFunc(before, after, func(before, after string) bool { return names(before) == after })
}

func copyPathRefusal(table, owner string) error {
	return fmt.Errorf("%s: a file path of %s has no name in the copy that keeps the file's owners", table, owner)
}

func copyPathFolders(path string) []string {
	folders := []string{""}
	for at, c := range path {
		if c == '/' {
			folders = append(folders, path[:at+1])
		}
	}
	return folders
}

func (p *copyPathPlan) show(path string) {
	p.shown[path] = true
	for _, folder := range copyPathFolders(path) {
		p.shown[folder] = true
	}
}

func (p *copyPathPlan) showPatterns(content string) {
	for line := range strings.Lines(copyOwnersComment.ReplaceAllString(content, "$1")) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var names []string
		whole := true
		for segment := range strings.SplitSeq(fields[0], "/") {
			name, glob := copyPathPattern(segment)
			if glob != nil {
				p.globs[segment], whole = glob, false
				continue
			}
			p.literals[name], p.taken[name] = true, true
			names = append(names, name)
		}
		if whole {
			p.show(strings.TrimPrefix(strings.Join(names, "/"), "/"))
		}
	}
}

func copyPathPattern(segment string) (string, *regexp.Regexp) {
	var name, pattern strings.Builder
	escaped, wild := false, false
	for _, c := range segment {
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
			continue
		case c == '*':
			pattern.WriteString(".*")
			wild = true
			continue
		case c == '?':
			pattern.WriteString(".")
			wild = true
			continue
		}
		name.WriteRune(c)
		pattern.WriteString("(" + regexp.QuoteMeta(string(c)) + ")")
	}
	if !wild {
		return name.String(), nil
	}
	return "", regexp.MustCompile(`(?s)\A` + pattern.String() + `\z`)
}

func copyPathNode(names []string, i int) string {
	if i < len(names)-1 {
		return names[i] + "/"
	}
	return names[i]
}

func (p *copyPathPlan) replaced(names []string) []int {
	var out []int
	for i, name := range names {
		if node := strings.Join(append(slices.Clone(names[:i]), copyPathNode(names, i)), "/"); !p.shown[node] && !p.literals[name] {
			out = append(out, i)
		}
	}
	for i := len(names) - 1; len(out) == 0 && i >= 0; i-- {
		if !p.literals[names[i]] {
			out = append(out, i)
		}
	}
	return out
}

func (p *copyPathPlan) replace(private map[string]copyPathHeld, keeps func(path, image string) bool) error {
	paths := slices.DeleteFunc(slices.Sorted(maps.Keys(private)), func(path string) bool { return p.shown[path] })
	names := map[string]bool{}
	for _, path := range paths {
		parts := strings.Split(path, "/")
		for _, i := range p.replaced(parts) {
			names[copyPathNode(parts, i)] = true
		}
	}
	rank := 0
	for _, node := range slices.Sorted(maps.Keys(names)) {
		rank++
		if image, ok := p.image(strings.TrimSuffix(node, "/"), rank); ok {
			p.images[node] = image
		}
	}
	for _, path := range paths {
		parts := strings.Split(path, "/")
		images, replaced, ok := slices.Clone(parts), p.replaced(parts), true
		for _, i := range replaced {
			if images[i], ok = p.images[copyPathNode(parts, i)]; !ok {
				break
			}
		}
		image := strings.Join(images, "/")
		if len(replaced) == 0 {
			rank++
			image, ok = p.deeper(path, rank, keeps)
		}
		if !ok {
			return copyPathRefusal(private[path].table, private[path].owner)
		}
		p.paths[path] = image
	}
	return nil
}

func (p *copyPathPlan) deeper(path string, rank int, keeps func(path, image string) bool) (string, bool) {
	folder, ok := p.image(copyPathFolder, rank)
	for _, parent := range slices.Backward(copyPathFolders(path)) {
		image := parent + folder + "/" + strings.TrimPrefix(path, parent)
		if ok && keeps(path, image) {
			return image, true
		}
	}
	return "", false
}

func (p *copyPathPlan) image(name string, rank int) (string, bool) {
	kept, whole := make([]bool, len(name)), name == ""
	for _, glob := range p.globs {
		at, shown := glob.FindStringSubmatchIndex(name), 0
		for group := 2; group < len(at); group += 2 {
			shown += at[group+1] - at[group]
			for i := at[group]; i < at[group+1]; i++ {
				kept[i] = true
			}
		}
		whole = whole || at != nil && shown == len(name)
	}
	ranked, draws := fmt.Sprintf("p%06d", rank), copyPathDraws
	drawn := func(draw int) string { return copyPathImage(name, kept, ranked, draw) }
	if !slices.Contains(kept, false) {
		cuts := copyPathCuts(name, whole)
		draws = len(cuts)
		drawn = func(draw int) string { return name[:cuts[draw]] + ranked + name[cuts[draw]:] }
	}
	for draw := range draws {
		if image := drawn(draw); !p.taken[image] && p.matchedAlike(name, image) {
			p.taken[image] = true
			return image, true
		}
	}
	return "", false
}

func copyPathCuts(name string, whole bool) []int {
	var cuts []int
	for at := range name {
		if at > 0 {
			cuts = append(cuts, at)
		}
	}
	if whole {
		cuts = append(cuts, 0, len(name))
	}
	return cuts
}

func (p *copyPathPlan) matchedAlike(name, image string) bool {
	for _, glob := range p.globs {
		if glob.MatchString(name) != glob.MatchString(image) {
			return false
		}
	}
	return true
}

func copyPathImage(name string, kept []bool, ranked string, draw int) string {
	var b strings.Builder
	digits := draw - 1
	for i, c := range name {
		switch {
		case kept[i]:
			b.WriteRune(c)
		case draw > 0:
			b.WriteByte(copyPathDigits[digits%len(copyPathDigits)])
			digits /= len(copyPathDigits)
		case i == 0 || kept[i-1]:
			b.WriteString(ranked)
		}
	}
	return b.String()
}

func (p *copyPathPlan) path(path string) string {
	if image, ok := p.paths[path]; ok {
		return image
	}
	return path
}

func (p *copyPathPlan) ownersOf(repo, path string) string {
	return strings.Join(p.before[repo].Owners(path), " ")
}

type copyOwnersLine struct {
	place, owners string
}

func (p *copyPathPlan) ownerLines(repo string, files map[string]bool) []copyOwnersLine {
	held, counts := map[string]string{}, map[string]map[string]int{}
	for path := range files {
		image, owners := p.path(path), p.ownersOf(repo, path)
		held[image] = owners
		for _, folder := range copyPathFolders(image) {
			if counts[folder] == nil {
				counts[folder] = map[string]int{}
			}
			counts[folder][owners]++
		}
	}
	for folder := range counts {
		held[folder] = ""
	}
	var lines []copyOwnersLine
	for _, place := range slices.Sorted(maps.Keys(held)) {
		above := ""
		if place != "" {
			above = held[place[:strings.LastIndex(strings.TrimSuffix(place, "/"), "/")+1]]
		}
		if counts[place] != nil {
			held[place] = above
			for _, owners := range slices.Sorted(maps.Keys(counts[place])) {
				if counts[place][owners] > counts[place][held[place]] {
					held[place] = owners
				}
			}
		}
		if held[place] != above {
			lines = append(lines, copyOwnersLine{place: place, owners: held[place]})
		}
	}
	return lines
}

func copyOwnersContent(lines []copyOwnersLine) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(strings.TrimSpace(copyOwnersPattern(line.place)+" "+line.owners) + "\n")
	}
	return b.String()
}

func copyLineOwners(lines []copyOwnersLine, names func(string) string) func(path string) []string {
	at, matches := map[string]int{}, make([]mergewindow.CodeOwners, len(lines))
	var loose []int
	for i, line := range lines {
		at[names(line.place)] = i
		matches[i] = mergewindow.ParseCodeOwners(names(copyOwnersPattern(line.place)) + " @")
		if strings.ContainsFunc(line.place, copyOwnersUnsaid) {
			loose = append(loose, i)
		}
	}
	return func(path string) []string {
		last := -1
		judge := func(i int) {
			if i > last && matches[i].Owners(path) != nil {
				last = i
			}
		}
		for _, i := range loose {
			judge(i)
		}
		for _, place := range append(copyPathFolders(path), path) {
			if i, ok := at[place]; ok {
				judge(i)
			}
		}
		if last < 0 {
			return nil
		}
		return strings.Fields(names(lines[last].owners))
	}
}

func copyOwnersUnsaid(c rune) bool {
	return c == '[' || c == ']' || unicode.IsSpace(c)
}

func copyOwnersPattern(place string) string {
	if place == "" {
		return "*"
	}
	var b strings.Builder
	b.WriteByte('/')
	for _, c := range place {
		switch {
		case copyOwnersUnsaid(c):
			b.WriteByte('?')
			continue
		case strings.ContainsRune(`\#*?`, c):
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

type copyPathPull struct {
	repo, head string
	number     int64
	files      []string
}

type copyPathLabel struct {
	repo, lead, path, rest string
	number                 int64
	pull                   *copyPathPull
}

func readCopyPathLabel(repo, label string) (copyPathLabel, bool) {
	at := copyOwnersLabel.FindStringSubmatchIndex(label)
	if at == nil {
		return copyPathLabel{}, false
	}
	l := copyPathLabel{repo: repo, lead: label[:at[2]], path: label[at[2]:at[3]], rest: label[at[3]:]}
	if at[4] >= 0 {
		l.number, _ = strconv.ParseInt(label[at[4]:at[5]], 10, 64)
	}
	return l, true
}

func readCopyTitleLabel(repo, head, title string, pulls []*copyPathPull) (copyPathLabel, bool) {
	l, ok := readCopyPathLabel(repo, title)
	if !ok {
		return l, false
	}
	for _, pull := range pulls {
		if pull.repo != repo || pull.head != head {
			continue
		}
		rest := fmt.Sprintf(" in #%d", pull.number)
		for _, path := range pull.files {
			if clipped, _ := text.HeadBytes(l.lead+path+rest, copyTitleBytes); clipped == title {
				return copyPathLabel{repo: repo, lead: l.lead, path: path, rest: rest, number: pull.number, pull: pull}, true
			}
		}
	}
	return l, true
}

func (p *copyPathPlan) replaces(pull *copyPathPull) bool {
	return slices.ContainsFunc(pull.files, func(path string) bool { return p.path(path) != path })
}

func (p *copyPathPlan) label(l copyPathLabel) string {
	name := p.path(l.path)
	if owners := p.ownersOf(l.repo, l.path); owners != "" && l.pull != nil && p.replaces(l.pull) {
		for _, path := range l.pull.files {
			if image := p.path(path); image < name && strings.EqualFold(p.ownersOf(l.repo, path), owners) {
				name = image
			}
		}
	}
	return l.lead + name + l.rest
}

func (p *copyPathPlan) files(pull *copyPathPull) []string {
	if !p.replaces(pull) {
		return pull.files
	}
	images := make([]string, len(pull.files))
	for i, path := range pull.files {
		images[i] = p.path(path)
	}
	slices.Sort(images)
	return images
}

func copyWorkflowFile(setting string) string {
	if setting == "" || strings.Contains(setting, "/") {
		return setting
	}
	return ".github/workflows/" + setting
}

func (p *copyPathPlan) workflowSetting(setting string) string {
	if file := copyWorkflowFile(setting); p.path(file) != file {
		return p.path(file)
	}
	return setting
}

func (x *copyPrivateIDs) labelText(s string) string {
	at := copyOwnersLabel.FindStringSubmatchIndex(s)
	if at == nil {
		return x.text(s)
	}
	return x.text(s[:at[2]]) + s[at[2]:at[3]] + x.text(s[at[3]:])
}

func (x *copyPrivateIDs) ownersText(content string) string {
	var b strings.Builder
	for line := range strings.Lines(content) {
		owners := strings.TrimLeftFunc(line, unicode.IsSpace)
		if !strings.HasPrefix(owners, "#") {
			owners = strings.TrimLeftFunc(owners, func(c rune) bool { return !unicode.IsSpace(c) })
		}
		b.WriteString(strings.TrimSuffix(line, owners) + x.text(owners))
	}
	return b.String()
}

type copyMissingFacts struct {
	JudgedAt time.Time            `json:"judged_at"`
	Since    map[string]time.Time `json:"since"`
}

type copyPathRows struct {
	pulls     []*copyPathPull
	workflows []copyPathWorkflows
	deploy    string
	checks    string
	titles    []copyPathTitle
	missing   []copyPathMissing
}

type copyPathWorkflows struct {
	id    int64
	paths map[string]string
}

type copyPathTitle struct {
	head, title string
	label       copyPathLabel
}

type copyPathMissing struct {
	repo   string
	facts  copyMissingFacts
	labels map[string]copyPathLabel
}

func scrubPrivatePaths(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, privateProjects []string, seed uint64, checkpoint *copyScrubCheckpoint) error {
	const stage = "paths"
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	byTable, err := keptTextColumns(ctx, pool)
	if err != nil {
		return err
	}
	repos, public, documented, err := readCopyRepositories(ctx, pool, byTable, privateProjects)
	if err != nil {
		return err
	}
	private, renames := map[string]bool{}, copyVersionMaps{}
	if renames.repos, err = nameCopyRepositories(seed, repos, public, documented); err != nil {
		return err
	}
	for _, repo := range renames.repos {
		private[repo.old] = true
	}
	ids := &copyPrivateIDs{seed: seed, taken: map[string]bool{}}
	for _, key := range privateProjects {
		image, err := ids.projectKeyImage(key)
		if err != nil {
			return err
		}
		renames.keys = append(renames.keys, copyRename{old: key, new: image})
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows := &copyPathRows{}
	in, err := rows.read(ctx, tx, types, privateProjects, private)
	if err != nil {
		return fmt.Errorf("read the file paths: %w", err)
	}
	in.names = renames.names
	plan, err := planCopyPaths(in)
	if err != nil {
		return err
	}
	if err := rows.write(ctx, tx, plan, in, privateProjects); err != nil {
		return fmt.Errorf("replace the private file paths: %w", err)
	}
	return checkpoint.commitStage(ctx, tx, stage, nil)
}

func (r *copyPathRows) read(ctx context.Context, tx pgx.Tx, types map[string]map[string]colTypeInfo, privateProjects []string, privateRepos map[string]bool) (copyPathInput, error) {
	in := copyPathInput{owners: map[string]copyPathOwners{}}
	type pullKey struct {
		repo   string
		number int64
	}
	linked := map[pullKey]bool{}
	rows, err := tx.Query(ctx, `select t.repo, t.number from (select repo, number from delivery_pull_requests union select repo, number from pull_request_heads) t
		where `+copyRules["pull_request_texts"].PrivateScrubWhere, privateProjects)
	if err != nil {
		return in, err
	}
	var key pullKey
	if _, err := pgx.ForEachRow(rows, []any{&key.repo, &key.number}, func() error {
		linked[pullKey{strings.ToLower(key.repo), key.number}] = true
		return nil
	}); err != nil {
		return in, err
	}
	privateRepo := func(repo string) bool { return privateRepos[strings.ToLower(repo)] }
	privatePull := func(repo string, number int64) bool {
		return privateRepo(repo) || linked[pullKey{strings.ToLower(repo), number}]
	}
	hold := func(table, owner, path string, private bool) {
		in.held = append(in.held, copyPathHeld{path: path, table: table, owner: owner, private: private})
	}

	rows, err = tx.Query(ctx, `select repo, number, head_sha, files from pull_request_window_files order by repo, number`)
	if err != nil {
		return in, err
	}
	r.pulls, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*copyPathPull, error) {
		pull := &copyPathPull{}
		err := row.Scan(&pull.repo, &pull.number, &pull.head, &pull.files)
		return pull, err
	})
	if err != nil {
		return in, err
	}
	byNumber := map[pullKey]*copyPathPull{}
	for _, pull := range r.pulls {
		byNumber[pullKey{pull.repo, pull.number}] = pull
		for _, path := range pull.files {
			hold("pull_request_window_files", pull.repo, path, privatePull(pull.repo, pull.number))
		}
	}

	rows, err = tx.Query(ctx, `select repo, content from merge_window_code_owners`)
	if err != nil {
		return in, err
	}
	var repo, value string
	if _, err := pgx.ForEachRow(rows, []any{&repo, &value}, func() error {
		in.owners[repo] = copyPathOwners{content: value, private: privateRepo(repo)}
		return nil
	}); err != nil {
		return in, err
	}

	var id int64
	err = tx.QueryRow(ctx, `select id, jsonb_typeof(files) from architecture_snapshots
		where jsonb_typeof(files) <> 'object' and files not in ('[]', 'null') order by id limit 1`).Scan(&id, &value)
	if err == nil {
		return in, fmt.Errorf("architecture_snapshots.files of row %d holds a JSON %s, and the path rule knows an object of files by their paths alone", id, value)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return in, err
	}
	rows, err = tx.Query(ctx, `select t.project_key, k, t.project_key = any($1::text[])
		from architecture_snapshots t cross join lateral jsonb_object_keys(case jsonb_typeof(t.files) when 'object' then t.files else '{}' end) k group by 1, 2`, privateProjects)
	if err != nil {
		return in, err
	}
	var private bool
	if _, err := pgx.ForEachRow(rows, []any{&repo, &value, &private}, func() error {
		hold("architecture_snapshots", repo, value, private)
		return nil
	}); err != nil {
		return in, err
	}

	rows, err = tx.Query(ctx, `select id, repo, workflows from ci_check_maps order by id`)
	if err != nil {
		return in, err
	}
	var raw []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &repo, &raw}, func() error {
		workflows := copyPathWorkflows{id: id}
		if err := json.Unmarshal(raw, &workflows.paths); err != nil {
			return err
		}
		for _, path := range workflows.paths {
			hold("ci_check_maps", repo, path, privateRepo(repo))
		}
		r.workflows = append(r.workflows, workflows)
		return nil
	}); err != nil {
		return in, err
	}

	rows, err = tx.Query(ctx, `select deploy_repo, deploy_workflow_path, pr_checks_workflow_path from delivery_settings`)
	if err != nil {
		return in, err
	}
	if _, err := pgx.ForEachRow(rows, []any{&repo, &r.deploy, &r.checks}, func() error {
		for _, setting := range []string{r.deploy, r.checks} {
			if setting != "" {
				hold("delivery_settings", repo, copyWorkflowFile(setting), privateRepo(repo))
			}
		}
		return nil
	}); err != nil {
		return in, err
	}

	rows, err = tx.Query(ctx, `select repo, head_sha, title from merge_window_verdicts order by repo, head_sha`)
	if err != nil {
		return in, err
	}
	var title copyPathTitle
	if _, err := pgx.ForEachRow(rows, []any{&repo, &title.head, &title.title}, func() error {
		var ok bool
		if title.label, ok = readCopyTitleLabel(repo, title.head, title.title, r.pulls); !ok {
			return nil
		}
		if title.label.pull == nil {
			clipped := len(title.title) > copyTitleBytes-utf8.UTFMax
			hold("merge_window_verdicts", repo, title.label.path, clipped || privatePull(repo, title.label.number))
		}
		r.titles = append(r.titles, title)
		return nil
	}); err != nil {
		return in, err
	}

	if _, held := types["merge_window_passes"]["missing_facts"]; !held {
		return in, nil
	}
	rows, err = tx.Query(ctx, `select repo, missing_facts from merge_window_passes where missing_facts is not null order by repo`)
	if err != nil {
		return in, err
	}
	_, err = pgx.ForEachRow(rows, []any{&repo, &raw}, func() error {
		missing := copyPathMissing{repo: repo, labels: map[string]copyPathLabel{}}
		if err := json.Unmarshal(raw, &missing.facts); err != nil {
			return err
		}
		for fact := range missing.facts.Since {
			l, ok := readCopyPathLabel(repo, fact)
			if !ok {
				continue
			}
			if pull := byNumber[pullKey{repo, l.number}]; pull != nil && slices.Contains(pull.files, l.path) {
				l.pull = pull
			}
			hold("merge_window_passes", repo, l.path, privatePull(repo, l.number))
			missing.labels[fact] = l
		}
		r.missing = append(r.missing, missing)
		return nil
	})
	return in, err
}

func (r *copyPathRows) write(ctx context.Context, tx pgx.Tx, plan *copyPathPlan, in copyPathInput, privateProjects []string) error {
	batch := &pgx.Batch{}
	for _, pull := range r.pulls {
		if files := plan.files(pull); !slices.Equal(files, pull.files) {
			batch.Queue(`update pull_request_window_files set files = $3 where repo = $1 and number = $2`, pull.repo, pull.number, files)
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(in.owners)) {
		if plan.content[repo] != in.owners[repo].content {
			batch.Queue(`update merge_window_code_owners set content = $2 where repo = $1`, repo, plan.content[repo])
		}
	}
	snapshots := map[string]string{}
	for _, held := range in.held {
		if image, ok := plan.paths[held.path]; ok && held.table == "architecture_snapshots" {
			snapshots[held.path] = image
		}
	}
	paths := slices.Sorted(maps.Keys(snapshots))
	images := make([]string, len(paths))
	for i, path := range paths {
		images[i] = snapshots[path]
	}
	batch.Queue(`update architecture_snapshots t set files = (select jsonb_object_agg(coalesce(m.image, f.key), f.value)
			from jsonb_each(t.files) f left join unnest($2::text[], $3::text[]) m (path, image) on m.path = f.key)
		where t.project_key = any($1::text[]) and t.files ?| $2::text[]`, privateProjects, paths, images)
	for _, workflows := range r.workflows {
		mapped := make(map[string]string, len(workflows.paths))
		for check, path := range workflows.paths {
			mapped[check] = plan.path(path)
		}
		if !maps.Equal(mapped, workflows.paths) {
			batch.Queue(`update ci_check_maps set workflows = $2 where id = $1`, workflows.id, mapped)
		}
	}
	if deploy, checks := plan.workflowSetting(r.deploy), plan.workflowSetting(r.checks); deploy != r.deploy || checks != r.checks {
		batch.Queue(`update delivery_settings set deploy_workflow_path = $1, pr_checks_workflow_path = $2`, deploy, checks)
	}
	for _, title := range r.titles {
		if named, _ := text.HeadBytes(plan.label(title.label), copyTitleBytes); named != title.title {
			batch.Queue(`update merge_window_verdicts set title = $3 where repo = $1 and head_sha = $2`, title.label.repo, title.head, named)
		}
	}
	for _, missing := range r.missing {
		since := make(map[string]time.Time, len(missing.facts.Since))
		for fact, at := range missing.facts.Since {
			if l, ok := missing.labels[fact]; ok {
				fact = plan.label(l)
			}
			if held, ok := since[fact]; !ok || at.Before(held) {
				since[fact] = at
			}
		}
		batch.Queue(`update merge_window_passes set missing_facts = $2 where repo = $1`, missing.repo, copyMissingFacts{JudgedAt: missing.facts.JudgedAt, Since: since})
	}
	return sendCopyBatch(ctx, tx, batch)
}

func privateCodeOwnerLines(ctx context.Context, pool *store.Pool) ([]int64, error) {
	var lines []int64
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from (
		select regexp_count(content, '[^\n]+')::bigint as n from merge_window_code_owners where repo like 'private-%/repo-%') f`).Scan(&lines); err != nil {
		return nil, fmt.Errorf("count the lines of the private repositories' code owners files: %w", err)
	}
	return lines, nil
}

func keepCopyOwners(ctx context.Context, tx pgx.Tx, names func(string) string) error {
	rows, err := tx.Query(ctx, `select c.repo, c.content, array(select distinct p from pull_request_window_files f cross join lateral unnest(f.files) p where f.repo = c.repo)
		from merge_window_code_owners c order by c.repo`)
	if err != nil {
		return fmt.Errorf("read the code owners: %w", err)
	}
	var repo, content string
	var files []string
	_, err = pgx.ForEachRow(rows, []any{&repo, &content, &files}, func() error {
		renamed := names(content)
		before, after := mergewindow.ParseCodeOwners(content), mergewindow.ParseCodeOwners(renamed)
		for _, path := range files {
			image := names(path)
			if (renamed != content || image != path) && !sameCopyOwners(before.Owners(path), after.Owners(image), names) {
				return copyPathRefusal("merge_window_code_owners", repo)
			}
		}
		return nil
	})
	return err
}
