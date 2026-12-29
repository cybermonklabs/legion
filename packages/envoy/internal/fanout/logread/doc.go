// Package logread reads one contiguous log suffix through a private ephemeral consumer.
// Pull demand bounds buffered and in-flight messages together to the configured window,
// with at most 1,000 messages and 4 MiB in one request. Eight slice readers share one
// connection, so their combined requests must stay below its server-side pending limit.
// The stream settings check is separate from Open so a slice can report a wrong setting
// and wait without changing the stream. A Hole stops that reader until its caller opens
// another one after deciding how to handle the missing range.
// A consumer can skip retained messages, so a delivery above the next expected number
// first triggers exact leader reads of those numbers; only leader-confirmed misses
// constitute a Hole.
//
// A failed lane-header read leaves its message pending: Next returns the error and the
// next call retries that same leader read before returning any later message. The raw
// stored block is needed because a delivered header map omits bytes after an empty line.
// Consumer loss resumes at the next unreturned message; delivered headers and bodies
// remain owned by the NATS client buffers and stored time comes from server metadata.
package logread
