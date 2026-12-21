package natsgrant

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// CipherInbox is the inbox prefix (nats.CustomInboxPrefix) of the broker's own NATS client, kind
// cipher (Cipher). It sits under ReplyRoot, so a render that gives JetStream an account of its own
// exports it with the root, once that client sends a request.
const CipherInbox = ReplyRoot + "._cipher"

// CipherEvents is the GitHub-lane copies read by the broker's event reader. The CI lane is
// consumed from its stream instead, since clients must not subscribe to that lane directly.
func CipherEvents() []string {
	copies := contracts.GithubTopicPrefix + "*.*.ci."
	return []string{
		copies + contracts.GithubWorkflowRun + ".>",
		copies + contracts.GithubWorkflowJob + ".completed",
		copies + "status.>",
	}
}

// Cipher is the grant of the broker's own NATS client. Its CI consumer is ephemeral and the
// server removes it after inactivity; no consumer-delete permission is needed. Consumer API and
// acknowledgement permissions reach the CI events stream alone, never a stream's configuration.
func Cipher() Permissions {
	return Permissions{
		Publish: []string{
			CipherInbox + ".>",
			jsAPI + "STREAM.INFO." + topology.CIEventsStream,
			jsAPI + "CONSUMER.CREATE." + topology.CIEventsStream,
			jsAPI + "CONSUMER.INFO." + topology.CIEventsStream + ".*",
			jsAPI + "CONSUMER.MSG.NEXT." + topology.CIEventsStream + ".*",
			jsAck + topology.CIEventsStream + ".*.>",
		},
		Subscribe:     append(CipherEvents(), CipherInbox+".>"),
		PublishDeny:   []string{dispatchLane, githubLane, ciLane},
		SubscribeDeny: []string{ciLane},
	}
}
