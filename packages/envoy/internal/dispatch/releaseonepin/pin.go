// Package releaseonepin holds frozen copies of the base build's readers, the build release 1 of the
// comment-backed posts serves beside, so a check reads a frame as a base process reads it and not
// as this tree's readers do. Each copy is the file of the commit it names, and
// TestTheFrozenBaseCopiesNameThePin holds each copy to that commit's file and each commit to
// RELEASE_ONE_BASE_COMMIT in packages/envoy/scripts/dispatch-build-pins.txt.
//
// DispatchPayloadIsEvent here is the base's (base_payload_reader.go, the base's
// internal/contracts/dispatch_frame.go but for its package clause), reading the base's frame schema
// (base_payload_schema.go). LaterReleasePostSQL and the predicates beside it are the base's own words
// for the rows it leaves to this release (base_senders.go, a part of the base's
// internal/dispatch/model/posts_model.go), and GuardSkips is where its senders use them.
package releaseonepin

const PayloadReaderCommit = "7619cffb7ccfd258874ec5cdca616029a103a19e"

// FrameSchema includes the fixture's pin comment so the frame check can compare its bytes with
// the schema this reader uses.
const FrameSchema = dispatchFrameSchemaJSON

const BaseSendersCommit = "7619cffb7ccfd258874ec5cdca616029a103a19e"
