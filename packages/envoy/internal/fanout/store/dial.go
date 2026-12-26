package store

import (
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// InboxPrefix is the inbox prefix of fan-out's storage connections and of its pinned connection:
// each answer to one of their requests, JetStream's and an owner's confirmation of a route, comes
// on _INBOX_envoy_fanout.<id>, the one reply family fan-out's grant lets it take.
const InboxPrefix = "_INBOX_envoy_fanout"

// DialStorage is a replica's storage connection to urls, named name, as the nkey user seed signs
// for, which its arm, its router and every owner it runs share. It is made in the background
// (bus.WithConnectInBackground), so nats.go reconnects it for as long as it stays open, with no cap
// on its tries and through every refusal of its credential, as a writer hold refuses it until the
// hold's release. It takes InboxPrefix, the check of a silent cut (bus.WithSilentCutDetection) and
// logger, and options after those.
func DialStorage(name string, urls []string, seed string, logger *slog.Logger, options ...bus.DialOption) (*nats.Conn, error) {
	return bus.Dial(name, urls, seedOnly(seed), append([]bus.DialOption{bus.WithInboxPrefix(InboxPrefix), bus.WithRemoteNATSAuthorization(true),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithLogger(logger)}, options...)...)
}

// DialPinned is a client of a replica's pinned connection (PinnedClient) to urls, named name and
// "-pinned", with the identity of the replica's storage connection (DialStorage), InboxPrefix, the
// check of a silent cut and logger, reading no stream's subjects, each request waiting
// StorageRequestWait, and made with bus.WithoutReconnect, so a registration's confirmation never
// goes on over a later connection; options come after those. Its dial is bus.Connect's: up to ten
// tries a second apart, a refusal of the credential among them, before it answers the last try's
// error.
func DialPinned(name string, urls []string, seed string, logger *slog.Logger, options ...bus.ConnectOption) (*bus.Client, error) {
	return bus.Connect(urls, append([]bus.ConnectOption{bus.WithName(name + "-pinned"), bus.WithEnvironment(seedOnly(seed)), bus.WithInboxPrefix(InboxPrefix),
		bus.WithRemoteNATSAuthorization(true), bus.WithSilentCutDetection(), bus.WithLogger(logger), bus.WithoutStreamSubjects(), bus.WithoutReconnect(),
		bus.WithRequestWait(StorageRequestWait)}, options...)...)
}

// seedOnly is the environment of a connection that signs as seed's nkey user: bus.NkeySeedEnvVar
// set to seed, and no other variable set.
func seedOnly(seed string) func(string) (string, bool) {
	return func(variable string) (string, bool) {
		if variable == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}
}
