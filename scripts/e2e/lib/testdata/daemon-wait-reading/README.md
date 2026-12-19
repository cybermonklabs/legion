# Daemon wait reader fixtures

These reduced fixtures come from controlled HTTP producer captures, a pre-feature live-rig capture, and own-workload-identity Cloud Logging responses.
They are not one joint observation and do not establish a production week or a passing live proof.

## Controlled HTTP producers

`ts-waits.jsonl` keeps the eight JSON records emitted by the real TypeScript retry during a controlled HTTP run.
Its rows are success, refusal, cancellation and short finite-budget expiry.
The HTTP peer reported one attempt for its healthy control, two each for success, refusal and cancellation, and one for expiry.
The healthy control emitted no wait records.
The capture script imported the actual retry and client rather than copying their record writer.
The saved provenance identifies the source as the exact JSON lines copied from that completed process's tool output after its temporary job cache expired.

`go-waits.jsonl` keeps the six JSON records from `TestCaptureWaitProducer`, a temporary overlay test that called the actual bridge reporter against controlled HTTP peers.
Its rows are success, refusal and cancellation.
The capture reported one attempt for the healthy control and two for each observed wait.
The healthy control emitted no wait records.
Nonrecord output, including a local request URL, was removed.

Both files replace the random producer-instance identifier with `sample-ts` or `sample-go`.
The canonical public example claim, controlled session names, generation, operations, Unix times, elapsed times, phases and outcomes are unchanged.
Tests compose rows and move their start times into artificial reading windows while retaining the captured elapsed times.
The Go-prefix test adds a conventional Go logger date/time prefix to the captured JSON; that prefix was not present in the prefix-free controlled capture.

## Pre-feature live rig

`rig-daemon.txt` selects the two boot lines, a launch, its registration, two stops, a process death and a positive launch-failure counter from the daemon's text-handler log of a pre-feature live-rig smoke.
The selected source lines were 30, 41, 50, 84, 112, 256, 258 and 264.
The project, canonical claim, session and incarnation were replaced with public examples.
Addresses, socket and filesystem paths, error detail, agent identifier and unrelated boot fields were removed.
Times, boot IDs, launch generation, counter and delay are unchanged.
The source smoke failed an old controller-card assertion: these records are format evidence, not a successful daemon-wait proof.

## Logging envelopes

`logging-pages.json` reduces three consecutive real `entries:list` responses.
The first two responses each contained one daemon entry, and the third omitted `entries` but retained a nonempty `nextPageToken`.
The capture stopped there and is incomplete.
The separate real complete capture ended after two entries, but its query selected only two insert IDs in a narrow timestamp interval.
It did not cover a week or all relevant events.

The fixture retains payload kind/status, resource type, namespace/pod/container fields, controller labels, log name and receive/event timestamp shapes.
Project, namespace, pod, controller, insert IDs and page tokens are replaced with public examples.
Timestamps are moved to an artificial January date while retaining fractional precision and relative order.
Region, cluster, compute resource, revision, instance, sequence, attempt, credential category and other unrelated payload fields are removed.
Tests write request metadata around these response fixtures and separately exercise the narrowed complete-query case.

Historical ten-minute test lines are composed from the previous retry's notice and expiry templates with a fixed transport category and operation.
They are labelled historical-shape cases, not captured paired waits.
Contact/deadline, missing-record, replacement, charge-reset, pagination and week-boundary mutations are composed behavioral cases using the captured envelopes and the real producer field contracts.
No private infrastructure identifier, private issue key, secret, model transcript or raw private Logging payload is included.
