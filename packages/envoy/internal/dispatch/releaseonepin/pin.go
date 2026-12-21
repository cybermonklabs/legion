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

// PayloadReaderCommit is the commit base_payload_reader.go is copied from and whose frame schema
// base_payload_schema.go holds.
const PayloadReaderCommit = "2258d21707140a2891e98d186597f85cbc047336"

// FrameSchema is the frame schema DispatchPayloadIsEvent reads, the text of
// packages/contracts/fixtures/base-dispatch-frame-schema.json, so a check that reads that file can
// tell it reads a frame with the schema the reader reads.
const FrameSchema = dispatchFrameSchemaJSON

// BaseSendersCommit is the commit whose delivery senders' predicates the api package's
// TestABaseSenderTakesNoReleaseOneAttempt copies, the base that serves beside release 1: the
// guard's skip at each site, once the guard's merge moves the pin.
const BaseSendersCommit = "2258d21707140a2891e98d186597f85cbc047336"
