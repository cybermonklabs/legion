package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// wakeAdvisoriesFor is the wake-advisories grant that enrolls every wake reader of projects, with the
// inbox of the live layout's JETSTREAM word.
func wakeAdvisoriesFor(t *testing.T, projects ...string) (natsgrant.Permissions, []string) {
	t.Helper()
	readers, err := natsgrant.WakeReaders(projects)
	require.NoError(t, err, "WakeReaders(%q)", projects)
	grant, err := natsgrant.WakeAdvisories(jetStreamWord, readers)
	require.NoError(t, err, "WakeAdvisories(%q, %q)", jetStreamWord, readers)
	return grant, readers
}

// wakeSubjectsOf are the subjects a wake of project is stored on: the shared wake subject and the
// project's own public and private one.
func wakeSubjectsOf(t *testing.T, project string) []string {
	t.Helper()
	subjects := []string{bus.LegionWakeTopic}
	for _, private := range []bool{false, true} {
		subject, err := listenerwire.ProjectWakeSubject(project, private)
		require.NoError(t, err)
		subjects = append(subjects, subject)
	}
	return subjects
}

// Each generation of the pool holds one consumer for each wake subject of a project, whatever the
// project, and no two consumers share a name; each consumer's filter holds wakes alone.
func TestEachGenerationOfTheWakeAdvisoriesPoolReadsEachWakeSubjectOnce(t *testing.T) {
	t.Parallel()
	pool := natsgrant.WakeAdvisoriesPool()
	var names []string
	for _, consumer := range pool {
		require.False(t, slices.Contains(names, consumer.Name), "the pool names %s twice", consumer.Name)
		names = append(names, consumer.Name)
		require.True(t, strings.HasPrefix(consumer.Name, natsgrant.KindWakeAdvisories+"-"), "the pool's consumer %s is not named for its kind", consumer.Name)
		for _, other := range []string{"notifications.agent.ses_x", "notifications.legion.handoff.acme.x", "notifications.dispatch.issue.X", "private.ACME.notifications.dispatch.issue.X"} {
			require.False(t, bus.SubjectContains(consumer.Filter, other), "the pool's consumer %s reads %s, which is no wake", consumer.Name, other)
		}
	}
	for generation := range natsgrant.WakeAdvisoriesGenerations {
		for _, project := range []string{"ACME", "INFRA", "X9"} {
			for _, wake := range wakeSubjectsOf(t, project) {
				var readers []string
				for _, consumer := range pool {
					if consumer.Generation == generation && bus.SubjectContains(consumer.Filter, wake) {
						readers = append(readers, consumer.Name)
					}
				}
				require.Len(t, readers, 1, "generation %d's consumers that read %s", generation, wake)
			}
		}
	}
}

// The grant publishes each create of the pool and the replies to its consumers' flow control; it
// subscribes its own inbox, where its creates are answered and its consumers deliver, and the
// acknowledgements and the two advisories of each enrolled reader.
func TestTheWakeAdvisoriesGrantAdmitsItsCreatesInboxAndEachReadersAcksAndAdvisories(t *testing.T) {
	t.Parallel()
	grant, readers := wakeAdvisoriesFor(t, "ACME")
	t.Logf("WakeAdvisories for the readers of ACME %q:\nPublish:\n  %s\nSubscribe:\n  %s", readers,
		strings.Join(grant.Publish, "\n  "), strings.Join(grant.Subscribe, "\n  "))

	pool := natsgrant.WakeAdvisoriesPool()
	require.NotEmpty(t, pool)
	for _, consumer := range pool {
		create := consumer.CreateSubject()
		require.Equal(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer.Name+"."+consumer.Filter, create)
		require.True(t, publishes(grant, create), "the grant refuses the create of %s", consumer.Name)
	}
	for _, reply := range []string{"$JS.FC." + bus.Stream + ".x", "$JS.FC." + bus.Stream + "." + pool[0].Name + ".Fq3kZ.1"} {
		require.True(t, publishes(grant, reply), "the grant refuses the flow control reply %s", reply)
	}

	inbox := natslayout.WakeAdvisoriesInbox()
	require.Equal(t, natsgrant.WakeAdvisoriesInbox(jetStreamWord), inbox)
	for _, subscription := range []string{inbox + ".Fq3kZ.*", inbox + ".deliver.Fq3kZ", inbox + ".>"} {
		require.True(t, subscribes(t, grant, subscription), "the grant refuses its own inbox's %s", subscription)
	}
	for _, reader := range readers {
		for _, subscription := range []string{
			"$JS.ACK." + bus.Stream + "." + reader + ".>",
			"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED." + bus.Stream + "." + reader,
			"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES." + bus.Stream + "." + reader,
		} {
			require.True(t, subscribes(t, grant, subscription), "the grant refuses %s", subscription)
		}
	}
}

// The grant holds no other JetStream call and no other consumer's create: no consumer info, no
// stored message, no delete, no durable create; no create of another name, of a filter that is no
// wake subject, or of a pool name with another form's filter; no flow control of another stream.
func TestTheWakeAdvisoriesGrantPublishesNoOtherJetStreamCall(t *testing.T) {
	t.Parallel()
	grant, _ := wakeAdvisoriesFor(t, "ACME")
	name := natsgrant.WakeAdvisoriesPool()[0].Name
	other := natsgrant.WakeAdvisoriesPool()[1]
	for _, subject := range []string{
		"$JS.API.CONSUMER.INFO." + bus.Stream + ".legion-go-ACME-wake",
		"$JS.API.CONSUMER.INFO." + bus.Stream + "." + name,
		"$JS.API.STREAM.MSG.GET." + bus.Stream,
		"$JS.API.DIRECT.GET." + bus.Stream,
		"$JS.API.CONSUMER.DELETE." + bus.Stream + "." + name,
		"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + name,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".legion-go-ACME-wake." + bus.LegionWakeTopic,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + ".notifications.agent.ses_x",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + ".notifications.>",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + other.Filter,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + natsgrant.KindWakeAdvisories + "-4-all." + bus.LegionWakeTopic,
		"$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES." + name + "." + bus.LegionWakeTopic,
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.INFO",
		"$JS.FC.ENVOY_MAILBOXES.x",
		"$JS.FC.KV_envoy_role_outcomes.x",
		"$JS.ACK." + bus.Stream + ".legion-go-ACME-wake.1.2.3.4.0",
		bus.LegionWakeTopic,
		natslayout.WakeAdvisoriesInbox() + ".x",
	} {
		require.False(t, publishes(grant, subject), "the grant publishes %s", subject)
	}
}

// The grant subscribes no acknowledgement or advisory of a consumer it does not enroll, no other
// advisory of a reader it enrolls, and no other client's inbox under the same root.
func TestTheWakeAdvisoriesGrantSubscribesNoOtherConsumerOrInbox(t *testing.T) {
	t.Parallel()
	grant, _ := wakeAdvisoriesFor(t, "ACME")
	var refused []string
	for _, consumer := range []string{"legion-go-ACME-dispatch", "legion-go-PEER-wake", "legion-go-PEER-wake-project%2", "wake-advisories-0-all", "*"} {
		refused = append(refused,
			"$JS.ACK."+bus.Stream+"."+consumer+".>",
			"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED."+bus.Stream+"."+consumer,
			"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES."+bus.Stream+"."+consumer,
		)
	}
	word := natslayout.AccountWord(natslayout.JetStreamAccount)
	refused = append(refused,
		"$JS.ACK."+bus.Stream+".>",
		"$JS.ACK.ENVOY_MAILBOXES.legion-go-ACME-wake.>",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_MAILBOXES.legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.DELETED."+bus.Stream+".legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED."+bus.Stream+".legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.>",
		"_INBOX."+word+".Fq3kZ.*",
		"_INBOX."+word+".>",
		"_INBOX.>",
		"_INBOX."+word+"."+natsgrant.KindWakeAdvisories,
		"_INBOX."+word+"."+natsgrant.KindWakeAdvisories+"-x.Fq3kZ",
		"_INBOX_envoy._wake_advisories.>",
		bus.LegionWakeTopic,
		"$JS.API.>",
	)
	for _, subscription := range refused {
		require.False(t, subscribes(t, grant, subscription), "the grant subscribes %s", subscription)
	}
}

// The readers the grant takes are consumer names, each once, and its inbox word one subject token;
// any other input refuses the grant, so the auth service answers none.
func TestTheWakeAdvisoriesGrantRefusesAnInvalidOrRepeatedReaderOrWord(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"", "a.b", "*", ">", "a/b", `a\b`, "a b", "legion-go-ACME-wake.>"} {
		_, err := natsgrant.WakeAdvisories(jetStreamWord, []string{"legion-go-ACME-wake", reader})
		require.Error(t, err, "the reader %q", reader)
	}
	_, err := natsgrant.WakeAdvisories(jetStreamWord, []string{"legion-go-ACME-wake", "legion-go-ACME-wake-project", "legion-go-ACME-wake"})
	require.ErrorContains(t, err, "twice")
	for _, word := range []string{"", "a.b", "*", ">", "a b"} {
		_, err := natsgrant.WakeAdvisories(word, []string{"legion-go-ACME-wake"})
		require.Error(t, err, "the word %q", word)
	}
	_, err = natsgrant.WakeAdvisories(jetStreamWord, nil)
	require.NoError(t, err, "a grant with no reader enrolled still reads its own consumers")
}

// The enrollable readers of a project are its daemon's consumers that read a wake subject the pool
// also reads, and the second name of one of them, and the hub has the session watch's reader once;
// a consumer of any other subject is not one.
func TestWakeReadersAreTheConsumersThatReadAWakeThePoolReads(t *testing.T) {
	t.Parallel()
	readers, err := natsgrant.WakeReaders([]string{"ACME", "PEER"})
	require.NoError(t, err)
	none, err := natsgrant.WakeReaders(nil)
	require.NoError(t, err)
	require.Equal(t, []string{natsgrant.SessionWatchDurable}, none, "a hub with no Legion project still has the watch's reader")
	require.Equal(t, 1, strings.Count(strings.Join(readers, " "), natsgrant.SessionWatchDurable))

	pool := natsgrant.WakeAdvisoriesPool()
	readByPool := func(filter string) bool {
		return slices.ContainsFunc(pool, func(c natsgrant.WakeAdvisoriesConsumer) bool { return bus.SubjectContains(c.Filter, filter) })
	}
	for _, project := range []string{"ACME", "PEER"} {
		rows, err := natsgrant.DaemonConsumers(project)
		require.NoError(t, err)
		for _, row := range rows {
			require.Equal(t, readByPool(row.Filter), slices.Contains(readers, row.Name), "%s, which reads %s", row.Name, row.Filter)
			if slices.Contains(readers, row.Name+"%2") {
				require.True(t, readByPool(row.Filter), "the second name of %s, which reads %s", row.Name, row.Filter)
			}
		}
		for _, reader := range readers {
			if !strings.HasPrefix(reader, "legion-go-"+project+"-") {
				continue
			}
			first := strings.TrimSuffix(reader, "%2")
			require.True(t, slices.ContainsFunc(rows, func(row natsgrant.DaemonConsumer) bool { return row.Name == first }), "%s is no consumer of the daemon of %s", reader, project)
		}
	}
	for _, reader := range readers {
		require.True(t, reader == natsgrant.SessionWatchDurable || strings.HasPrefix(reader, "legion-go-ACME-") || strings.HasPrefix(reader, "legion-go-PEER-"), "%s is a reader of no project listed", reader)
	}
	_, err = natsgrant.WakeReaders([]string{"acme"})
	require.Error(t, err, "an invalid project key")
}

// The account layout carries the two advisories of every consumer of ENVOY_NOTIFICATIONS into
// CLIENTS, and the grant's advisories of each reader lie under them.
func TestWakeReaderAdvisoriesCarryEachReadersAdvisories(t *testing.T) {
	t.Parallel()
	grant, readers := wakeAdvisoriesFor(t, "ACME")
	carried := natsgrant.WakeReaderAdvisories()
	for _, entry := range grant.Subscribe {
		if !strings.HasPrefix(entry, "$JS.EVENT.ADVISORY.") {
			continue
		}
		require.True(t, slices.ContainsFunc(carried, func(c string) bool { return bus.SubjectContains(c, entry) }), "no carried advisory holds %s", entry)
	}
	for _, advisory := range carried {
		require.False(t, subscribes(t, grant, advisory), "the grant subscribes %s, the advisories of every consumer", advisory)
	}
	require.NotEmpty(t, readers)
}
