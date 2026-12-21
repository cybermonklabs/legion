package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The migration that writes an issue's pull requests into its row: the lines trigger, the lines
// pass's record, and the queue triggers on pull_request_heads and issue_external_links.
const searchItemsIssuePullRequestsVersion = 20261221015855

// searchItemsPullRequestURL is the URL GitHub gives pull request number of repo.
func searchItemsPullRequestURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

// seedSearchItemsHead stores the head row of pull request repo#number titled title, attributed to
// issue, or to none where issue is "", with the URL GitHub gives it.
func seedSearchItemsHead(t *testing.T, store *Store, repo string, number int, title, issue string) {
	t.Helper()
	seedSearchItemsExec(t, store, fmt.Sprintf("the head of %s#%d", repo, number), `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url)
		values ($1, $2, $3, 'open', nullif($4, ''), $5, $6)`,
		repo, number, fmt.Sprintf("%040d", number), issue, title, searchItemsPullRequestURL(repo, number))
}

// seedSearchItemsLink stores url as an external link of issue, of the kind a person's link takes.
func seedSearchItemsLink(t *testing.T, store *Store, issue, url string) {
	t.Helper()
	seedSearchItemsExec(t, store, "the link "+url, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, url)
}

// searchItemsIssueText is the text of issue's row of search_items.
func searchItemsIssueText(t *testing.T, store *Store, issue string) string {
	t.Helper()
	var text string
	if err := store.Pool.QueryRow(context.Background(),
		`select text from search_items where kind = 'issue' and id = $1`, issue).Scan(&text); err != nil {
		t.Fatalf("read %s's row: %v", issue, err)
	}
	return text
}

// An issue's row holds the pull requests linked to it, by its attribution
// (pull_request_heads.issue_key) and by an external link to the pull request's own URL, after the
// line of its key and title and before its spec: each repository on a line of its own, in the
// order of the repository, and under it a line `#<number>` and the title's words for each of its
// pull requests, newest first; and its vector holds those lines' words, so a search of a pull
// request's title or of its repository and number finds the issue. The newest pull request, #12,
// writes all its words; #7 writes only the ones no earlier line wrote, so `the` is written once.
// Every row is the one the design's expression gives (searchtest.ExpectedItemsQuery).
//
// Negative control: the issue source of the build before, its key, title and spec alone, fails the
// text and the vector; seen failing so at 8a97005a.
func TestAnIssueRowHoldsTheNumberAndTitleOfEachLinkedPullRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	seedSearchItemsHead(t, store, "example/orrery", 7, "feat(sextant): the sextant reads the sky at dusk", f.issue)
	seedSearchItemsHead(t, store, "example/astrolabe", 12, "fix: the astrolabe keeps its zero", "")
	seedSearchItemsLink(t, store, f.issue, searchItemsPullRequestURL("example/astrolabe", 12))
	drainSearchItems(t, store)

	want := "SRCH-1 Search table\n" +
		"example/astrolabe\n#12 fix the astrolabe keeps its zero\n" +
		"example/orrery\n#7 feat sextant reads sky at dusk\n" +
		"## Summary\n"
	if text := searchItemsIssueText(t, store, f.issue); !strings.HasPrefix(text, want) {
		t.Errorf("the issue's text = %q, want it to begin %q", text, want)
	}
	var byAttribution, byLink, byNumber bool
	if err := store.Pool.QueryRow(ctx, `
		select search @@ to_tsquery('english', 'sextant & dusk'), search @@ to_tsquery('english', 'astrolabe & zero'),
		       search @@ plainto_tsquery('english', 'example/astrolabe 12')
		  from search_items where kind = 'issue' and id = $1`, f.issue).Scan(&byAttribution, &byLink, &byNumber); err != nil {
		t.Fatalf("read the issue's vector: %v", err)
	}
	if !byAttribution || !byLink || !byNumber {
		t.Errorf("the issue's vector matches the attributed title %v, the linked title %v, the linked repository and number %v; want all three",
			byAttribution, byLink, byNumber)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// A pull request an issue holds by its attribution and by two links is written once: the link set
// is keyed by the repository, compared without case, and the number, so a link that spells the
// repository in other capitals, as a person may type it, adds no second line. The repository is
// spelled as the pull request's head row spells it.
//
// Negative control: the base's source writes no line; a link set with no key by repository and
// number writes the pull request three times.
func TestALinkedPullRequestIsOneLineHoweverOftenItIsLinked(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Keep the sextant calibrated")
	seedSearchItemsHead(t, store, "Example/Orrery", 7, "feat(sextant): the sextant reads the sky at dusk", issue)
	seedSearchItemsLink(t, store, issue, "https://github.com/example/orrery/pull/7")
	seedSearchItemsLink(t, store, issue, "HTTPS://GitHub.com/EXAMPLE/ORRERY/pull/7")
	drainSearchItems(t, store)

	text := searchItemsIssueText(t, store, issue)
	want := "SRCH-2 Keep the sextant calibrated\nExample/Orrery\n#7 feat sextant the reads sky at dusk\n"
	if !strings.HasPrefix(text, want) || strings.Count(text, "#7") != 1 || strings.Count(text, "Example/Orrery") != 1 {
		t.Errorf("the issue's text = %q, want it to begin %q and to name #7 and its repository once", text, want)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// A pull request attributed to one issue and linked from another is a line of both rows: the
// attribution names one issue, and the link says the other was about it too.
//
// Negative control: the base's source writes neither line; a link set of the attribution alone
// leaves the linking issue's row without it.
func TestAPullRequestLinkedFromTwoIssuesIsALineOfBoth(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	attributed := seedSearchItemsIssue(t, store, 2, "Keep the sextant calibrated")
	linking := seedSearchItemsIssue(t, store, 3, "Read the sky at dusk")
	seedSearchItemsHead(t, store, "example/orrery", 7, "feat(sextant): the sextant reads the sky at dusk", attributed)
	seedSearchItemsLink(t, store, linking, searchItemsPullRequestURL("example/orrery", 7))
	drainSearchItems(t, store)

	for issue, title := range map[string]string{attributed: "Keep the sextant calibrated", linking: "Read the sky at dusk"} {
		want := issue + " " + title + "\nexample/orrery\n#7 feat sextant the reads sky at dusk\n"
		if text := searchItemsIssueText(t, store, issue); !strings.HasPrefix(text, want) {
			t.Errorf("%s's text = %q, want it to begin %q", issue, text, want)
		}
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// A link to a pull request no head row holds, one Dispatch has had no event of, adds its
// repository and `#<number>` alone, `example/kite` and `#99`; a link to anything but a pull request's own
// URL adds nothing: an issue of the repository, a pull request's files, a number with a leading
// zero, and another host.
//
// Negative control: the base's source writes no line; a source that takes every link with
// `/pull/` in it writes the files and the other host as pull requests.
func TestALinkToAPullRequestWithNoHeadAddsItsNumberAlone(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Keep the kite aloft")
	for _, url := range []string{
		searchItemsPullRequestURL("example/kite", 99),
		"https://github.com/example/kite/issues/5",
		"https://github.com/example/kite/pull/98/files",
		"https://github.com/example/kite/pull/097",
		"https://example.com/example/kite/pull/96",
	} {
		seedSearchItemsLink(t, store, issue, url)
	}
	drainSearchItems(t, store)

	text := searchItemsIssueText(t, store, issue)
	if want := "SRCH-2 Keep the kite aloft\nexample/kite\n#99\n"; !strings.HasPrefix(text, want) || strings.Count(text, "#") != 1 {
		t.Errorf("the issue's text = %q, want it to begin %q and to name no other number", text, want)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// The lines write each repository once, in the order of the repository, and under it each of its
// pull requests newest first; a title's word is written by the newest pull request of the issue
// that holds it, compared without case and across the issue's repositories, and by no older one, so
// `the`, `sextant`, `sky` and `fix` are written once each, and `The` and `Sky` keep the case they
// were first written in. Every number is written, a pull request whose words newer ones all wrote
// among them.
//
// Negative control: at cc7ab7fe, whose lines write `<repo>#<number> <title>` whole, the text holds
// each title in full; a form that dedupes words within a title alone writes `fix` and `the` again.
func TestTheLinesWriteEachRepositoryOnceAndEachWordOnce(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Keep the sextant calibrated")
	seedSearchItemsHead(t, store, "example/orrery", 7, "feat(sextant): the sextant reads the sky", issue)
	seedSearchItemsHead(t, store, "example/orrery", 9, "fix(sextant): The Sky at dusk", issue)
	seedSearchItemsHead(t, store, "example/astrolabe", 3, "fix: keep the zero", issue)
	seedSearchItemsHead(t, store, "example/astrolabe", 4, "fix: the sky", issue)
	drainSearchItems(t, store)

	want := "SRCH-2 Keep the sextant calibrated\n" +
		"example/astrolabe\n#4\n#3 keep zero\n" +
		"example/orrery\n#9 fix sextant The Sky at dusk\n#7 feat reads\n"
	if text := searchItemsIssueText(t, store, issue); !strings.HasPrefix(text, want) {
		t.Errorf("the issue's text = %q, want it to begin %q", text, want)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// A word of a title is a token of Postgres's default parser: a hyphenated word (`re-rank`) is
// written as its parts and not whole, and an issue key with its number (`INFRA-1588`), which the
// parser reads as the word `INFRA` and the number `-1588`, writes `INFRA` once an issue and each
// number once. The parser reads an underscore run's underscores as spaces, so the run is the words
// `seg` and `end`.
//
// Negative control: a form that keeps a hyphenated word whole writes `re-rank`.
func TestAHyphenatedTitleWordIsWrittenAsItsParts(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Keep the sextant calibrated")
	seedSearchItemsHead(t, store, "example/orrery", 7, "fix(sextant): the zero (INFRA-1588)", issue)
	seedSearchItemsHead(t, store, "example/orrery", 9, "feat(sextant): re-rank at dusk (INFRA-1600) "+strings.Repeat("seg_", 16)+"end", issue)
	drainSearchItems(t, store)

	text := searchItemsIssueText(t, store, issue)
	want := "SRCH-2 Keep the sextant calibrated\nexample/orrery\n#9 feat sextant re rank at dusk INFRA -1600 seg end\n#7 fix the zero -1588\n"
	if !strings.HasPrefix(text, want) || strings.Count(text, "INFRA") != 1 {
		t.Errorf("the issue's text = %q, want it to begin %q and to write INFRA once", text, want)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// An issue no pull request is linked to keeps the row the build before this one wrote, its text
// and its vector byte for byte: its key, its title and its spec, and the issue's own vector. So the
// words refresh leaves its row unwritten, since the upsert skips a row that is not distinct, and of
// rows written in the build before's form, once the lines have begun, it rewrites the linked
// issue's alone, leaving the others' tuples where they were.
//
// Negative control: the base's source writes the linked issue's row in the build before's form,
// failing its check and the refresh's count; a source that writes the newline after the lines
// whether or not there are any fails the unlinked issues' text against the build before's and the
// expectation.
func TestAnIssueWithNoLinkedPullRequestKeepsTheRowOfTheBuildBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	unlinked := seedSearchItemsIssue(t, store, 3, "Keep the sextant calibrated")
	linked := seedSearchItemsIssue(t, store, 2, "Keep the kite aloft")
	seedSearchItemsHead(t, store, "example/kite", 99, "fix: the kite holds its string", linked)
	drainSearchItems(t, store)

	// The build before's row of an issue (20261201082431's source): its key, title and spec, and the
	// issue's own vector.
	const buildBefore = `
		select s.id, s.text = search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		                      search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       s.search = coalesce(i.search, ''::tsvector), s.ctid::text
		  from search_items s join issues i on i.key = s.id
		 where s.kind = 'issue'`
	readRows := func() map[string][3]string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, buildBefore)
		if err != nil {
			t.Fatalf("compare the issues' rows with the build before's: %v", err)
		}
		defer rows.Close()
		read := map[string][3]string{}
		for rows.Next() {
			var id, tuple string
			var text, search bool
			if err := rows.Scan(&id, &text, &search, &tuple); err != nil {
				t.Fatalf("read a comparison: %v", err)
			}
			read[id] = [3]string{fmt.Sprint(text), fmt.Sprint(search), tuple}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the comparisons: %v", err)
		}
		return read
	}
	was := readRows()
	for issue, want := range map[string]bool{f.issue: true, unlinked: true, linked: false} {
		if got := was[issue]; got[0] != fmt.Sprint(want) || got[1] != fmt.Sprint(want) {
			t.Errorf("%s's row equals the build before's in its text %s and its vector %s; want %v for both", issue, got[0], got[1], want)
		}
	}

	seedSearchItemsExec(t, store, "the linked issue's row in the form the build before wrote", `
		update search_items s
		   set text = search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		              search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       search = coalesce(i.search, ''::tsvector)
		  from issues i
		 where s.kind = 'issue' and s.id = i.key and i.key = $1`, linked)
	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	written, err := store.RefreshSearchItemsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if written != 1 {
		t.Errorf("the refresh wrote %d rows, want 1: the linked issue's alone", written)
	}
	is := readRows()
	for _, issue := range []string{f.issue, unlinked} {
		if is[issue][2] != was[issue][2] {
			t.Errorf("%s's row moved from %s to %s in the refresh, want it left where it was", issue, was[issue][2], is[issue][2])
		}
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// searchItemsQueuedIssues is each issue search_items_queue holds a row of, once, in key order.
func searchItemsQueuedIssues(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(),
		`select distinct item_id from search_items_queue where kind = 'issue' order by item_id`)
	if err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatalf("read a queue row: %v", err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	return issues
}

// Each write that changes a linked pull request's line queues, inside the writer's transaction,
// the issues whose rows hold it, and the worker then writes those rows: a head attributed to
// another issue queues the issue it leaves, the issue it joins and each issue that links it; a
// title change queues each issue that holds the pull request, a link that spells the repository in
// other capitals among them; a new head attributed to an issue, and a head deleted, queue that
// issue; and an external link added, moved or removed queues its issue, before and after. A write
// of anything else on a head - its state, its head commit and the time of its read, or an upsert
// that names the title and the state, as every writer of a head names each column, and changes the
// state alone - queues nothing, nor does a head no issue holds, nor a link's change of kind.
//
// Negative control: the base has no trigger on either table, and every row that wants an issue
// queued fails; an update trigger on pull_request_heads that fires on every update fails the
// state's row and the upsert's.
func TestALinkedPullRequestsWritesQueueItsIssues(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	attributed := seedSearchItemsIssue(t, store, 2, "Keep the kite aloft")
	linking := seedSearchItemsIssue(t, store, 3, "Watch the kite")
	other := seedSearchItemsIssue(t, store, 4, "Fly the second kite")
	seedSearchItemsHead(t, store, "example/kite", 99, "fix: the kite holds its string", attributed)
	seedSearchItemsLink(t, store, linking, "https://github.com/Example/Kite/pull/99")
	drainSearchItems(t, store)

	added := searchItemsPullRequestURL("example/kite", 101)
	for _, row := range []struct {
		name, statement string
		args            []any
		queued          []string
	}{
		{"the head's state, head commit and read time", `
			update pull_request_heads set state = 'merged', head_sha = $1, checked_at = now()
			 where repo = 'example/kite' and number = 99`, []any{fmt.Sprintf("%040d", 1)}, nil},
		{"an upsert that names the title and the state and changes the state alone", `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url)
			values ('example/kite', 99, $1, 'closed', $2, 'fix: the kite holds its string', 'https://github.com/example/kite/pull/99')
			on conflict (repo, number) do update
			   set head_sha = excluded.head_sha, state = excluded.state, issue_key = excluded.issue_key, title = excluded.title`,
			[]any{fmt.Sprintf("%040d", 1), attributed}, nil},
		{"the head attributed to another issue",
			`update pull_request_heads set issue_key = $1 where repo = 'example/kite' and number = 99`,
			[]any{other}, []string{attributed, linking, other}},
		{"the linked pull request's title changed",
			`update pull_request_heads set title = 'fix: the kite holds its string in a gale' where repo = 'example/kite' and number = 99`,
			nil, []string{linking, other}},
		{"a new head attributed to an issue", `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, title)
			values ('example/kite', 100, $1, 'open', $2, 'feat: a second string')`,
			[]any{fmt.Sprintf("%040d", 100), attributed}, []string{attributed}},
		{"the head deleted", `delete from pull_request_heads where repo = 'example/kite' and number = 100`,
			nil, []string{attributed}},
		{"a head no issue holds", `
			insert into pull_request_heads (repo, number, head_sha, state, title)
			values ('example/kite', 101, $1, 'open', 'feat: a tail for the kite')`,
			[]any{fmt.Sprintf("%040d", 101)}, nil},
		{"an external link added", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			[]any{attributed, added}, []string{attributed}},
		{"the external link moved to another issue", `update issue_external_links set issue_key = $1 where url = $2`,
			[]any{other, added}, []string{attributed, other}},
		{"the external link's kind changed", `update issue_external_links set kind = 'github_pr' where url = $1`,
			[]any{added}, nil},
		{"the external link removed", `delete from issue_external_links where url = $1`,
			[]any{added}, []string{other}},
	} {
		seedSearchItemsExec(t, store, "an empty queue", `delete from search_items_queue`)
		seedSearchItemsExec(t, store, row.name, row.statement, row.args...)
		want := slices.Sorted(slices.Values(row.queued))
		if got := searchItemsQueuedIssues(t, store); !slices.Equal(got, want) {
			t.Errorf("%s queued the issues %v, want %v", row.name, got, want)
		}
		drainSearchItems(t, store)
		requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
	}
}
