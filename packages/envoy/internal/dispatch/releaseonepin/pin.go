// Package releaseonepin holds frozen copies of the readers of an earlier release, the last before
// release 1 of the comment-backed posts. A machine can still run a plugin or a listener of that
// release, so a check reads a frame as they read it and not as this tree's readers do. Each copy is
// the file of PayloadReaderCommit, and TestTheFrozenBaseCopiesNameThePin holds each copy to that
// commit's file.
//
// DispatchPayloadIsEvent here is that release's (base_payload_reader.go, its
// internal/contracts/dispatch_frame.go but for the package clause), reading its frame schema
// (base_payload_schema.go).
package releaseonepin

// PayloadReaderCommit is the commit whose files the copies are.
const PayloadReaderCommit = "d32d78ca9f3f664c7cd670bc11b1073ee9bd46f7"

// FrameSchema includes the fixture's comment so the frame check can compare its bytes with
// the schema this reader uses.
const FrameSchema = dispatchFrameSchemaJSON
