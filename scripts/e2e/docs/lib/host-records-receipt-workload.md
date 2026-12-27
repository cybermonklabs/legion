# lib/host-records-receipt-workload.ts

The receipt-time replay that Claude Code and Oh My Pi share in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
It sends ten measured minutes of one session's messages to a real host, and measures the time from the stream's storage of a message to the host's durable receipt.

## Input

`readReceiptWorkload()` reads the file that `HOST_RECORDS_WORKLOAD_FILE` names.
The file holds times, sizes and kinds only: no message text, subject, issue key or session id.
Keep it outside the repository.

- `source` holds `query`, `window`, `count`, `countsByMinute`, `referenceDayMessages`, `document`, `pairing`, `limits`, `peakMinuteIndex`, `quietWindowMs` and `retained72h`.

- `source.retained72h` holds `capturedAt`, `messages`, `firstSequence`, `lastSequence`, `firstTime`, `lastTime` and `maxAgeNs`.
  Whoever starts the proof reads it from the production stream's own state, never from the isolated rig.

- `events` holds one entry for each stored copy: `offsetMs`, `sizeBytes`, `source`, `kind`, `event` and `route`.
  Two copies of one issue event share `event`, one with the route `issue-old` and one with `issue-project`.
  Every other event has the route `single`.

A missing or invalid field, a count that the events do not give, an unpaired issue event or an unknown kind is a refusal, before a host starts.

## What the replay sends

`ReceiptReplay` makes the messages of one part of the window in time order.
Each copy keeps its offset, its kind and its exact size: a text field of the real envelope of that kind takes the missing bytes.
The session follows both subject forms of one test issue, and one test pull request.

- Both copies of an issue event carry one `event_id` and one `dedupe_key`, so the host has to show the event once.

- At 10x, ten different events stand for each measured event at its offset, each with all its copies.

- The factor is `max(1, retained72h.messages / (3 * referenceDayMessages))`, and it applies at 1x and at 10x.
  A fraction becomes whole events by rounding the running count up, for paired and single events apart, so the replay never falls below the requested rate.

- A burst of sixteen session messages is added every thirty seconds.
  The rate and the factor do not change it.

The table `KINDS` says for each kind whether its publisher marks it quiet.
A host records a quiet event and shows nothing.
Only `dispatch:check.state_changed` is quiet, as each such event of the measured window was.

## How long it runs

The ten minutes play once.
The quiet part of the window (`quietWindowMs`) then repeats until at least 100 messages count and the host has been current again after the peak minute.
Fifteen repeats without both are a failure.
Every message must then settle within thirty minutes.

`quietOnly` plays the quiet part alone and without bursts, for the periodic-save control.
A host that saves only every two seconds cannot keep up with the peak, so the full replay would give that control no p99.

The driver sleeps to the next offset and sends what is due, with one timer for the whole replay.
It never waits for a host before it sends, and it reports how late it sent.

## What it measures

A message counts when the agent was free and no earlier message waited for its receipt at the time the stream stored it.
During the run, the relay's answers stand in for receipts, because an answer always follows its receipt.
After the run, the host's records, seam events and transcript are read once, as streams.

The receipt of a message is the `after-append` event of the event's one completion record.
A second copy that the stream stored after that receipt adds no record, so its own answer is its receipt.

`measureReceipts` returns the p99 of the counted messages, and the caller compares it with `RECEIPT_LIMIT_MS`, 2,000 ms.
It fails when an event has no single completion record, when a loud event does not show exactly once or a quiet one shows, when fewer than 100 messages count, or when the host never becomes current again.

## Evidence

- `receipt-summary.json` holds `source`, the factor, the realized events and copies of the window, the quiet repeats and the bursts, the stored messages of each minute and the send delays.
  It also holds `counted`, `busy`, `waited`, `p99StorageToReceiptMs`, `limitMs`, `currentAfterPeakMs` and `peakMinuteMaxStorageToReceiptMs`.
  The last is the longest wait of a message stored in the peak minute; it is recorded and never fails the check.

- `receipt-samples.jsonl` holds each message's sequence, storage, arrival, receipt and answer times, and whether it was busy or waited.

- `receipt-arrivals.jsonl` and `receipt-turns.jsonl` hold what the relay and the host sent, also after a failed run.

The limits of the measured window are in `source.limits`, and `quietBasis` says how the quiet kinds are known.
