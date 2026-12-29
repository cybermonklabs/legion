package verification

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseRepoEntriesReadsEachRepositoryAndItsProject(t *testing.T) {
	t.Parallel()
	entries, err := ParseRepoEntries(" Acme/Widgets =WIDG, acme/Tools=TOOLS7 ", []string{"acme/tools", "ACME/widgets"})
	require.NoError(t, err)
	require.Equal(t, RepoEntries{{Repo: "acme/widgets", Project: "WIDG"}, {Repo: "acme/tools", Project: "TOOLS7"}}, entries)

	project, ok := entries.Project("ACME/Widgets")
	require.True(t, ok)
	require.Equal(t, "WIDG", project)
	project, ok = entries.Project("acme/other")
	require.False(t, ok)
	require.Empty(t, project)
}

func TestParseRepoEntriesRefusesARepositoryOutsideTheWindow(t *testing.T) {
	t.Parallel()
	entries, err := ParseRepoEntries("acme/widgets=WIDG,Acme/Other=OTHER", []string{"acme/widgets"})
	require.EqualError(t, err, `entry "Acme/Other=OTHER": repository "acme/other" is not in DISPATCH_MERGE_WINDOW_REPOS`)
	require.Empty(t, entries)
}

func TestParseRepoEntriesRefusesAnEntryWithNoProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, entry string }{
		{"no separator", "acme/widgets"},
		{"empty project", "acme/widgets="},
		{"lowercase project", "acme/widgets=widg"},
		{"project too short", "acme/widgets=W"},
		{"project not a key", "acme/widgets=WIDG-1"},
		{"extra separator", "acme/widgets=WIDG=OTHER"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			entries, err := ParseRepoEntries(row.entry, []string{"acme/widgets"})
			require.ErrorContains(t, err, `entry "`+row.entry+`"`)
			require.Empty(t, entries)
		})
	}
}

func TestParseRepoEntriesRefusesAnInvalidRepositoryName(t *testing.T) {
	t.Parallel()
	entries, err := ParseRepoEntries("Acme/-widgets=WIDG", []string{"acme/-widgets"})
	require.ErrorContains(t, err, `entry "Acme/-widgets=WIDG": repository "acme/-widgets"`)
	require.Empty(t, entries)
}

func TestParseRepoEntriesKeepsTheFirstEntryOfARepositoryNamedTwice(t *testing.T) {
	t.Parallel()
	entries, err := ParseRepoEntries("acme/widgets=FIRST,Acme/Widgets=SECOND", []string{"acme/widgets"})
	require.NoError(t, err)
	require.Equal(t, RepoEntries{{Repo: "acme/widgets", Project: "FIRST"}}, entries)
}

func TestParseRepoEntriesRefusesAnEmptyEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"leading", ",acme/widgets=WIDG"},
		{"middle", "acme/widgets=WIDG, ,acme/tools=TOOLS"},
		{"trailing", "acme/widgets=WIDG,"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			entries, err := ParseRepoEntries(row.value, []string{"acme/widgets", "acme/tools"})
			require.EqualError(t, err, `entry "" must be owner/name=PROJECT`)
			require.Empty(t, entries)
		})
	}
}

func TestBlankVerificationReposIsOff(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", " \t "} {
		entries, err := ParseRepoEntries(value, nil)
		require.NoError(t, err)
		require.Empty(t, entries)
		project, ok := entries.Project("acme/widgets")
		require.False(t, ok)
		require.Empty(t, project)
	}
}

// A refused window repository list withholds the membership rule alone: CheckRepoEntries refuses
// every entry ParseRepoEntries refuses for its own form, and takes a repository no list names.
func TestCheckRepoEntriesRefusesEachMalformedEntryWithoutTheWindowList(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", " \t ", "acme/widgets=WIDG", "Acme/Other=OTHER,acme/widgets=WIDG,acme/widgets=SECOND"} {
		require.NoError(t, CheckRepoEntries(value), value)
	}
	for _, row := range []struct{ value, refusal string }{
		{"acme/widgets", `entry "acme/widgets" must be owner/name=PROJECT`},
		{"acme/widgets=WIDG,", `entry "" must be owner/name=PROJECT`},
		{"acme/widgets=widg", `entry "acme/widgets=widg": "widg" is not a Dispatch project key`},
		{"Acme/-widgets=WIDG", `entry "Acme/-widgets=WIDG": repository "acme/-widgets"`},
	} {
		err := CheckRepoEntries(row.value)
		require.ErrorContains(t, err, row.refusal, row.value)
	}
}
