// Package dispatchneeds declares the NATS operations that a build of Dispatch performs: those of
// envoy-dispatch, and those of the envoy-listener that runs beside it as the same NATS user.
//
// Each envoy image that main publishes carries the declaration, attested to the image's digest, and
// each release ships the same document as dispatch-requirements.json. So a change which takes a
// permission away can be held while a build that still uses it serves. A declaration that misses
// an operation lets such a change stop a serving build, and one that names an operation no code
// performs holds a change for nothing. So a need comes from a call in the program and never from
// natsgrant, which holds what the programs are allowed. A named fallback is a need, since a server
// whose grant refuses the first form leaves the build on the second. A call that Dispatch's grant
// refuses, and that the program goes on without, is none.
//
// The listener here is the one that envoy-infra deploys beside Dispatch: it takes no GitHub webhook,
// serves no edge project, names its consumers in the fixed mode and has no secrets broker. A listener
// with any of those performs operations that this declaration does not hold, so the declaration
// names those settings in Program.Unset.
//
// Add a need here in the change that adds the call. Two tests ask for it. This package's test names
// each entry of Dispatch's grant that no need uses, with the reason, so a permission added for a new
// call must be declared here or explained there. A permission that is granted ahead of its code is in no
// image's declaration, so its absence says nothing against it. infra/core's
// TestDispatchRequirementsOnRealServers runs each program with its needs as its whole grant, less what
// Dispatch's user is denied: the server refuses an operation that is missing here or denied, and that
// the run reaches. The test records each need that its run does not reach, and those rest on reading the
// code alone. So a need can be missing here while each test passes.
//
// The auth service adds denies to Dispatch's grant. internal/cipher/natscallout's
// TestDispatchsIssuedUserMayPerformWhatItsBuildDeclares compares the needs with the user it issues. It
// lets a deny take a part out of notifications.> and out of no other need.
package dispatchneeds

import (
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Schema is the version of Document's shape and of what its values mean. The workflow that publishes an
// image refuses another one, since the type it attests under names this version.
const Schema = 1

// The programs that connect as Dispatch's NATS user, by the names of their executables.
const (
	Dispatch = "envoy-dispatch"
	Listener = "envoy-listener"
)

// The two acts a need names. A JetStream or key-value call publishes on its API subject.
const (
	Publish   = "publish"
	Subscribe = "subscribe"
)

// Callout is the sign-in of a need that a program has unless it connects with a static NATS key
// (bus.ConnectsAsStaticUser): one of NATS_NKEY_SEED and NATS_NKEY_SEED_FILE set, and neither
// NATS_SERVICE_TOKEN_FILE nor NATS_SERVICE_GOOGLE_AUDIENCE.
const Callout = "callout"

// Machine stands in a subject or a queue for the listener's machine id as bus.ListenerSpelling
// spells it, which a build does not know.
const Machine = "{machine}"

// Document is the declaration. The program that renders it knows the commit; the workflow that
// publishes the image adds Image.
type Document struct {
	Schema       int       `json:"schema"`
	SourceCommit string    `json:"source_commit"`
	Programs     []Program `json:"programs"`
	Image        *Image    `json:"image,omitempty"`
}

// Program is one program's needs. One image holds both programs, so its digest does not say which
// of them a container runs, and it holds other programs that this declaration does not cover. Needs
// holds only where the program runs with each environment variable of Unset absent or empty, or, for
// consumernames.ModeEnvVar, fixed. Unset is empty where reading the code found no setting that adds a need.
type Program struct {
	Program string   `json:"program"`
	Unset   []string `json:"unset"`
	Needs   []Need   `json:"needs"`
}

// Need is one operation. SignIn is empty where every sign-in performs it.
type Need struct {
	Act     string `json:"act"`
	Subject string `json:"subject"`
	Queue   string `json:"queue,omitempty"`
	SignIn  string `json:"sign_in,omitempty"`
}

// Image is the image index of the build and the image of each platform in it. A running container
// can report either digest.
type Image struct {
	Repository string     `json:"repository"`
	Digest     string     `json:"digest"`
	Platforms  []Platform `json:"platforms"`
}

// Platform is one platform's image, such as linux/amd64.
type Platform struct {
	Platform string `json:"platform"`
	Digest   string `json:"digest"`
}

// Of is the declaration of the build made from commit, a whole commit id.
func Of(commit string) (Document, error) {
	if !commitid.Valid(commit) || commitid.Zero(commit) {
		return Document{}, fmt.Errorf("%q names no commit: a commit id is %s", commit, commitid.Words)
	}
	return Document{Schema: Schema, SourceCommit: commit, Programs: []Program{
		{Program: Dispatch, Needs: dispatch(), Unset: []string{}},
		{Program: Listener, Needs: listener(), Unset: []string{
			consumernames.ModeEnvVar, config.EdgeProjectsEnvVar, bus.ListenerRoleEnvVar, "ENVOY_AGENT_SECRETS_URL", "ENVOY_WEBHOOKS",
		}},
	}}, nil
}

const (
	jsAPI = "$JS.API."
	jsAck = "$JS.ACK."
	inbox = nats.InboxPrefix + ">"
)

func dispatch() []Need {
	needs := publishes(
		jsAPI+"INFO",
		jsAPI+"STREAM.NAMES",
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.ClickHouseDurable,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.DispatchCIDurable,
		bus.DispatchTopicPrefix+">",
		contracts.AgentTopicPrefix+"*",
		bus.KeptRoleSubjectPrefix+"*",
		contracts.GithubTopicPrefix+"*.*.ci."+contracts.GithubCIRepair,
		contracts.GithubRateTopicPrefix+"*.*",
		contracts.AgentStreamControlSubject("*"),
	)
	needs = append(needs,
		Need{Act: Subscribe, Subject: inbox},
		Need{Act: Subscribe, Subject: contracts.AgentStreamFramesSubject("*")},
	)

	for _, durable := range []struct {
		name    string
		creates []string
	}{
		{bus.DispatchDeliveryDurable, []string{"", "." + contracts.GithubTopicPrefix + ">"}},
		{bus.DispatchJobDurable, []string{"." + contracts.GithubTopicPrefix + "*.*.job.>"}},
		{bus.DispatchLegionStateDurable, []string{"." + contracts.LegionStateSubject("*")}},
	} {
		consumer := bus.Stream + "." + durable.name
		needs = append(needs, publishes(jsAPI+"CONSUMER.INFO."+consumer, jsAPI+"CONSUMER.DELETE."+consumer, jsAck+consumer+".>")...)
		for _, filter := range durable.creates {
			needs = append(needs, publishes(jsAPI+"CONSUMER.CREATE."+consumer+filter)...)
		}
	}

	needs = append(needs, publishes(
		jsAPI+"STREAM.INFO."+cievidence.CopiesStream,
		jsAPI+"STREAM.INFO."+cievidence.ReceiptsStream,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+bus.DispatchCINotificationsDurable,
	)...)
	for _, consumer := range []string{
		cievidence.CopiesStream + "." + bus.DispatchCIDurable,
		cievidence.ReceiptsStream + "." + cievidence.ReceiptsDurable,
		bus.Stream + "." + bus.DispatchCINotificationsDurable,
	} {
		needs = append(needs, publishes(jsAPI+"CONSUMER.INFO."+consumer, jsAPI+"CONSUMER.MSG.NEXT."+consumer, jsAck+consumer+".>")...)
	}

	needs = append(needs, bucket(bus.RoleClaimBucket, reads, watches)...)
	needs = append(needs, bucket(bus.SessionBucket, reads)...)
	needs = append(needs, bucket(bus.CIStateBucket, reads, leaderReads, writes, watches)...)
	needs = append(needs, bucket(bus.MergeStateBucket, reads, leaderReads, writes, watches)...)
	needs = append(needs, bucket(bus.WebhookRedeliveryBucket, reads, leaderReads, writes, watches, watchesSeveral, creates, raises)...)
	return append(needs, throughCallout(bucket(bus.PrivateProjectsBucket, leaderReads, writes, watches))...)
}

func listener() []Need {
	durable := bus.Stream + "." + bus.ListenerDurable(Machine)
	needs := publishes(
		jsAPI+"INFO",
		jsAPI+"STREAM.NAMES",
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"STREAM.CREATE."+bus.Stream,
		jsAPI+"STREAM.UPDATE."+bus.Stream,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		bus.StreamConsumerNamesSubject,
		jsAPI+"CONSUMER.INFO."+durable,
		jsAPI+"CONSUMER.CREATE."+durable,
		jsAck+durable+".>",
		bus.NotificationTopicPrefix+">",
		bus.DirectSendOriginSubject,
	)
	needs = append(needs,
		Need{Act: Subscribe, Subject: inbox},
		Need{Act: Subscribe, Subject: contracts.RoleTopicPrefix + ">", Queue: bus.RoleLaneQueue},
		Need{Act: Subscribe, Subject: contracts.RoleTopicPrefix + ">", Queue: bus.ListenerQueue(Machine)},
	)
	needs = append(needs, bucket(bus.InterestBucket, reads, leaderReads, writes, watches, raises, purges)...)
	needs = append(needs, bucket(bus.KnownSessionBucket, reads, leaderReads, writes, watches, raises, purges)...)
	needs = append(needs, bucket(bus.RoleClaimBucket, reads, leaderReads, writes, watches, raises)...)
	needs = append(needs, bucket(bus.SessionBucket, reads, leaderReads, writes, watches, raises)...)
	needs = append(needs, bucket(bus.LegionAgentBucket, reads, leaderReads, writes, watches, creates, raises)...)
	needs = append(needs, bucket(bus.DPoPProofBucket, creates, raises)...)
	// The bus client's keeper raises every one of bus.ListenerBuckets where the deployment keeps more than
	// one copy, the two that only the GitHub webhook route reads included.
	needs = append(needs, bucket(bus.CIStateBucket, raises)...)
	needs = append(needs, bucket(bus.MergeStateBucket, raises)...)
	return append(needs, throughCallout(bucket(bus.PrivateProjectsBucket, leaderReads, watches))...)
}

func publishes(subjects ...string) []Need {
	needs := make([]Need, 0, len(subjects))
	for _, subject := range subjects {
		needs = append(needs, Need{Act: Publish, Subject: subject})
	}
	return needs
}

func throughCallout(needs []Need) []Need {
	for i := range needs {
		needs[i].SignIn = Callout
	}
	return needs
}

type bucketCall func(stream, keys string) []string

func bucket(name string, calls ...bucketCall) []Need {
	stream, keys := "KV_"+name, "$KV."+name+".>"
	needs := publishes(jsAPI + "STREAM.INFO." + stream)
	for _, call := range calls {
		needs = append(needs, publishes(call(stream, keys)...)...)
	}
	return needs
}

func reads(stream, keys string) []string {
	return []string{jsAPI + "DIRECT.GET." + stream + "." + keys}
}

func leaderReads(stream, _ string) []string { return []string{jsAPI + "STREAM.MSG.GET." + stream} }

func writes(_, keys string) []string { return []string{keys} }

func watches(stream, keys string) []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + stream + ".*." + keys,
		jsAPI + "CONSUMER.DELETE." + stream + ".*",
		"$JS.FC." + stream + ".>",
	}
}

func watchesSeveral(stream, _ string) []string {
	return []string{jsAPI + "CONSUMER.CREATE." + stream + ".*"}
}

func creates(stream, _ string) []string { return []string{jsAPI + "STREAM.CREATE." + stream} }

func raises(stream, _ string) []string { return []string{jsAPI + "STREAM.UPDATE." + stream} }

func purges(stream, _ string) []string { return []string{jsAPI + "STREAM.PURGE." + stream} }
