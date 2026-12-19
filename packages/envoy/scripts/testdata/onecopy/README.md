# Files of onecopy-scenario.sh

`cmd/listener/onecopy_scenario_test.go` and `internal/dispatch/api/onecopy_scenario_test.go` are the
test files `onecopy-scenario.sh` copies into a scratch copy of `packages/envoy`, laid out as the
module is. They are no test of this tree: Go and Gazelle skip `testdata`.

## Retained exchanges

`--capture` keeps the existing one-copy rows and appends a retained-exchange scenario on the same
real NATS server. The listener template reuses `senderLimitRig`, the actual registration and send
routes, and `apiAuth` with the existing broker-introspection stub and DPoP request helper.
This exercises the listener's authentication and project rules, not a production broker or a
separate deployed listener process. It uses no replacement envelope builder.

The edge admission list is `PRIV, SECOND`. All registration requests name session
`ses_onecopy_scoped` and use the same consumer epoch:

| Exchange | Token scope and projects | Requested topic | Required response |
| --- | --- | --- | --- |
| `named-granted` | named, `PRIV` | `notifications.dispatch.issue.PRIV.PRIV-1.comment.created` | 200 |
| `person-refused` | person, `SECOND` | the same `PRIV` topic | 403, `reason: topic_not_in_project`, naming that topic |
| `named-refused` | named, `PRIV` | `notifications.dispatch.issue.INFRA.INFRA-1.comment.created` | 403, `reason: topic_not_in_project`, naming that topic |
| `empty-refused` | person, no projects | the `PRIV` topic | 403, `reason: token_not_admitted` |
| `inactive-token` | inactive | the `PRIV` topic | 401, `code: BROKER_TOKEN_NOT_ACTIVE` |

The capture keeps each scope input, request body, HTTP status, response headers, decoded response
and original response bytes. These responses come from the running handlers; they are not fixture
answers supplied to the listener. The granted consumer must retain exactly the two forms of the
`PRIV` issue topic and the two forms of its own agent subject after all four refused requests.

The driver then sends one missing-project message through the existing listener-send attempt,
using the verified Dispatch principal. It reads the publication from core NATS, binds the
route-created session consumer, pulls the retained message and calls `AckSync`. The capture keeps
the consumer's state before and after, the delivered bytes, headers and subject, and both sequence
numbers. Delivery and acknowledgement must advance to consumer sequence 1 and the message's
nonzero stream sequence, with no pending message or acknowledgement left. The final stream read
must agree with the wire bytes, the delivered bytes and the consumer's acknowledged position.
Every attempt's core-NATS publication now includes its original bytes and headers, including a
duplicate publication that JetStream does not store.

`--compare` compares these fields as well as the original rows. Its explicit varying-field list is
`event_id`, `source_event_id`, `trace_id`, `issued_at`, `last_seen`, `envelope_id`, `updated_at` and
`stream_id`. Nonempty strings and numbers retain distinct shapes during normalization. Raw JSON
byte strings are compared after replacing only those field values; other whitespace, field names,
subjects, headers, refusal codes, reasons, project scopes, project lists and positions remain
significant. Each run must name one stream identity consistently in setup, registration, delivery
and the final read.

Baseline and head captures create separate streams. Normalizing their random identities permits
comparison of the exchanges; it does not prove an in-place stream or consumer upgrade.
The mixed-release rows and their changed-publication-ID controls are unchanged. Without
`--capture`, the driver does not run the added retained-exchange steps.

## Running the comparison

Run both captures from the updated driver checkout in a builds Job. `--tree` selects the product
code, while both runs use this checkout's templates. The baseline is
`71d0318a2a34c925d8b3ff10e1f964d9788e53d5`; the head must be the exact integrated commit.

```bash
bash packages/envoy/scripts/onecopy-scenario.sh --capture --tree "$BASE"
bash packages/envoy/scripts/onecopy-scenario.sh --capture --tree "$HEAD"
bash packages/envoy/scripts/onecopy-scenario.sh --compare "$BEFORE_CAPTURE" "$AFTER_CAPTURE"
bash packages/envoy/scripts/onecopy-scenario.test.sh "$BEFORE_CAPTURE" "$AFTER_CAPTURE"
```

Retain each complete log and extract its single `CAPTURE` line without changing the JSON.
For example:

```bash
jq -Rsc '
  split("\n") | map(select(startswith("CAPTURE ")) | ltrimstr("CAPTURE ") | fromjson)
  | if length == 1 then .[0] else error("expected exactly one CAPTURE line") end
' "$CAPTURE_LOG" >"$CAPTURE_JSON"
```

The comparator harness accepts the two extracted paths, or defaults to the committed fixtures.
It requires the scoped/refusal rows and a nonzero acknowledged position. Its controls change
captured output, not authored response fixtures: a refusal code or status, a caller's project
grant, a refused subject, refusal bytes, a consumer filter, an acknowledgement and delivery bytes
must each compare `DIFFERENT`. The existing renamed-field, stored-byte, header, position,
empty-ID, second-copy, stream-change and argument controls remain.

## Committed capture provenance

`capture-base.json` and `capture-head.json` are the unmodified JSON of the `CAPTURE` lines from
builds run `20261213T013907Z-6662d250a92c-fec9`, driven by
`6662d250a92cadbc441f6217667ab11a8bb78bb0`.
Both captures include the scoped/refusal exchanges and acknowledged delivery described above.
The comparison was `EQUAL`, and every captured-output mutation was detected.

| File | Product tree passed to `--capture --tree` |
| --- | --- |
| `capture-base.json` | `71d0318a2a34c925d8b3ff10e1f964d9788e53d5` |
| `capture-head.json` | `6662d250a92cadbc441f6217667ab11a8bb78bb0` |

They hold the runs' own ids, times, sessions and stream identities, and no private name.
