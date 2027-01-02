package natsgrant

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The two consumer advisories that the wake-advisories subscriber reads: nats-server publishes
// MSG_TERMINATED when a reader terminates a message, and MAX_DELIVERIES when a message reaches the
// reader's delivery limit. Each subject ends in <stream>.<consumer>.
const (
	consumerTerminatedAdvisory    = "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED."
	consumerMaxDeliveriesAdvisory = "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES."
)

// WakeAdvisoriesGenerations is the number of generations of the wake-advisories subscriber's consumer
// pool (WakeAdvisoriesPool). The subscriber takes the next generation at each restart, so the
// notification stream holds at most three consumers of each generation.
const WakeAdvisoriesGenerations = 4

// The three forms of wake subject, one consumer of the wake-advisories subscriber for each: the shared
// wake subject, every public project's wake subject, and every private project's.
const (
	WakeFormAll     = "all"
	WakeFormProject = "project"
	WakeFormPrivate = "private"
)

// WakeAdvisoriesConsumer is one consumer of the wake-advisories subscriber's pool on the notification
// stream: its generation, its form of wake subject, its name, wake-advisories-<generation>-<form>, and
// its one filter, the wake subject of that form.
type WakeAdvisoriesConsumer struct {
	Generation int
	Form       string
	Name       string
	Filter     string
}

// CreateSubject is the create subject that names c and its one filter,
// $JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<name>.<filter>. nats-server refuses a create on it
// whose request names a second filter or another one, so a grant of this subject holds the consumer
// to its wake subject.
func (c WakeAdvisoriesConsumer) CreateSubject() string {
	return jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + c.Name + "." + c.Filter
}

// WakeAdvisoriesPool is the wake-advisories subscriber's consumer pool, generation by generation: for
// each generation from 0 to WakeAdvisoriesGenerations-1, one consumer of each form, filtering the
// shared wake subject (bus.LegionWakeTopic), every public project's
// (contracts.LegionWakeSubject("*")) and every private project's (bus.PrivateLegionWakeSubjects).
// The subscriber names its consumers from this pool and the grant admits the create of each.
func WakeAdvisoriesPool() []WakeAdvisoriesConsumer {
	forms := []struct{ name, filter string }{
		{WakeFormAll, bus.LegionWakeTopic},
		{WakeFormProject, contracts.LegionWakeSubject("*")},
		{WakeFormPrivate, bus.PrivateLegionWakeSubjects()},
	}
	pool := make([]WakeAdvisoriesConsumer, 0, WakeAdvisoriesGenerations*len(forms))
	for generation := range WakeAdvisoriesGenerations {
		for _, form := range forms {
			pool = append(pool, WakeAdvisoriesConsumer{
				Generation: generation,
				Form:       form.name,
				Name:       KindWakeAdvisories + "-" + strconv.Itoa(generation) + "-" + form.name,
				Filter:     form.filter,
			})
		}
	}
	return pool
}

// WakeAdvisoriesInbox is the wake-advisories subscriber's inbox prefix,
// _INBOX.<jetStreamWord>.wake-advisories, where jetStreamWord is the word of the account that holds
// the notification stream (natslayout.AccountWord of JETSTREAM), which this package cannot call,
// since natslayout imports it. natslayout.WakeAdvisoriesInbox is this prefix with that word. The
// subscriber sets it as its connection's inbox prefix and puts each deliver subject under it.
func WakeAdvisoriesInbox(jetStreamWord string) string {
	return strings.TrimSuffix(nats.InboxPrefix, ".") + "." + jetStreamWord + "." + KindWakeAdvisories
}

// WakeReaders are the names that BROKER_NATS_WAKE_READERS may give the wake-advisories subscriber as
// readers, for the hub's Legion projects. For each project they are the consumers of
// DaemonConsumers whose one filter is a wake subject: the shared one (bus.LegionWakeTopic), or the
// project's own public or private one (listenerwire.ProjectWakeSubject). Then the second name of
// the project's own wake reader (legion-go-<project>-wake-project%2, secondName), which the
// protected inventory keeps beside it. Last, once, the session watch's reader,
// SessionWatchDurable. A consumer that DaemonConsumers gains with a wake filter is a wake reader
// here with no second list. An invalid project key is an error.
func WakeReaders(projects []string) ([]string, error) {
	var readers []string
	for _, project := range projects {
		rows, err := DaemonConsumers(project)
		if err != nil {
			return nil, err
		}
		wakes := []string{bus.LegionWakeTopic}
		for _, private := range []bool{false, true} {
			subject, err := listenerwire.ProjectWakeSubject(project, private)
			if err != nil {
				return nil, err
			}
			wakes = append(wakes, subject)
		}
		for _, row := range rows {
			if slices.Contains(wakes, row.Filter) {
				readers = append(readers, row.Name)
			}
		}
		readers = append(readers, secondName(consumernames.DaemonConsumerName(project, consumernames.DaemonProjectWake)))
	}
	return append(readers, SessionWatchDurable), nil
}

// WakeAdvisories is the grant of the wake-advisories subscriber, which reads the wakes of the
// notification stream through push consumers of its own and watches its readers' acknowledgements
// and advisories. It publishes exactly the create subject of each consumer of its pool
// (WakeAdvisoriesPool) and the replies to the flow control of the stream's consumers
// ($JS.FC.ENVOY_NOTIFICATIONS.>). It subscribes exactly its own inbox
// (WakeAdvisoriesInbox(jetStreamWord)), under which it sets each consumer's deliver subject and
// gets the answers to its creates, and, for each reader by its full name, the acknowledgements of
// the reader's messages ($JS.ACK.ENVOY_NOTIFICATIONS.<reader>.>) and its MSG_TERMINATED and
// MAX_DELIVERIES advisories ($JS.EVENT.ADVISORY.CONSUMER.<advisory>.ENVOY_NOTIFICATIONS.<reader>).
// It holds no other JetStream call: it reads no consumer's info and no stored message, and it
// deletes no consumer and creates no durable by the durable create subject. The create subject that
// names a filter also makes a durable when the request names the subject's consumer as its durable,
// which no subject rule can refuse.
//
// readers are the enrolled readers, which cipherd reads from BROKER_NATS_WAKE_READERS. A reader
// that is not one consumer name (a subject token with no / or \) or that readers lists twice
// refuses the grant, as does a jetStreamWord that is not one subject token.
func WakeAdvisories(jetStreamWord string, readers []string) (Permissions, error) {
	if !native.ValidSubjectToken(jetStreamWord) {
		return Permissions{}, fmt.Errorf("natsgrant: the wake-advisories inbox word %q is not one subject token", jetStreamWord)
	}
	pool := WakeAdvisoriesPool()
	publish := make([]string, 0, len(pool)+1)
	for _, consumer := range pool {
		publish = append(publish, consumer.CreateSubject())
	}
	publish = append(publish, jsFlow+bus.Stream+".>")
	subscribe := []string{WakeAdvisoriesInbox(jetStreamWord) + ".>"}
	for index, reader := range readers {
		if !native.ValidSubjectToken(reader) || strings.ContainsAny(reader, `/\`) {
			return Permissions{}, fmt.Errorf("natsgrant: the wake reader %q is not one consumer name", reader)
		}
		if slices.Contains(readers[:index], reader) {
			return Permissions{}, fmt.Errorf("natsgrant: the wake reader %q is listed twice", reader)
		}
		consumer := bus.Stream + "." + reader
		subscribe = append(subscribe,
			jsAck+consumer+".>",
			consumerTerminatedAdvisory+consumer,
			consumerMaxDeliveriesAdvisory+consumer,
		)
	}
	return built(Permissions{Publish: publish, Subscribe: subscribe}), nil
}

// WakeReaderAdvisories are the two consumer advisories of every consumer of the notification stream,
// MSG_TERMINATED and MAX_DELIVERIES, which nats-server publishes in the account that holds the
// stream. The account layout carries them into the account where the wake-advisories login signs in,
// CLIENTS on the servers of the move and WAKES at native, and WakeAdvisories subscribes those of each
// enrolled reader there by its full name.
func WakeReaderAdvisories() []string {
	return []string{consumerTerminatedAdvisory + bus.Stream + ".*", consumerMaxDeliveriesAdvisory + bus.Stream + ".*"}
}
