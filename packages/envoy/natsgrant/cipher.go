package natsgrant

import "github.com/sjawhar/envoy/internal/contracts"

// CipherInbox is the inbox prefix (nats.CustomInboxPrefix) of the broker's own NATS client, kind
// cipher (Cipher). It sits under ReplyRoot, so a render that gives JetStream an account of its own
// exports it with the root, once that client sends a request.
const CipherInbox = ReplyRoot + "._cipher"

// CipherEvents is the subjects of GitHub's CI events the broker's own NATS client reads, each a
// core subscription of its event reader (internal/cipher/githubevents), which keeps a generation
// for each run and commit they name: on the CI lane (contracts.GithubCISubject), every
// workflow_run and workflow_job delivery; on GitHub's lane, the copies of CI deliveries the webhook
// listener publishes there, notifications.github.<owner>.<repo>.ci.<event>.<action or state>
// (cybermonklabs/legion#10994): every workflow_run, the completed workflow_job alone, and every
// status. A copy subject's tokens are written here until that change's constants land. Each call
// builds the list afresh, so a caller that edits one changes no later call's.
func CipherEvents() []string {
	lane := contracts.CITopicPrefix + "*.*."
	copies := contracts.GithubTopicPrefix + "*.*.ci."
	return []string{
		lane + contracts.GithubWorkflowRun,
		lane + contracts.GithubWorkflowJob,
		copies + contracts.GithubWorkflowRun + ".>",
		copies + contracts.GithubWorkflowJob + ".completed",
		copies + "status.>",
	}
}

// Cipher is the grant of the broker's own NATS client, a BROKER_NATS_SERVICES entry of kind cipher:
// subscribe CipherEvents alone, with no reply inbox, since the client sends no request; publish its
// own inbox prefix alone (CipherInbox), which no client subscribes, since an empty allow list would
// open the direction (OpenDirection). It holds no JetStream API call, so it creates, reads and
// changes no stream, consumer or bucket, and reads no stored message: a message published while
// the client is away is not read. Its publish deny names the three lanes (Dispatch's, GitHub's and
// the CI lane), of which it publishes none. Each call builds its lists afresh.
func Cipher() Permissions {
	return Permissions{
		Publish:     []string{CipherInbox + ".>"},
		Subscribe:   CipherEvents(),
		PublishDeny: []string{dispatchLane, githubLane, ciLane},
	}
}
