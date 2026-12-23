// Package native holds the wire contracts of Envoy's native delivery that every party reads alike:
// the subject builders of the native families and of the daemon's agent-input family, the context
// id, the origin a library gives its host, the codecs and keys of the presence, session position
// and transfer records, the keys of a context's records and the topic digest, the codecs of the
// session's context operation, the publication and gap digests, the copy header a mailbox copy
// carries and its bound, the service-frame builder and decoder, inherited-read and ordered role
// catch-up codecs with mailbox frame acceptance, the restored_through tail-answer field, the
// role-receipt answer, the role receipt request and the role lease read, dead-letter forms, the
// generated format-first envelope decoder and stated sender and event id readers, message-id
// fallback, the token answer's fields and the scope predicate a context's copies pass
// (ScopePermits), and the encoded maxima, least source limit and stage budgets the provisioning
// sizes stores by.
//
// Each word, prefix and bound these share with TypeScript has its one source in
// packages/contracts (src/envoy-native-*.ts), which scripts/gen-go.ts writes into this package's
// *_generated.go files, and the shared vectors under packages/contracts/fixtures/envoy-native/
// hold both languages to the same bytes.
//
// The package imports the standard library alone, no NATS client and no internal package of the
// Envoy module, so that Dispatch, the Legion daemon, the client libraries and every Envoy service
// can link it without linking each other.
package native
