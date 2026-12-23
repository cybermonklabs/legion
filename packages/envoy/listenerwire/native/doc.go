// Package native holds the wire contracts of Envoy's native delivery that every party reads alike:
// the subject builders of the native families and of the daemon's agent-input family, the context
// id, the origin a library gives its host, the codecs and keys of the presence, session position
// and transfer records, the keys of a context's records and the topic digest, the codecs of the
// session's context operation, the publication and gap digests, the copy header a mailbox copy
// carries and its bound, the service-frame builder and decoder, inherited-read and ordered role
// catch-up codecs with mailbox frame acceptance, the restored_through tail-answer field, the
// role-receipt answer, dead-letter forms, the generated format-first envelope decoder and stated
// sender reader, message-id fallback, and the encoded maxima, least source limit and stage budgets
// the provisioning sizes stores by.
//
// The generated subject vocabulary shared with the notification project reader is in
// listenerwire/native/subjectspec. This package's other generated words and bounds also come from
// packages/contracts (src/envoy-native-*.ts). The shared vectors in fixtures/envoy-native hold
// Go and TypeScript to the same bytes.
//
// This package depends only on the standard library and subjectspec, not on a NATS client or an
// internal Envoy package, so Dispatch, the Legion daemon, the client libraries and other Envoy
// services can link it without linking each other.
package native
