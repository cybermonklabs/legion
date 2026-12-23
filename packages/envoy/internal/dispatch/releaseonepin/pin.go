// Package releaseonepin holds frozen copies of the base build's readers, the build release 1 of the
// comment-backed posts serves beside, so a check reads a frame as a base process reads it and not
// as this tree's readers do. Each copy is the file of the commit it names, and
// TestTheFrozenBaseCopiesNameThePin holds each copy to that commit's file and each commit to
// RELEASE_ONE_BASE_COMMIT in packages/envoy/scripts/dispatch-build-pins.txt.
//
// DispatchPayloadIsEvent here is the base's (base_payload_reader.go, the base's
// internal/contracts/dispatch_frame.go but for its package clause), reading the base's frame schema
// (base_payload_schema.go).
package releaseonepin

const PayloadReaderCommit = "a8f01faa6a98655bb7396a6a4104f9a272dbd7eb"

// FrameSchema includes the fixture's pin comment so the frame check can compare its bytes with
// the schema this reader uses.
const FrameSchema = dispatchFrameSchemaJSON

const BaseSendersCommit = "a8f01faa6a98655bb7396a6a4104f9a272dbd7eb"
