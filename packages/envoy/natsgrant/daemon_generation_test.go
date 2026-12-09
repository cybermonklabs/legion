package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Generations that are consumernames.FreshName suffixes, 22 letters and digits, as a daemon's
// fresh names carry: the one the connection is named for, and another.
const (
	ownGeneration   = "RFuDfoOI3HLgXUdIZvZnZx"
	otherGeneration = "RFuDfoOI3HLgXUdIZvZsCP"
)

// connectedGrant is natsgrant.Daemon() held to projects for heldAccount, on a connection named
// connection.
func connectedGrant(t *testing.T, connection string, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), projects, heldAccount, connection)
	require.NoError(t, err, "WithinProjects(Daemon(), %v, %q, %q)", projects, heldAccount, connection)
	return grant
}

// addedEntries is each publish entry of grant that without, the same grant held on no connection,
// does not hold.
func addedEntries(grant, without natsgrant.Permissions) []string {
	return slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return slices.Contains(without.Publish, entry) })
}

// generationCalls are the calls a daemon makes on physical, a fresh name of a consumer on filter:
// its create on filter, its info, its pull and an acknowledgement.
func generationCalls(physical, filter string) []string {
	return []string{
		heldCreate + physical + "." + filter,
		heldInfo + physical,
		heldNext + physical,
		heldAck + physical + ".1.2.3.4.5.6",
	}
}

// kindOf is the kind of project's consumer name, its name after legion-go-<project>-.
func kindOf(project, name string) string {
	return strings.TrimPrefix(name, "legion-go-"+project+"-")
}

// A Legion daemon on fresh consumer names reaches each fresh name, <name>~<gen>, on a connection
// named for that generation, <name>/<gen>. Held to its projects, its grant names only the fixed
// names of DaemonConsumers' table, so the auth service passes the connection's name in and
// WithinProjects grants that one consumer's calls beside them: the create on its consumer's one
// filter, the info, the pull and the acknowledgements, and nothing of any other generation and no
// probe. One subtest for each consumer of the table, on its own filter. The control is the same
// grant on no connection, which admits none of the four.
func TestWithinProjectsGrantsTheConsumerOfTheConnectionsGeneration(t *testing.T) {
	without := heldGrant(t, "PRIV")
	for _, consumer := range daemonTable(t, "PRIV") {
		t.Run(kindOf("PRIV", consumer.Name), func(t *testing.T) {
			physical := consumer.Name + "~" + ownGeneration
			connection := natsgrant.DaemonGenerationConnection(physical)
			require.Equal(t, consumer.Name+"/"+ownGeneration, connection)
			held := connectedGrant(t, connection, "PRIV")
			for _, subject := range generationCalls(physical, consumer.Filter) {
				require.True(t, admits(held.Publish, subject), "the generation's connection is granted %s", subject)
				require.False(t, admits(without.Publish, subject), "the control, no connection, admits %s", subject)
			}
			for _, subject := range generationCalls(consumer.Name+"~"+otherGeneration, consumer.Filter) {
				require.False(t, admits(held.Publish, subject), "the generation's connection is granted another generation's %s", subject)
			}
			added := addedEntries(held, without)
			require.ElementsMatch(t, []string{
				heldCreate + physical + "." + consumer.Filter,
				heldInfo + physical,
				heldNext + physical,
				heldAck + physical + ".>",
			}, added, "the connection adds the generation's four calls and nothing else")
			require.Equal(t, without.Subscribe, held.Subscribe, "the connection changes no subscribe entry")
		})
	}
}

// The generation's create is granted on its consumer's one filter alone: a create of the fresh
// name with no filter in its subject is refused, as is one on another project's filter, on another
// consumer's filter and on a filter wider than its own. The control is a grant written with the
// unfiltered form, the fresh name and `>`, which admits each of those filters: the filtered entry
// is what refuses them.
func TestTheGenerationsCreateIsGrantedOnItsOwnFilterAlone(t *testing.T) {
	table := daemonTable(t, "PRIV")
	consumer := table[slices.IndexFunc(table, func(c natsgrant.DaemonConsumer) bool { return c.Name == "legion-go-PRIV-private-dispatch" })]
	physical := consumer.Name + "~" + ownGeneration
	create := heldCreate + physical
	held := connectedGrant(t, natsgrant.DaemonGenerationConnection(physical), "PRIV")
	require.True(t, admits(held.Publish, create+"."+consumer.Filter), "its own filter is granted")
	require.False(t, admits(held.Publish, create), "an unfiltered create of the generation is granted")
	for _, filter := range []string{
		"private.OTHER.notifications.dispatch.issue.>",
		"private.PRIV.>",
		"private.PRIV.notifications.legion.wake",
		"notifications.dispatch.issue.>",
	} {
		require.False(t, admits(held.Publish, create+"."+filter), "a create of the generation on %s is granted", filter)
		require.True(t, admits([]string{create + ".>"}, create+"."+filter), "the control, the unfiltered form, admits %s", filter)
	}
}

// A connection name that is no generation of a daemon consumer the scope holds adds nothing: one
// of a project the scope does not hold, an unknown kind, a generation that is no
// consumernames.FreshName suffix (a character no consumer name token takes, fewer or more than 22
// letters and digits), a fixed name alone, a fresh name, a probe's fixed and fresh names, the
// probe of a consumer that has none, and another family's connection names.
func TestAConnectionNamingNoGenerationOfTheScopeAddsNothing(t *testing.T) {
	without := heldGrant(t, "PRIV")
	for _, name := range []string{
		"", "legion-daemon PRIV",
		"legion-go-OTHER-github/" + ownGeneration,
		"legion-go-OTHER-dispatch-probe/" + ownGeneration,
		"legion-go-PRIV-other/" + ownGeneration,
		"legion-go-PRIV-github", "legion-go-PRIV-github/", "legion-go-PRIV-github~" + ownGeneration,
		"legion-go-PRIV-github/a.b", "legion-go-PRIV-github/a*", "legion-go-PRIV-github/a>", "legion-go-PRIV-github/a~b",
		"legion-go-PRIV-github/a/b", "legion-go-PRIV-github/a b", "legion-go-PRIV-github/" + strings.Repeat("a", 21),
		"legion-go-PRIV-github/" + strings.Repeat("a", 23), "legion-go-PRIV-github/RFuDfoOI3HLgXUdIZvZn.x",
		"legion-go-PRIV-github~x/" + ownGeneration, "legion-go-priv-github/" + ownGeneration,
		"legion-go-PRIV-dispatch-probe", "legion-go-PRIV-dispatch-probe/", "legion-go-PRIV-dispatch-probe~" + ownGeneration,
		"legion-go-PRIV-dispatch-probe/" + strings.Repeat("a", 21), "legion-go-PRIV-github-probe/" + ownGeneration,
		"legion-go-PRIV-wake-probe/" + ownGeneration, "/" + ownGeneration,
		"dispatch-intake/delivery-events/" + ownGeneration,
	} {
		require.Equal(t, without, connectedGrant(t, name, "PRIV"), "connection %q", name)
	}
}

// DaemonGenerationConnection names each fresh name's connection so that the grant reads that very
// name back from it: a grant held to the project, on that connection, grants the fresh name, for
// any project key and every consumer and probe of its table. A name of no daemon consumer's
// generation adds nothing.
func TestDaemonGenerationConnectionRoundTrips(t *testing.T) {
	for _, row := range []struct{ project, generation string }{
		{"PRIV", ownGeneration},
		{"ABCDEFGHIJ", "0000000000000000000000"},
		{"A0", strings.Repeat("Z", 22)},
	} {
		for _, consumer := range daemonTable(t, row.project) {
			physical := consumer.Name + "~" + row.generation
			name := natsgrant.DaemonGenerationConnection(physical)
			got := connectedGrant(t, name, row.project)
			require.True(t, admits(got.Publish, heldInfo+physical), "%s, named %s", physical, name)
			if consumer.Probe == "" {
				continue
			}
			probe := consumer.Probe + "~" + row.generation
			name = natsgrant.DaemonGenerationConnection(probe)
			got = connectedGrant(t, name, row.project)
			require.True(t, admits(got.Publish, heldCreate+probe+"."+consumer.Filter), "%s, named %s", probe, name)
		}
	}
	without := heldGrant(t, "PRIV")
	for _, name := range []string{"session/abc", "delivery-events/abc", "legion-go-PRIV-dispatch"} {
		require.Equal(t, without, connectedGrant(t, name, "PRIV"), name)
	}
}

// A fixed name, a consumer's or a probe's of the table, is no generation, so the connection
// DaemonGenerationConnection names for it is the name itself, never <name>/<name>: that form would
// read as a generation called <name> of a consumer <name>~<name> that no daemon makes. A
// connection carrying the fixed name gets the held grant alone, as the daemon's own connection
// does. The control is the doubled form <name>/<name>, which differs from the name for every one.
func TestTheConnectionOfAFixedNameIsTheNameItself(t *testing.T) {
	without := heldGrant(t, "PRIV")
	for _, consumer := range daemonTable(t, "PRIV") {
		for _, fixed := range []string{consumer.Name, consumer.Probe} {
			if fixed == "" {
				continue
			}
			name := natsgrant.DaemonGenerationConnection(fixed)
			require.Equal(t, fixed, name, "the connection of the fixed name %s", fixed)
			require.NotEqual(t, fixed+"/"+fixed, name, "control: the doubled form for %s", fixed)
			require.Equal(t, without, connectedGrant(t, name, "PRIV"), "a connection named for the fixed name %s gets the held grant alone", fixed)
		}
	}
}

// A Dispatch consumer's probe on fresh names is reached the same way: a connection named
// <probe>/<gen> gets exactly one call beside the held grant, the create of <probe>~<gen> on its
// consumer's filter, since the daemon reads the probe's answer to its create and makes no other
// call on it. It gets nothing of another generation's probe, another Dispatch consumer's probe or
// another project's, no create of its probe on another filter or on none, no info, pull or
// acknowledgement of it, and none of the consumer's own generation. One subtest for each Dispatch
// consumer of the table. The control is the same grant on no connection, which admits not even
// the create.
func TestAHeldProbeConnectionGetsItsOwnProbesCreateAlone(t *testing.T) {
	without := heldGrant(t, "PRIV")
	table, others := daemonTable(t, "PRIV"), daemonTable(t, "OTHER")
	for i, consumer := range table {
		if consumer.Probe == "" {
			continue
		}
		t.Run(kindOf("PRIV", consumer.Name), func(t *testing.T) {
			fresh := consumer.Probe + "~" + ownGeneration
			connection := natsgrant.DaemonGenerationConnection(fresh)
			require.Equal(t, consumer.Probe+"/"+ownGeneration, connection)
			held := connectedGrant(t, connection, "PRIV")
			create := heldCreate + fresh + "." + consumer.Filter
			require.True(t, admits(held.Publish, create), "the probe's connection is granted %s", create)
			require.False(t, admits(without.Publish, create), "the control, no connection, admits %s", create)
			require.Equal(t, []string{create}, addedEntries(held, without), "the connection adds the probe's create and nothing else")
			require.Equal(t, without.Subscribe, held.Subscribe, "the connection changes no subscribe entry")

			refused := []string{
				heldCreate + consumer.Probe + "~" + otherGeneration + "." + consumer.Filter,
				heldCreate + others[i].Probe + "~" + ownGeneration + "." + others[i].Filter,
				heldCreate + fresh,
				heldInfo + fresh,
				heldNext + fresh,
				heldAck + fresh + ".1.2.3.4.5.6",
			}
			refused = append(refused, generationCalls(consumer.Name+"~"+ownGeneration, consumer.Filter)...)
			for _, c := range table {
				if c.Filter != consumer.Filter {
					refused = append(refused, heldCreate+fresh+"."+c.Filter)
				}
				if c.Probe != "" && c.Probe != consumer.Probe {
					refused = append(refused, heldCreate+c.Probe+"~"+ownGeneration+"."+c.Filter)
				}
			}
			for _, subject := range refused {
				require.False(t, admits(held.Publish, subject), "the probe's connection is granted %s", subject)
			}
		})
	}
}

// A daemon names each generation's connection with its build after it, as it names its own
// connection (natsgrant.DaemonConnectionName): <name>/<gen> legion@<commit>, a whole commit id. The
// grant reads the name before that one token, so a consumer's or a probe's connection that
// DaemonConnectionName names with its build is granted exactly what the bare name is: a
// consumer's generation its four calls, a probe's generation its create. Any other text after the
// generation adds nothing: a second token, a token whose commit is short, long, upper-case or no
// hex, a token after no space or two, any other word, a trailing space and a tab. A revision that
// is no whole commit id, empty, 39 digits or upper-case, DaemonConnectionName writes as the bare
// name. One subtest for each consumer and probe of the table. The control is the same grant on no
// connection, which admits none of those calls.
func TestAGenerationConnectionThatNamesItsBuildIsGrantedItsGeneration(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	build := " legion@" + commit
	without := heldGrant(t, "PRIV")
	type generation struct {
		name  string
		calls []string
	}
	var generations []generation
	for _, consumer := range daemonTable(t, "PRIV") {
		generations = append(generations, generation{consumer.Name, generationCalls(consumer.Name+"~"+ownGeneration, consumer.Filter)})
		if consumer.Probe != "" {
			generations = append(generations, generation{consumer.Probe, []string{heldCreate + consumer.Probe + "~" + ownGeneration + "." + consumer.Filter}})
		}
	}
	for _, g := range generations {
		t.Run(kindOf("PRIV", g.name), func(t *testing.T) {
			fresh := g.name + "~" + ownGeneration
			bare := natsgrant.DaemonGenerationConnection(fresh)
			require.Equal(t, g.name+"/"+ownGeneration, bare)
			named := natsgrant.DaemonConnectionName(natsgrant.DaemonGenerationConnection(fresh), commit)
			held := connectedGrant(t, named, "PRIV")
			for _, subject := range g.calls {
				require.True(t, admits(held.Publish, subject), "the connection %q is granted %s", named, subject)
				require.False(t, admits(without.Publish, subject), "the control, no connection, admits %s", subject)
			}
			require.Len(t, addedEntries(held, without), len(g.calls), "the connection %q adds its generation's calls and nothing else", named)
			require.Equal(t, connectedGrant(t, bare, "PRIV"), held, "the connection %q is granted what the bare name %q is", named, bare)
			require.Equal(t, bare+build, named, "DaemonConnectionName(%q, %q)", bare, commit)

			for _, trailing := range []string{
				build + build, build + " legion@" + strings.Repeat("f", 40),
				" legion@" + commit[:39], " legion@" + commit[:7], " legion@" + commit + "8",
				" legion@" + strings.ToUpper(commit), " legion@" + commit[:39] + "g",
				"legion@" + commit, "  legion@" + commit, "\tlegion@" + commit,
				" legion@", " legion", " legion@main", " build", " ", "\t", build + " ", build + "\t",
			} {
				require.Equal(t, without, connectedGrant(t, bare+trailing, "PRIV"), "connection %q", bare+trailing)
			}
			for _, revision := range []string{"", commit[:39], strings.ToUpper(commit)} {
				require.Equal(t, bare, natsgrant.DaemonConnectionName(natsgrant.DaemonGenerationConnection(fresh), revision), "DaemonConnectionName(%q, %q)", bare, revision)
			}
		})
	}
}
