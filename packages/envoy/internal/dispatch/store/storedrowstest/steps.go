package storedrowstest

// Step is a change of the stored rows, after which each reader's next read follows World.
type Step struct {
	Name string
	// Repo is the one repository whose rows change readers, or empty for each.
	Repo      string
	Statement string
	Args      []any
	// Visibility is what HUSH becomes, in place of a statement.
	Visibility string
	World      *World
	Public     bool
}

const (
	unlinkFiles = `delete from issue_external_links where issue_key = 'HUSH-2' and url = $1 || '/files'`
	linkFiles   = `insert into issue_external_links (issue_key, url, kind) values ('HUSH-2', $1 || '/files', 'url')`
	renameLinks = `update issue_external_links set url = replace(url, $1, $2) where strpos(url, $1) > 0`
	placeIssue  = `update issues set repo = nullif($1, '') where key = 'OPEN-5'`

	// claimIssue names an issue, or none, in the title of a pull request, and stores the attribution that follows.
	claimIssue = `
		with named as (
			update delivery_pull_requests set issue_key = nullif($2, ''), attribution_title_keys = array_remove(array[nullif($2, '')], null),
				attribution_title_only_keys = array_remove(array[nullif($2, '')], null)
			where number = $1
		)
		update pull_request_heads set issue_key = nullif($2, ''), attribution_source = case when $2 = '' then 'none' else 'title_body' end where number = $1`
)

// Claim is the statement and its arguments that let the unclaimed pull request of the shared repository name issue.
func (w *World) Claim(issue string) (string, []any, *World) {
	moved := w.Of(SharedRepo, Unclaimed)
	kind := map[string]Kind{"": Unclaimed, Open + "-2": ClaimsOpen, Hidden + "-2": ClaimsHidden}[issue]
	changed := w.As(map[int]Kind{moved.Number: kind}, nil)
	changed.Subject(moved.Number).Issue = issue
	return claimIssue, []any{moved.Number, issue}, changed
}

// Changes are series of steps, each of which begins at the world that Seed stored and ends there: a link is removed and
// added again, an attribution moves, and HUSH turns public and private again.
func (w *World) Changes() [][]Step {
	changes := [][]Step{{
		{Name: "HUSH turns public", Visibility: "public", World: w, Public: true},
		{Name: "HUSH turns private again", Visibility: "private", World: w},
	}}
	if w.holds(OldName) {
		changes = append(changes, []Step{
			{
				Name: "HUSH links no pull request under the old name", Repo: OldName, Statement: renameLinks, Args: []any{OldName, "acme/other-name"},
				World: w.As(nil, map[string]Standing{OldName: Free}),
			},
			{Name: "HUSH links one under the old name again", Repo: OldName, Statement: renameLinks, Args: []any{"acme/other-name", OldName}, World: w},
		})
	}
	if !w.holds(SharedRepo) {
		return changes
	}
	linked := w.Of(SharedRepo, ClaimsOpenLinkedByHidden)
	claim := func(name, issue string) Step {
		statement, args, world := w.Claim(issue)
		return Step{Name: name, Repo: SharedRepo, Statement: statement, Args: args, World: world}
	}
	return append(changes,
		[]Step{
			{
				Name: "HUSH links the pull request no longer", Repo: SharedRepo, Statement: unlinkFiles, Args: []any{linked.URL},
				World: w.As(map[int]Kind{linked.Number: ClaimsOpen}, nil),
			},
			{Name: "HUSH links the pull request again", Repo: SharedRepo, Statement: linkFiles, Args: []any{linked.URL}, World: w},
		},
		[]Step{
			{
				Name: "no issue of OPEN is in the repository", Repo: openedByIssue, Statement: placeIssue, Args: []any{""},
				World: w.As(nil, map[string]Standing{openedByIssue: Closed}),
			},
			{Name: "an issue of OPEN is in the repository again", Repo: openedByIssue, Statement: placeIssue, Args: []any{openedByIssue}, World: w},
		},
		[]Step{
			claim("the pull request goes to HUSH", Hidden+"-2"),
			claim("the pull request goes to OPEN", Open+"-2"),
			claim("the pull request goes to nobody", ""),
		},
	)
}
