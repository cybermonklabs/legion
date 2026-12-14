# Side B of the Envoy delivery harness (`loadtest/envoyload/COUNTERS.md`)

This file is side B's half of the harness's interface; `README.md` in this directory is side A's.
Side B compares every series the delivery change and the traffic change add with the harness's own record (R9), runs the probe and its alerts in a run (R6), reads the stream census, and proves the JetStream API request accounting at its own head.
Other work reads this file before side B's code exists, so it says what each reader, writer, maker, check and record does, not that any of them ran.

- **The plan's decisions are named by their H-number.**
  H9 is the harness's own record, H10 the comparison, H10A the API requests, H10B the census, H10C the binding freshness, H11 the evaluator and the probe, and H12 the negative controls.
  R1 to R10 are the requirements of the harness's specification, as in the README.

- **The code of both changes is on this branch.**
  The README calls them the delivery change and the traffic change.
  "Literals and their sources", below, names for each literal this file uses where this head serves it.
  A literal this head does not serve is read from the compiled catalogue or from a real capture.
  This file never guesses one: where a literal is missing, its row names its source and says that it is absent at this head.

- **Every value the checks compare has a source outside the program that serves it.**
  The one exception is the approved reason values of the consumer restart counter ("The record and its one exception", below).

- **No fixture is called a real capture unless a real program wrote it.**
  Every field of side B's records comes from a real capture or from a recorded mutation of a hashed real capture, labelled derived.

## Interfaces side B adds through

Side A's code names no side B symbol.
Side B fills side A's registries and writes files of its own; it edits no side A file, no side A test file and no side A run file.

| Side A interface | Side B's addition | Side B's files |
| --- | --- | --- |
| The observer registry and the run file's `observers` field, `core` by default | The observer `counters`, which acts at the moments of side A's driver (`ObserverContext.Driver`, `LoadDriver.On`) and reads the run through its view (`DriverView`): once the servers serve, the taps, the stream reader and the binding reads start before any compared listener, all on the run's observer connection (`DriverView.ObserverConn`), none on a session's relay subject, since the send route's probe reads a relay subject no subscription holds as a stopped session (`cmd/listener/connection_probe.go`); then the baseline and phase scrapes of each running generation's `/metrics` (`DriverView.Metrics`) and its own scrape rounds every 10 seconds until the act before the end stop, each after a sample of the request tap and, in a round, after its reads of the registry of each session whose registrations a maker holds ("The oldest owed age", "The registry states"), the case or stops its knob names (the census and gauge cases only in runs of `h-v-recipients` and `h-v-traffic`, built from `DriverView.ReaderCases`, C0 started once the first generations answer and every other case once the producers stop; the stops on the run's probe control through `ProbeStarterOf`, P5's restarts timed by `DriverView.LastScrapes`), a read of the settle side A runs (`DriverView.Settle`), which it never stops itself, and the comparison record with every section its run makes (owed age, probe, alerts, minutes, role sends, census, API), which its finalizer returns as `FinalizerResult.Comparison`. It reads side A's record of the run (`DriverView.Record`, which the act before the end stop keeps for the finalizers, since the run abandons its sessions at the workload cut and a later read holds no frame, with `FinalizationInput.Load`), the relay frames among it, each frame each session's own subscription received (`DriverRecord.Arrivals`), the gaps of those subscriptions its stops, registrations and events show, and each session's registry state, which it builds from the record's registrations and stops with its own holds and registry reads ("The oldest owed age"); the servers' logs (`DriverView.ServerLogs`), the results folder (`DriverView.ResultsFolder`) and the workload cut the record holds (`FinalizationInput.WorkloadCutAt`); each part of the comparison that reads an input with no source is incomplete, and the record names the interface of side A that would give it where only side A can | `counters_observer.go`, `taps.go`, `ack_tap.go`, `delivery_tap.go`, `reply_tap.go`, `denial_logs.go`, `program_lifetimes.go`, `stream_reader.go`, `reads_binding.go`, `settle.go`, `census_evidence.go` |
| The maker registry of `events.go`, and its hooks before a kill and before a `SIGTERM` | The eight makers of side B's catalogue, the refusal makers and the kill fence | `events_counters.go`, `refusal_events.go` |
| The setup hooks of `workload.go` (`RegisterSetupHook`, `SetupContext`), which run once in every load run before any session starts | `plant_gap`'s setup, which returns at once in a run whose phases name no `plant_gap` | `events_counters.go` |
| The event bracket hooks of `events.go` (`RegisterEventBracketHook`), which run around every event `RunEvent` makes | The stream reader's readings just before and just after each event of a run of the observer `counters` whose stream reader reads, kept in the event's record | `stream_reader.go` |
| The run-file rule registry of `run.go`, and a run file's `knobs` | Side B's run rules and its knobs `census_case`, `gauge_case` and `probe_stops` ("Run rules of side B") | `run_rules_counters.go`; `api_proof_job.go` (the rule `api-accounting`) |
| The check, clause and copy-kind registries of `judge.go`, and `clauses.go` | The verdicts of side B's clauses; the copy kinds `own-moves`, `branch-none`, `zero-delivered`, `added-same` and `drop-move-kind`; the reader copies under `controls/` | `judge_counters.go`, `compare.go`, `receipts.go`, `binding.go`, `durables.go`, `api_cuts.go`, `api_compare.go`, `api_operations.go`, `api_proof.go`, `census_compare.go`, `binding_gauges.go`, `owed_age.go` |
| The executor registry and the external-test primitive (README, "External tests") | The executor `api_accounting` and its finalizer `api_accounting.proof` | `api_proof_job.go` |
| The finalizer hook of `results.go` | The counters observer's finalizers, in order: the never-relayed admission (`counters.never_relayed`), the comparison of every shutdown `relay_end` (`counters.shutdown_relay_end`, `ShutdownRelayEndFinalizer`) and the comparison writer (`counters.comparison`), after every `process_output` manifest and before the one `results.json` | `counters_observer.go`, `r7_evidence.go`, `receipts.go` |
| The object `comparison` of `results.json`, an extension object | The field contract of "The comparison record" and its schema; the comparison writer sets the object once the record validates against the schema | `counters_observer.go`, `testdata/comparison-v1.schema.json` |
| None | The API proof record and the compiled API catalogue | `testdata/api-proof-v1.schema.json`, `testdata/api-catalogue-v1.schema.json` |
| The run's probe control (`ProbeControl`, `EventContext.Probe`), which starts and kills the probe's generations | The probe's control client (`ProbeControlClient`), its stops, whose processes are the control's generations (`ProbeStarterOf`), and its paced clock (H11) | `probe_control.go`, `probe_clock.go` |
| None | The captures and their first readers | `capture.sh`, `capture_contract_test.go`, `transport_errors_capture_test.go`, `listener_log.go`, `listener_control.go`, `testdata/captured/head-<sha>/`, `baseline-<sha>/`, `contract-<head>/`, `transport-errors/` |
| None | The census reader cases and the binding gauge cases | `census_cases.go`, `binding_gauge_cases.go` |

Side B's tests are side B test files.
Side B runs side A's event schedule in run files of its own, `runs/h-v-events-counters.yaml` and `runs/controls/events-count-at-send.yaml`, each with the check `h-v-events` and the observers `core,counters`; side A's `runs/h-v-events.yaml` and `runs/h-v-events-count-at-send.yaml` stay side A's runs of `h-v-event-faults`, and `TestSideBsEventRunsRepeatSideAsSchedule` holds each pair to one schedule, every field but `checks`, `observers`, `must_pass` and `expect_fail` the same.
Side A's runner refuses an unknown observer rather than omit it.
Side B's counter, recipient, traffic and probe run files select `core,counters` themselves.

Side B also changes code of the two changes, behind tags and in patches, never in a normal build: the observation gate `relay-before-first-start`, the barriers `registration-before-confirm` and `relay-after-exit-before-done`, the read-only report `recipient-row-observed`, the binding report's generation, the refusal faults `cmd/listener/fault_refusal_<cause>.go`, the test-only API proof export of `cmd/dispatch` and `internal/bus/jsapi_catalogue_capture_test.go`.
The normal listener refuses observation-only settings and serves no control route.
Side B also exports `webhook.ListedActions` (`internal/webhook/githubactions.go`), a copy of the action list, from which the series counts declare the `action` values of `envoy_webhook_deliveries_total`.
`internal/replyholdrelay` is the one response-hold core, extracted from `testnats.StartReplyHoldRelay`, whose testing wrapper keeps its signature.

## Literals and their sources

Side B's readers bind to the names in the code at their head, never to a name this file gives.
This table is what this head holds; the forward merge rechecks every row.

| Literal | Value | Source at this head | Status at this head |
| --- | --- | --- | --- |
| Relay log record message and events | message `session relay record`; field `event`: `bind`, `relay_start`, `run_replaced`, `consumer_recreated`, `forget`, `relay_end` | `cmd/listener/relay_log.go`; `docs/architecture.md`, "Relay log records" | served |
| Relay log setting | `ENVOY_RELAY_LOG=1`; unset, empty or `0` writes no record, and any other value is refused at the start | `internal/config/config.go`, `parseRelayLog`; `cmd/listener/relay_log.go`, `newRelayLog` | served |
| Relay log fields and causes | "The relay log records", below | `cmd/listener/relay_log.go` | served |
| Missing-consumer line | `session relay paused: the session has no consumer; its next registration creates one`, with `session_id` | `cmd/listener/session_relay.go`, `sessionRelays.restartFailed` | served |
| Ownership line | `session relays follow the durable binding`, with `relaying` | `cmd/listener/session_relay.go`, `sessionRelays.setOwned` | served |
| Observation control routes of the listener | `POST /test/holds`, `GET /test/holds`, `POST /test/holds/{id}/release`, `GET /test/events?after=N&wait=D`, `GET /test/clock`, `POST /test/clock`, `GET /test/census`, `GET /test/metric-clock`, `POST /test/metric-clock`, `POST /test/binding-probe`, `POST /test/gates/relay-before-first-start`, `GET /test/gates/relay-before-first-start`, `POST /test/gates/relay-before-first-start/discard`, `GET /test/recipient-row-observed?session_id=S&subject=T`, `POST /test/jsapi`, `POST /test/publications`, under the build tag `envoy_observation_test`, on the loopback address `ENVOY_OBSERVATION_ADDR`; `ENVOY_OBSERVATION_HOLD` holds process barriers from the start | `cmd/listener/observation_hooks_control.go` (`observationRoutes`, `bindingObservationRoutes`, `startGateObservationRoutes`, `recipientRowObservationRoutes`), `cmd/listener/observation_api_control.go`, `cmd/listener/observation_publications_control.go`; client `internal/listenertest/control.go` (`Arm`, `Holds`, `Release`, `Events`, `Await`, `Clock`, `Advance`, `SetClock`, `CensusRecord`, `MetricClock`, `AdvanceMetricClock`, `ProbeBinding`, `ArmStartHolds`, `StartHolds`, `DiscardStartHolds`, `RecipientRowObserved`), `internal/listenertest/jsapi_control.go` (`API`), `internal/listenertest/publications_control.go` (`Publication`) | served |
| Barriers | `relay-before-restart`, `relay-after-restart-before-pull`, `relay-before-pull`, `relay-before-move-heard`, `listener-before-bind`, `listener-before-health-check`, `listener-before-ownership-drain`, `relay-start-after-judgment-before-record`, `census-before-fetch`, `census-before-commit`, `census-after-commit`, `census-after-start`, `floor-before-commit`, `floor-after-commit-before-publish`, `floor-after-publish`, `registration-after-mark-before-entry-write`, `registration-before-confirm`, `relay-after-exit-before-done`, `api-attempt-recorded`, `api-answer-before-accounting`, `api-raw-refusal-before-accounting`, `api-cut-copied`, `api-startup-requests-complete`, `api-periodic-before-work`, `api-operation-settled`, `api-reset-request-parked`, `api-reset-before-accounting`, `consumer-names-before-page`, `consumer-names-after-failure`; the gate `relay-before-first-start` is no barrier and is not in the list | `internal/listenertest/control.go`, `Barriers` and `GateRelayBeforeFirstStart`, with the API and consumer-names names in `internal/listenertest/jsapi_control.go`; the listener's `observationBarrierNames` and `processBarrier` in `cmd/listener/observation_barriers.go`, with `cmd/listener/observation_api.go` | served |
| Control event kinds and census batch ends | `reached`, `released`, `canceled`, `loop-pass`, `stop-all`, `gain-start`, `pull-request`, `passed`, `census-batch-settled`, `run-exit`, `bind-holder-read`, `binding-read-settled`, `binding-probe-returned`, `start-held`, `api-reset-request-arrived`, `api-reset-request-parked`, `api-reset-request-hook-returned`, `api-native-call-settled`, `publication-context-ended`; ends `acknowledged`, `dropped-at-pin-check`, `dropped-at-refused-commit`, `recorded-in-new-count`, `left-unacknowledged` | `internal/listenertest/control.go`, `internal/listenertest/jsapi_control.go`, `internal/listenertest/publications_control.go`; `cmd/listener/observation_barriers.go`, `cmd/listener/observation_api_control.go`, `cmd/listener/observation_publications_control.go` | served |
| Census record | bucket `envoy_census`, key `census/frontier`; JSON fields `version`, `key`, `stream`, `nonce`, `baseline_sequence`, `baseline_written_at`, `frontier`, `awaited` (at most 256), `uncounted`; a nonce is 26 characters of RFC 4648 base32 | `internal/censusstate/records.go`; `internal/bus/stream.go`, `CensusBucket` | served |
| Tagged census read | `GET /test/census`: `served`, `epoch`, `bucket` (the creation time of the bucket's stream), `record` with `revision`, `nonce`, `stream`, `baseline_sequence`, `baseline_written_at`, `frontier`, `awaited`, `uncounted` | `cmd/listener/observation_hooks_control.go`, `observedCensusRecord` | served by the observation build alone |
| Census series | `envoy_stream_messages_uncounted_total`, `envoy_stream_census_baseline_sequence`, `envoy_stream_census_baseline_timestamp_seconds`, `envoy_stream_census_resets_total`, `envoy_stream_census_pending`, `envoy_stream_census_list_reads_total`, `envoy_stream_messages_stored_total{family}`, `envoy_stream_message_recipients{family,kind}` (histogram), `envoy_stream_message_recipients_max{family,kind}`, `envoy_stream_message_size_bytes{family}` (histogram), `envoy_stream_message_size_bytes_max{family}` | `internal/censusstate/series.go`; `cmd/listener/stream_census.go`; `internal/listenertest/census.go`; `docs/architecture.md`, "Delivery and traffic series"; `testdata/captured/evaluator-head.metrics` | served |
| Census durable | `envoy-stream-census` | `internal/bus/census.go`, `CensusDurable`; the HELP line of `envoy_stream_census_pending` in `testdata/captured/evaluator-head.metrics` | served |
| Notification subject families | `agent`, `dispatch`, `github`, `slack`, `legion`, `ghostwispr`, `whatsapp`, `team`, `envoy_exceptions`, `envoy_kept`, `envoy_resume`, `envoy_takeover`, `other` | `internal/bus/families.go`, `SubjectFamilies` | served |
| Recipient kinds | `session`, `role`, `service_durable`, `other` (never observed) | `cmd/listener/stream_census.go`; `docs/architecture.md`; `testdata/captured/evaluator-head.metrics` | served |
| Delivery series and their labels | `outcome`: `sent`, `received`, `done`, `nak`, `redelivered`, `refused`, `expired`, `dead_letter`, `gap`, `other`; `envoy_session_relay_moves_total{kind}`: `machine`, `binding`, `other`; `envoy_session_consumer_restarts_total{reason}`: `redeliver`, `lost`, `repair`, `other`; `envoy_session_delivery_owed_oldest_seconds{recipient_state}`: `live`, `unresponsive`, `other` | `docs/architecture.md`; `testdata/captured/evaluator-head.metrics` | served |
| Relay log process id | `process_id`: the lifetime id of `metrics.ProcessIdentity`, 32 hexadecimal digits, new at each process start; the API lifetime's four parts are the same id, part 0 its first 8 hexadecimal digits as an unsigned 32-bit number and part 3 its last 8 (`metrics.LifetimeParts`); the comparison gives a listener generation that wrote no relay log record the id its `/metrics` served, and names a generation whose served id is not its records' | `internal/metrics/process_identity.go` | served |
| Request recorder | `jsapitap.New(conn, prefixes...)`, `Counts`, `Subjects`, `Requests` (each `Request{Subject, Reply}` in receive order, a detached copy), `Flush`, `Close`; `Unattributed` is `unattributed`; pull requests are excluded | `internal/jsapitap/recorder.go` | served; the reply subject and `Requests` are side B's addition, which the request and reply taps read |
| Response-hold core | `replyholdrelay.Start(ctx, address, target, subject)` with `URL`, `Held`, `Release`, `Drop`, `Close`, on the one protocol relay `replyholdrelay.StartProtocol`; `testnats.StartReplyHoldRelay` is its testing wrapper with its signature kept | `internal/replyholdrelay`; `internal/testnats/reply_hold_relay.go` | served; side B uses the core only for G2 fault injection, never as a recording observer |
| Alert names | `envoy_registration_refused`, `envoy_session_without_consumer`, `envoy_session_consumer_restart`, `envoy_probe_delivery_overdue`, `envoy_probe_stopped` | `alerts/delivery.rules.yaml`; its render `alerts/delivery.rules.rendered.yaml`; `alertrules` (`Load`, `Parse`, `File.Render`, `Group.Marshal`); `alerts/README.md` | served |
| Probe series | `envoy_probe_last_send_timestamp_seconds`, `envoy_probe_oldest_unreceived_send_timestamp_seconds`, `envoy_probe_overdue_messages_total`, `envoy_probe_overdue_messages`, `envoy_probe_send_to_receipt_seconds`, `envoy_probe_send_to_receipt_seconds_max`, `envoy_probe_sends_total`, `envoy_probe_duplicate_receipts_total` | `cmd/envoy-probe/probe/series.go`; `cmd/envoy-probe/README.md`, "Series"; `cmd/envoy-probe/testdata/served-series.txt` | served; the probe's control routes `GET /test/clock`, `POST /test/clock`, `POST /test/sends`, `POST /test/holds`, `POST /test/holds/release`, `POST /test/holds/next` and `POST /test/role` are served by its observation build alone, on the loopback address `ENVOY_PROBE_CONTROL_ADDR` (`cmd/envoy-probe/clock_observation.go`) |
| The nine API series and their label names | "The nine API series", below | `internal/bus/jsapi.go`, `JetStreamAPIBank.Register`; `internal/metrics/process_identity.go` (`LifetimeIDMetric`, `LifetimeStartMetric`, `RegisterProcessLifetime`); `series` of `internal/bus/testdata/jetstream-api-catalogue.json`; `cmd/listener/testdata/served-series.txt` | served by each program that installs the bank: the listener (`cmd/listener/main.go`), Dispatch (`cmd/dispatch/startup_state.go`), envoy-mcp (`cmd/mcp/main.go`) and natstail (`cmd/natstail/main.go`) |
| API family label values | the 36 operations of the family table, each its own label value, then `other`, as "Origins, callers and families", below, lists them | `internal/bus/jsapi.go` (`apiFamilies`, `JetStreamAPIFamily`); `families` of `internal/bus/testdata/jetstream-api-catalogue.json`; `docs/architecture.md`, "JetStream API families and callers" | served |
| Raw-refusal cause values | `draining` (`ErrConnectionDraining`), `max_payload` (`ErrMaxPayload`), `reconnect_buffer` (`ErrReconnectBufExceeded`); the `cause` list ends in `other`, which no path counts | `internal/bus/jsapi.go` (`refusalCause`, `causeNames`); `raw_refusal_causes` of the compiled catalogue; `docs/architecture.md`, "JetStream API families and callers" | served |
| Ordinary `code` values | an ordinary reply's JSON `error.err_code`, one of the 227 codes 10002 to 10228 of the pinned nats-server v2.15.1's `server/errors.json`, `none` with no error object, and `other` outside the list; a `DIRECT.GET` reply's `Status` header alone: `404`, `408`, `412`, `413`, `500`, `none` with no header, `other` | `internal/bus/jsapi.go` (`jetStreamAPICodes`, `answerCode`, `replyCode`); `internal/bus/testdata/jetstream-error-codes-v2.15.1.json`; `codes` of the compiled catalogue | served |
| `envoy_jetstream_api_cut_valid` values | `1` for a valid cut; `0` for a cut that is not: a family's R + F above its A, an overflowed count, or a cut time before the lifetime's start | `internal/bus/jsapi.go` (`jetStreamCut.valid`, `JetStreamAPIBank.Register`); `cut_valid` of the compiled catalogue (`valid` 1, `invalid` 0) | served |
| Types of the five API series without `_total` | gauge, each of `envoy_jetstream_api_unresolved_balance`, `envoy_jetstream_api_cut_timestamp_seconds`, `envoy_jetstream_api_cut_valid`, `envoy_jetstream_api_lifetime_id` and `envoy_jetstream_api_lifetime_start_seconds` | `series` of the compiled catalogue; `cmd/listener/testdata/served-series.txt` | served |
| The traffic change's observation reports | the barrier `api-operation-settled`, the events `binding-read-settled` and `binding-probe-returned`, the metric clock (`GET /test/metric-clock`, `POST /test/metric-clock`), `POST /test/binding-probe`, and the probe's controls ("Probe series", above) | `cmd/listener/observation_api.go`; `cmd/listener/observation_hooks_control.go`, `bindingObservationRoutes`; `cmd/envoy-probe/clock_observation.go`; client `internal/listenertest/control.go` (`MetricClock`, `AdvanceMetricClock`, `ProbeBinding`) and `internal/listenertest/jsapi_control.go` | served by the observation builds alone; captured under `testdata/captured/contract-2999a369/` |
| `recipient-row-observed` | `GET /test/recipient-row-observed?session_id=S&subject=T`, read-only: `session_id`, `subject`, `row` (the interest copy's cached row), `row_sha256`, `known`, `known_topics`, `filter`, `left_out`, and for a subject `row_keeps`, `known_keeps` and `counted` | `cmd/listener/observation_hooks_control.go` (`observedRecipientRow`, `recipientRowObservationRoutes`); client `internal/listenertest/control.go`, `RecipientRowObserved` | served by the observation build alone |
| `registration-before-confirm` and `relay-before-first-start` | the barrier `registration-before-confirm`, at the start of a registration's confirm, held by session; the gate `relay-before-first-start`, armed by session ids, which refuses each attempt to make a new relay of a held session and reports it as `start-held`: its arm `POST /test/gates/relay-before-first-start` (`{"session_ids": [...]}`, 201), its report `GET /test/gates/relay-before-first-start`, its discard `POST /test/gates/relay-before-first-start/discard`, and its audit line `observation gate discarded` at the listener's stop | `cmd/listener/observation_barriers.go` (`barrierRegistrationBeforeConfirm`, `gateRelayBeforeFirstStart`, `startGateAuditLine`); `cmd/listener/observation_hooks_control.go` (`startGateObservationRoutes`, `auditStartGate`); client `internal/listenertest/control.go` (`BarrierRegistrationBeforeConfirm` through `Arm`, `GateRelayBeforeFirstStart`, `ArmStartHolds`, `StartHolds`, `DiscardStartHolds`, `EventStartHeld`) | served by the observation build alone |
| Role-send caller line | the INFO line `listener role send caller`, with `path` (`publish`, `send_mark`, `core_lane`), `caller_class` (`session`, `daemon`, `dispatch`, `service`, `shared_token`, `core_unverified`, `other`) and `caller`, once for each role send `envoy_role_sends_total` counts | `cmd/listener/census_series.go`, `censusSeries.roleSend`, called from `cmd/listener/api.go` and `cmd/listener/delivery.go` | served; captured in `testdata/captured/head-cc8799f4/listener-role-send.txt` |
| Traffic series | `envoy_relay_replies_total{word}` (`received`, `progress`, `done`, `nak`, `other`); `envoy_registrations_total{plugin,plugin_version,resume}`; `envoy_session_starts_total`; `envoy_session_ends_total{how}` (`clean_stop`, `reaped`, `other`); `envoy_session_deregistrations_total{result,caller}`; `envoy_session_topics` (histogram) and `envoy_session_topics_max`; `envoy_role_sends_total{path,caller}`; `envoy_live_sessions{plugin,plugin_version}`; `envoy_roles_held` | `cmd/listener/census_series.go`; `cmd/listener/delivery_outcomes.go`; `internal/session/lifecycle.go`; `docs/architecture.md`, "Delivery and traffic series"; `cmd/listener/testdata/served-series.txt` | served |
| The live-session and role gauges of a fresh contributing process | `envoy_live_sessions{plugin,plugin_version}` and `envoy_roles_held`, served only while the process holds the machine's binding with positive binding evidence under 90 s old on its metric clock, its session cache servable and the listener not stopping, and with no sample otherwise | `cmd/listener/census_series.go` (`bindingContributions`, `registerBindingContributions`); `cmd/listener/binding_metric_evidence.go` (`bindingEvidenceBound`, `metricFresh`); `docs/architecture.md`, "Registrations and live sessions" | served |
| The native proof test | `TestJetStreamRequestObservationsKeepTheirSourcesAndCuts` in `cmd/dispatch/jsapi_live_test.go`: its ten subtests `J1/coded_answers`, `J2/compound_and_concurrent`, `J3/listing_pages`, `J4/permission_sets`, `J5/local_refusals`, `J6/unclear_ends`, `J7/late_answer`, `J8/late_raw_refusal`, `J9/cuts_and_lifetimes` and `J10/every_reset_request`, and its counts-off subtest `J5_J6/counts_off`, which builds the observation listener with `-X github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off`; with `ENVOY_API_PROOF_DIR` set, side B's export writes `api-proof.jsonl` and each raw body beside it | `cmd/dispatch/jsapi_live_test.go`; the export `cmd/dispatch/jsapi_proof_export_test.go`; `internal/bus/jsapi_observation_control.go` | present; it fails, never skips, without `DISPATCH_TEST_DATABASE_URL` |
| Captures side B reads | `testdata/captured/taps/`, `transport-errors/`, `head-cc8799f4/`, `baseline-6cece6d2/`, `contract-2999a369/` | the spike Job (`taps/`); `TestCaptureTransportErrorObservations` (`transport-errors/`); side B's capture Jobs and their provenance in `testdata/captured/README.md` | committed; the contract capture's large raw metrics remain in its archive, with the two J9 restart cuts committed losslessly gzipped as the capture README states |

## The harness's own record (H9)

Each value a check compares comes from a source outside the program that serves the series.

| What the program counts | The harness's source |
| --- | --- |
| Frames sent, receipts, completions, naks, copies sent again, gaps, relay replies by word | Each simulated session's transcript: each frame with its `Envoy-Delivered`, `Envoy-Gap` and `Envoy-Stored-At` headers and its reply subject, each registration answer with its listener and its `gap`, and each reply the session sent. A first `received` or `done` counts through the relay's identity record that keeps its token, even after a forget; a later reply for the same message and relay adds nothing. The word count counts each session reply once by word, replies after a forget and after a relay's end included; a reply the edge wrote, marked `Envoy-Relay-Answer: withheld`, is excluded. |
| Refusals, expiries, dead letters | The events the harness made, with their HTTP answers: `registration_refusal`'s refusals, for `envoy_registrations_refused_total`; `relay_refusal`'s refused messages, for the `refused` outcome and `envoy_session_delivery_refusals_total` by reason, each message it stored that a relay refused and no session read a frame of, since the listener counts only a relay's first refusal of a message and a refused registration starts no relay, each reason no harness input causes counted 0 and listed as not exercised with its cause; `expire_kept_copies`'s kept copies whose window had ended when it sent the claim that ends them, and the dead letters the stream then stores for their sender; `dead_letters`' dead letters, stored for the sender of copies whose delivery mode the claimant does not take. |
| Receipts after a hand-over | The harness's first receipt of each stored message in each relay at or below that relay's boundary ("The split"). |
| Delivered (`received`), in every run | The sum over all relays of the harness's ordinary receipts. |
| Open receipts at each relay end, and the gauge of open receipts | Each relay's receipts, classed at each comparison time ("Open receipts"). |
| Moves of kind `machine` | The moves the harness caused and observed, each with its kind from the machine id and process id of the relay log records of the two relays. |
| Moves of kind `binding` | R1's rule applied to the bind records and the relay starts joined to them by `bind_id`, each record checked against the harness's reads ("Binding moves"); the harness's true, false and missed `binding` moves reported beside, not judged. |
| The move excess | The harness's sum of k − 1 over the pairs of a session and a stored message with an ordinary receipt ("The move excess"). |
| Frames waiting for a receipt | The transcripts and the harness's clock, at the scrape's time. |
| The age of the oldest owed message, by recipient state | By the rule the build serves ("The oldest owed age"): the framed rule's messages from the harness's own subscription on each session's deliver subject, which is each simulated session's own (side A's record of each frame it received, `DriverRecord.Arrivals`), joined to their relays by the relay log records, with the acknowledgement tap, the sessions' `done` replies and the stream reader's removals; the full rule's from the harness's own record of the messages each session is owed; each against the harness's clock at the driver's 10-second scrapes. The two recipients of `keep_owed_recipient`, one held unresponsive and one live that keeps its heartbeats, read every frame and answer none, so the messages owed to them stay owed until the settle. |
| Sessions without a consumer, consumer restarts | Each consumer the harness deleted (`restart_lost`, `repair_at_confirm`), with its delete's answer, its deleted advisory and whether the listener logged the missing-consumer line; each session consumer's creations after its first, from the servers' consumer advisories. |
| The lifecycle counts `envoy_sends_unresponsive_total`, `envoy_fanout_unresponsive_skipped_total`, `envoy_sessions_reaped_total` | The stated events the harness made: `sends_unresponsive`'s sends to a recipient the registry reads unresponsive, less their duplicates; `fanout_unresponsive`'s messages on the one topic such a recipient follows; the sessions `reap_sessions` silenced and then saw the registry read gone, with their consumers' `DELETED` advisories. |
| Recipients, stored size and stored identities by family and kind | An independent ordered stream consumer and deliberately scripted recipient sets; the stored-row exclusions and actual-subject positive controls of H10B; never a cloned eligibility function or a value derived from a metric. |
| Webhook deliveries by route, event, action and hook, body sizes, check observations | The replay's own record of each delivery it sent and its answer. |
| Registrations, resume points, plugins, versions, session starts and ends, topics, role sends; the live-session and role gauges | The harness's registration and role ledger and its credentials (`traffic_ledger.go`): the whole-run `DriverLedger.Registrations` and `Stops`, each registration's own request labels, resume presence and send and answer times, and each stop's `deleted` outcome. A registration counts against a listener generation's read in the settled cut only where its answer came before that read began; one sent after the read ended does not count; one that overlaps the read, an unanswered one that may have been admitted, or a stop with no outcome leaves its value incomplete, never zero. The settle pauses new registrations for each of its traffic scrapes (`DriverView.PauseRegistrations`), so its final read has no overlap. A clean stop counts only for `deleted: true`. The gauges also use positive bind and read events, the current process generation and subject, the owned and not-stopping state, and H10C's 90-second predicate. A stopped contribution is absent, not kept. |
| The log line of each role send that names its caller | The listener's stderr, kept as a file of its own, against the harness's record of each role send by caller class and path; the line's form is parsed from `captured/head-<sha>/listener-role-send.txt`. |
| API request attempts, answers and raw refusals, the cut metadata, native operation outcomes | H10A: cumulative independent Q, P and D samples, one native coherent cut per response, lifetime and host brackets; native operation results and settled reports in a table of their own; the own-head J1 to J10 proof for exact source, refusal and background-operation evidence. No wire-equality and no caller exemption. |
| JetStream API answers by operation, client and server (R10) | Side A's audit tally: the advisories on `$JS.EVENT.ADVISORY.API`, against each server's `/varz` `jetstream.stats.api.total`. |
| Logical publishes, their stored records and retries | A subscriber to the stream's subjects that sees each publish attempt with its reply prefix and message id, and the stream's stored sequences. |
| Service-durable acknowledgements and terminal ends | A subscriber to `$JS.ACK.ENVOY_NOTIFICATIONS.>` that counts each `+ACK` and `+TERM` by durable, and the servers' `MAX_DELIVERIES` and `MSG_TERMINATED` advisories; Dispatch's give-ups by the head-write failures the harness made. The same subscriber gives the open receipts each session consumer's `+ACK`, `+WPI` and `-NAK`. |
| Messages a floor passed, its floor position, the service durables' uncounted totals | Stand-in durables the harness makes under the daemon's and the OSS Verify Job's names and acknowledges itself; the stored messages that match each filter between two floor reads; a purge between two reads for `uncounted`. |
| Each service durable's floor position | The consumer's `ack_floor.stream_seq` from the harness's own consumer-info read at the same settle point. |
| The committed census U, its baseline and the census backlog | H10B's independent stored and removal identities, the committed frontier, awaited list and nonce, the baseline sequence and writer time, and current-incarnation snapshots; the backlog against an independent consumer-info `num_pending` plus `num_ack_pending` at its own sample time, the sum the listener serves (`cmd/listener/census_frontier.go`, `setPending`). |
| The census reset counter | H10B's process-local increments: exactly one winner after a record-only loss with a surviving census consumer, none after a full erasure. |
| Dispatch's give-ups after `headWriteMaxDeliveries` | The head-write failures the harness makes, counted per envelope. |
| The probe's series | The probe's own output lines; a counting HTTP proxy in front of `ENVOY_PROBE_LISTENER_URL` that records each send and its answer for both of the probe's identities; a subscriber to the probe's relay replies; the frames on the probe session's deliver subject, which carry the stored sequence and the reply token; the harness's clock. |

### The API observation boundary

A denied publish has no JetStream JSON reply, so an API subscriber alone cannot observe it (`internal/bus/stored.go`, `requestConfirmed`; `internal/bus/refusal_reads.go`, `ErrPublishDenied`).
The servers' own error logs observe a denied API attempt: nats-server v2.15.3 writes one `Publish Violation - Subject` line for each protocol refusal (`server/client.go`, `pubPermissionViolation`), with the connection's account, user and name (`processConnect`, `format`, `Errorf`).

- **Each measured process generation has a NATS user and an inbox prefix of its own on every measured connection**, set before its first request, so the servers' logs name even a short-lived fixed-name connection.
  `/connz` is more evidence, never the only map.

- **A denial is keyed by server identity, server-process generation and log byte offset.**
  A connection id alone is never globally unique.
  Collecting the same log span twice counts its denials once; two identical lines at different offsets are two denials.

- **The ordered log parts keep their offsets and hashes, process restarts included.**
  A missing part, an unattributed denial or an incomplete program map fails the comparison.

- **No transparent TCP observer is used.**
  A client may reconnect to any peer, so the recorder subscribes through the cluster and the collector reads the logs of all three servers; a capture gap at a reconnect fails, never omits.

- **An observer connection has a known harness identity and prefix**, is listed in the program map and is excluded from every program's comparison by that identity.
  No unknown connection is labelled the harness's to make attribution pass.

That a plain subscriber gets a copy of `$JS.API` requests, of `$JS.ACK` acknowledgements, of advisories, of stored messages with their headers, and of answers and pull deliveries on another connection's inbox is an inference that the spike Job's captures prove first, each read by a test of its own.

## The comparison (H10)

This is the rule of `h-v-counters`, `h-v-recipients`, `h-v-traffic` and `h-v-probe`, and of the move pass of `h-v-events`, coded once in `compare.go` and judged by `loadgen envoy-judge`.

### The series compared

Every series that a program of the build under test serves at the end of a run, read from its `/metrics`, that the same program of the baseline build does not serve, and the three lifecycle counts `envoy_sends_unresponsive_total`, `envoy_fanout_unresponsive_skipped_total` and `envoy_sessions_reaped_total`.
The baseline build is the commit `commit: baseline` resolves to (README, "Builds"), recorded with the run.
`before_counters: true` marks a build before the delivery change.
The baseline run makes no receipt comparison.

The inventory also holds every series of the merged Delivery and traffic catalogue, even where the baseline already served it or a label or meaning changed: baseline subtraction finds extra rows and removes none.
It holds all nine API series and the census baseline, reset and gauge series even where they are unchanged or zero.

A run's supplied baseline families are authoritative for each program, an empty list included.
A head-only run starts no baseline generation, so for a program with no supplied entry the comparator reads the real end-of-run capture of the baseline commit `6cece6d2`: `testdata/captured/baseline-6cece6d2/metrics/bl0a-end.prom` for the listener and `bdispatch-end.prom` for Dispatch's server mode (provenance in `testdata/captured/README.md`).
A TYPE declaration names a family even where a sparse counter had no sample; these files give family membership only, never an expected count.
The listener's `envoy_ci_legacy_records_held` is also a baseline family, registered only where the GitHub webhook route is mounted (`cmd/listener/main.go` at the baseline commit), which the captured baseline did not mount; it holds on that no-supplied-entry path alone.
Inventory lookup comes before the baseline exclusion, so a catalogue or lifecycle row keeps its harness source, class and verdict where the baseline served its family, and every other unknown served family still fails for having no row.
`envoy_messages_received_total{source,topic_prefix}` is one of these baseline families: it has no numerical row, and its labels stay under the cardinality reader.
`envoy_listener_wakes_without_project_total{kind,cause}` is served from `main` since its project-wake change, not from either change: the baseline at a head that holds that change serves it, so it has no numerical row, and its fixed `kind` and `cause` values stay under the cardinality reader.
The listener's `envoy_kv_buckets_missing` (from `main`'s change that no listener creates a bucket it copies) and Dispatch's `envoy_dispatch_nats_stream_missing{stream}` (from `main`'s change that the server owns no stream of the bus) are the same: the baseline that `commit: baseline` resolves to holds both changes and serves both, the captured baseline `6cece6d2` predates them, so neither has a numerical row and each is exempt with that reason (`ServedSeriesExemptions`).

### Exercised

A series, one name with one set of label values, is exercised when its value at the final settled scrape differs from its value at the baseline scrape, taken after the programs start and before any load.
A gauge is also exercised when any of the driver's 10-second scrapes reads it above zero.

### Tolerances

| Class | Tolerance |
| --- | --- |
| `ordinary-counter` | within 1% |
| `receipt-end-bound`, `open-gauge-bound` | the lower and the upper bound each within 1%, at each end |
| `time-gauge` (times) | within 2 s, at its 10-second sample |
| `owed-age` | `envoy_session_delivery_owed_oldest_seconds` of `live` and `unresponsive`: each 10-second sample the rule of the build compares within 2 s of its range, or of its expected age ("The oldest owed age"); a row with no compared sample is incomplete; `other`, no recipient state, within 2 s of 0 |
| `count-gauge` (frames waiting for a receipt; H10C's live-session and role counts of fresh contributing processes) | within 1% |
| `ack-floor-position` | equal to the independent consumer-info floor at the same settle point |
| `presence-backlog-bound` | `envoy_session_delivery_presence_backlog`: exactly 0 while the harness's stream read at the scrape's time shows no deleted message (`num_deleted` 0); otherwise from 0 to the owed messages at or above the stream's first sequence, since the presence observer reads at most 256 of them each cycle and the rest wait ("The presence observer" of `docs/architecture.md`); a missing stream read is incomplete |
| `scripted-maximum` | exactly the scripted maximum, read within 30 s of its scripted observation, while it is still inside `maxWindowBuild`'s two-minute window, and before the profile phase starts; an expired final scrape never stands in |
| `histogram-count-sum` | count and sum each within 1% |
| `histogram-bucket` | each bucket within 1 observation |
| `committed-maximum` | the service-durable committed totals and U: the largest value across the listeners of one segment, never the sum |
| `census-committed`, `census-history` | H10B's exact rules |
| `binding-fresh-contribution` | H10C's exact rules; the count itself within 1% |
| `request-outside-cumulative`, `endpoint-interval`, `derived-bank-identity`, `reader-validated-metadata`, `native-operation-event`, `own-head-j-source-proof` | H10A's classes ("Comparator classes") |
| `no-outside-count` | the approved reason values of `envoy_session_consumer_restarts_total` alone |

The reader cases' identity, reset, erasure and freshness properties are exact; normal-load tolerances stay as above.
`TestTheComparatorJudgesEachClassOfItsTolerance` has a row at and beyond each bound, the count gauge, the floor position and the 30-second maximum read among them.

### Settle, then compare

- **The fence.**
  Stop the workload at the recorded fence and drain the live work before it.
  Intentionally absent work stays outstanding: a session the run silenced is absent from the moment it stops answering until the settle (state table "Settle", S2).

- **The census.**
  Census completion needs H10B's committed identity, awaited-list and nonce evidence and current baseline snapshots: the served U and baseline equal to the committed record on a normal build, and the control's incarnation and nonce only on a tagged build.
  A frontier or a quiet stream alone is never completion.

- **The paired cut.**
  Non-API classes keep the normal paired cut of the taps around a scrape (S3, S5).

- **The API fields.**
  They use H10A's coherent responses, the outside sample taken before each cut and the completed sample after it, with no wait for background API silence.

- **A bound without its evidence** fails the phase as incomplete (S4).

| Row | State | Event | After |
| --- | --- | --- | --- |
| S1 | generating | the phase ends | record the fence; stop the generators; settling |
| S2 | settling | live work before the fence remains | keep draining; known intentionally absent work does not block |
| S3 | settling | census at the fence, the needed consumer-list read complete, the taps flushed, no relevant event between the paired snapshots around the scrape | compare at this recorded cut |
| S4 | settling | the bound passes or a required read is missing | failed with its reason; no numerical pass |
| S5 | scrape in progress | a relevant event enters between the tap snapshots | discard this cut and try another within the same bound |

`TestTheComparisonWaitsForTheRunToSettle` adds two rows: a normal response with U and both baseline gauges and no nonce or control route, which passes when it equals the harness's committed-record read and holds S3 to failure at the bound when it is stale, lower or different; and a tagged response whose control names the current incarnation and nonce, which passes with the correct committed identity and holds the case when that evidence is stale or missing.

### Consumer restart reasons

- **The sum.**
  `envoy_session_consumer_restarts_total` summed over every `reason` against the restarts the harness reads at its servers, each session consumer's creations after its first from the consumer advisories, within 1%.

- **`lost` alone.**
  Compared in the first phase of `runs/h-v-counters.yaml`, before any session is silenced, where only `restart_lost` makes restarts; it grows by the restarts the harness made, within 1%.

- **`repair` alone.**
  Compared in `runs/h-v-counters-repair.yaml`, where only `repair_at_confirm` makes restarts; within 1%.

- **`redeliver`.**
  Marked `no-outside-count`, with its measured value and its reason.
  A `redeliver` restart moves neither `lost` nor `repair` on a correct build, so a window needs no condition on paused relays; `runs/controls/counters-redeliver-as-lost.yaml` proves a build that counts one as `lost` fails.

### The oldest owed age

`owed_age.go` compares `envoy_session_delivery_owed_oldest_seconds{recipient_state}` by the rule the build under test serves, at each of the driver's 10-second scrapes, and fills `comparison.owed_age`.
The served value of a sample is the maximum across the listener processes that have not ended, as the series' aggregation is; the edge listener's value is listed, left out of it, and no run places a consumer-delivery session on the edge listener.
A process that has not ended with no scrape in the round, or no value of the state, leaves the sample not compared.

- **Which rule.**
  The listener's served-series list at the build's commit, `cmd/listener/testdata/served-series.txt`, chooses it: a list that holds the counter of the gauge's reads by result, which the build's `docs/architecture.md` names, serves the full gauge (`full`); a list that holds the gauge and not that counter, as this head's does, serves the framed gauge (`framed`).
  The listener's metrics confirm the choice: under the full gauge a scrape serves the read counter, since it appears after the first read; under the framed gauge the scrapes serve the gauge and no read counter.
  A list that cannot be read, holds neither, or that the metrics disagree with, or a run with no scrape to confirm it, is `not_compared`, every sample listed with the reason, and never compared by the framed rule.
  `comparison.owed_age.build` gives the commit, the series that chose the rule, the rule, and the read counter and read deadline the docs give.

- **The framed gauge.**
  It ages the messages a running relay sent and has not seen completed, from each message's stored time.
  The harness keys each message by its relay, session, stream identity and stored sequence, across every frame of it: a frame the harness's own subscription on the session's deliver subject took, with its `Envoy-Stream-Id`, `Envoy-Stream-Seq` and `Envoy-Stored-At` headers.
  That subscription is the session's own: side A's record of each relay frame each simulated session's subscription received, on its arrival and before the session's answer policy, the admission filter or an absent session's drop (`DriverRecord.Arrivals`), which the observer reads at its finalization.
  The harness opens no subscription of its own on a relay subject: the send route's probe reads a relay subject no subscription holds as a stopped session (`cmd/listener/connection_probe.go`), so another subscriber would change what the run measures.
  A frame is given the relay live, at its arrival, in the process whose connection subscribes its reply inbox, as receipts are given theirs, its reply subject being the one the session's transcript of that frame holds; a frame no transcript holds, an absent session's or one the admission filter rejected, is given the one relay of its session live then at any listener.
  A frame to an absent recipient is sent though the session reads nothing.
  An acknowledgement of any of its frames (`+ACK`, `+NXT`, `+TERM`), joined by the acknowledgement tap to the relay live in the process that pulled the delivery, takes the message out of both ends, since the relay takes the `done` before it acknowledges; a `done` on any of its frames takes it out of the low end; a removal the stream reader observed takes it out of the low end at once and leaves it in the high end while its relay runs; the relay's end takes it out of both.
  The low end is the age of the oldest such message of a relay that has not ended with no `done`, no removal and no acknowledgement; the high end the oldest with no acknowledgement; each of a session's messages counts under its registry state, `live` as `live` and any other state as `unresponsive`.
  The gauge lies within the range, each end widened by 2 seconds.
  After a gap in the harness's subscription, or a reconnect of a listener's connection, no sample from the gap's start on is compared while a relay that ran during it, of that listener for a reconnect, has not ended; a `done` that answers a frame the subscription did not take, an acknowledgement the tap cannot join, a frame no relay takes, and a session whose registry state is unknown each leave the sample not compared while its relay runs.
  A session whose connection the driver closed holds no subscription, so a frame sent to it then is counted nowhere: that is a gap of its own subscription, from a moment its connection was still open or already closed to one by which its next connection had subscribed, or to the record's time.
  Side A's record gives each: a stop in a phase's `session_stops`, from its delete's answer, after which the stop closes the connection, to the session's next registration, which its next start sends once it subscribed; a move, two registrations of the session in a row at two listener generations, from the first's answer to the second's; each session `reconnect` or `resume_session` acted on, from the event's start to its end; the target of `paused_former_holder` or `expired_or_restored_stream`, from its act to its reconnect (`fault_act`); and `kill_nats_server` or `role_holder_kill`, which name no session, a gap of every session's subscription from its start.
  A gap of one session's subscription reaches only that session's relays.
  After a deliberate close and re-subscription, a relay started by the later registration did not run during the gap.
  A slow-consumer error, disconnect, reconnect or positive dropped-frame count in `DriverRecord.ConnectionGaps` and `SubscriptionDrops` is instead a connection-loss gap, including relays started by a registration during it.
  A disconnect caused by the driver's recorded stop stays a deliberate-close gap.
  A dropped count has no individual loss time, so its gap starts at the session's first known subscription boundary.
  The comparison record sets `connection_losses_observed` true and retains the raw connection gaps and drop counts beside `subscription_gaps`.

- **The full gauge.**
  It ages the oldest message Envoy owes a live or an unresponsive session, sent or not, from the harness's own record of the messages each session is owed; a gone session adds nothing.
  With D the read deadline the build's docs give, S1 a sample and S0 the one before it, S1 is compared only where each listener process that has not ended, the edge listener aside, counted at least one complete read and no incomplete read between them by the read counter, and the harness's oldest owed message of the state was one message from S0 less D through S1, with no session that owed a message changing its registry state in that time.
  There the gauge is that message's age at S1's scrapes, within 2 seconds.
  Where the docs give no deadline, no sample is compared, and the record says why.

- **The registry states.**
  Side A's driver keeps no registry state of a session, so side B builds each session's from the run's record, its own holds of the sessions' registrations and its own reads of the held sessions' registries (`sessionStatesOf`).
  A session is `live` from each registration its listener accepted (status 200; `DriverView.Record`'s `Registrations` and each phase's `registration_transcripts`) while the driver keeps registering it; a stop in a phase's `session_stops` ends that at its start, and the session is `gone` from its delete's answer only where the listener answered `deleted: true`; a delete that kept the registration, or whose outcome is unknown, leaves the state unknown.
  Each hold of a session's registrations (`MakerSessions.HoldRegistrations`) is kept, its start and its release on the session driver's clock, in the run's book of holds, which the observer `counters` keeps from its start to its stop (`keepRegistrationHolds`); from a hold's start the session's state is unknown until one of the observer's reads of its registry names one.
  At each of its 10-second rounds, before the round's scrape, the observer reads the registry of each session under a hold (`GET /v1/registry/<session id>?include=unresponsive`, as `readRegistry` reads it) at the listener generation the session registers with, the one that answered its last accepted registration, and keeps each read with the host's readings just before and after it and its answer; a 200 names `live` or `unresponsive`, and a 404 names `gone`.
  The state a read named holds from the read's end until the next read, stop or hold, or the session's next accepted registration; a read that names no state, or gets no answer, leaves the state unknown from its end, and a hold's release changes nothing until the session's next registration.
  A moment no span covers is unknown, and a sample that needs a session's state then is not compared.
  The comparison writer's record lists each hold under `registration_holds` and each read under `registry_reads`.
  Each read is a request of the harness's own: the listener counts it in `envoy_listener_requests_total` under `path` `/v1/registry/`, and the JetStream API requests the listener makes to answer it are the listener's own, which the request tap and the listener's bank both count.
  No comparison row gives a harness count of `envoy_listener_requests_total`, since the baseline build serves it; its one reader, the series counts, takes `/v1/registry/` as a `path` the harness offered in each phase in which the observer read a registry, beside the values side A's drivers offered (`ownRequestsOffered`).

- **Enough evidence.**
  `counters.owed-age` reads each sample again from its values: a compared sample outside its range fails.
  `h-v-counters` needs at least 5 compared samples of each of `live` and `unresponsive`, each with a nonzero expected age, and under the framed rule each with both ends of its range at one message; the clause fails below it, and a comparison of zero with zero is no evidence.
  So `h-v-counters` keeps the subscriptions of its two `keep_owed_recipient` recipients open for the whole time their samples need, and its schedule, and that of each control that repeats it, leaves at least 5 of the 10-second rounds for each state in which the recipient owes its messages, the unresponsive one has not reached its gone horizon (`ENVOY_SESSION_GONE_HORIZON`, at which the reaper deletes it), and no stop, move, reconnect or server kill of the schedule rules the round out under the gap rule (`TestEachCountersScheduleLeavesFiveOwedSamplesOfEachState`).
  Other checks compare each sample, and `comparison.owed_age.counts` gives the count of each state.

- **The control.**
  `controls/h-v-counters-owed-age-plus-thirty.patch` adds 30 seconds to the gauge on the path the build's rule selects, the framed rule's at this head.
  In its run, `runs/controls/counters-values-owed-age-plus-thirty.yaml`, the record must show at least one compared sample with a message owed whose served value the change moved above its range: then `counters.owed-age` fails; a record that moved none reads it incomplete, and the control fails as a control.

### The relay log records

Each record is one INFO line whose `msg` is `session relay record`, with an `event` field, the logger's `machine_id`, and `process_id` after `event`.
A relay's records carry `session_id`, `relay_id` and `run_id`; a bind record carries `bind_id`.
The driver sets `ENVOY_RELAY_LOG=1` for every listener of a build with `before_counters: false` and keeps each listener's output as a file of its own (README, "Process output").
`listener_log.go` reads the records, the missing-consumer line and the observation control's address (`observation control listening`, its `addr`) from each listener generation's whole output, and binds to the names in the code at its head.
Its tests read every listener log of the head capture, `captured/head-<sha>/processes/`, `listener-relay-events/` and `binding-never-relayed/`: the relay-events steps ran on the listeners under `processes/`, and only the unarmed run of `binding-never-relayed/` holds a `relay_start` of cause `cache`.

| `event` | Written when | Fields side B reads |
| --- | --- | --- |
| `bind` | each successful bind or rebind of the machine's binding, before its gain reaches the relay loop | `bind_id`; `branch`: `holder`, `same` or `none`; `holder_push_bound`, `holder_deliver_subject`, `holder_created` where the durable's info answer named them; `deliver_subject`; `process_start`; `read_at`; `read_at_source`: `consumer_info` or `stream_info` |
| `relay_start` | the relay's first successful consumer start | `cause`: `binding`, `registration`, `cache` or `other`; `last_seq`; `move_kind`: `machine`, `binding` or `none`; for a start a gain made, `bind_id`, `consumer_created`, `consumer_delivered`, `move_counted` |
| `run_replaced` | a new run replaces a run of the same relay | `cause`: `new_epoch`, `resumed_after_end`, `returning` or `other` |
| `consumer_recreated` | a successful start recreates the consumer | `last_seq`, `boundary` |
| `forget` | a run forgets its frames | `cause`: `pause`, `pull_end`, `hand_over` or `other`; `stream_seqs` |
| `relay_end` | the relay finisher ends the relay | `cause`: `not_ours`, `session_gone`, `binding_lost`, `listener_stopping` or `other`; `open_receipts` |

`process_start` and `read_at` are on the server's clock.
A reconnect's new pass writes no record, and a run canceled before any successful start writes neither a start nor an end.

### A relay and its boundary

A relay lasts from the run that takes the session until the session is no longer that listener's to relay: it moves, the process loses the machine's binding, the session is gone, or the listener stops.
A reconnect, a receipt pause or a retry is a new pass of the same run, and a run that `sessionRelays.apply` replaces stays in the same relay: neither counts a second receipt or a move, and a replaced run ends no relay and has no open receipts.
The harness takes each relay from its records' `relay_id`.
Its boundary is the highest `last_seq` its `relay_start` and `consumer_recreated` records report so far.
A receipt belongs to the relay live at the receipt's time in the listener process whose reply inbox its frame's reply subject names, `replyPrefix<session id>.<token>`.
That inbox is a plain `_INBOX.<nuid>` the process's session-consumer connection subscribes (`cmd/listener`, `sessionReplyInbox`), not an inbox under the `ENVOY_INBOX_PREFIX` the driver gave the process, as the head capture's `relay-frames/` shows.
So `receipts.go` tells the process from the `/connz?subs=1&auth=true` reads: the generation whose NATS user's connection subscribes the inbox (`ProgramLifetimes.BySubscriber`).
A receipt whose inbox no generation's connection subscribes is unattributed, and the split is incomplete.

### The bracket check

The stream reader (`stream_reader.go`) reads the stream's last sequence with `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`, as the harness's own user, once a second, and just before and just after each event the harness causes, and records each reading with its start and end times on the Job's one clock.
For each `relay_start` and `consumer_recreated` record, the `last_seq` it reports must lie from the later of the harness's last reading that started at least 2 s before the record's time and, for an event the harness causes, its reading just before that event, to its first reading that started after the record's time.
The record names the 2 s and which reading it took.
A reading outside that range fails the comparison.
A restored stream can move the last sequence back: each reading is checked in its own bracket, and the relay keeps its highest.
A failed read leaves a gap, and a record inside a gap fails as incomplete.

### The split

For each relay, the harness's first receipt of a stored message, by its stream and stored sequence, at or below the relay's boundary at the receipt's time is a receipt after a hand-over; every other first receipt is ordinary; a later receipt of that message in that relay counts nothing.
Delivered equals the sum over all relays of the ordinary receipts, and `envoy_session_delivery_handover_receipts_total` equals the sum of the receipts after a hand-over, each within 1%, in every run, runs with moves among them.
A session that comes back after `session_gone` gets the messages its consumer owed as receipts after a hand-over.
A planted-fault run lists in `expect_fail` the clauses its fault breaks, and its other clauses still hold.

### Replies after a forget

A relay keeps each frame's reply token in its record for its life, apart from the frames a forget clears, so a `received` or `done` that reaches it after a forget still counts once through that record and acknowledges nothing.
A reply after a forget is a receipt like any other; no reply is listed as racing, and its time against the forget record decides nothing.
The record lists the `done` replies sessions sent for frames a forget record named, each with its relay, stream and stored sequence.

### Open receipts

At each comparison time, a `relay_end` record or a 10-second scrape, the harness classes each receipt of a relay, one for each stored message, across every frame of that message the relay sent:

- **completed for certain**, where the acknowledgement tap shows the relay's `+ACK` (or `+NXT`) of the message, for any frame, before that time;

- **open for certain**, otherwise, where no `done` was sent for any frame before that time;

- **unsure**, otherwise: a `done` sent and no acknowledgement seen, a `done` for a frame a forget record named included.

A later completion takes a receipt out of the open set, and a receipt answered `nak` with no `done` is open for certain.
Each `relay_end`'s `open_receipts` lies from the open-for-certain count to the open-for-certain and unsure counts added, each end within 1%.
At each 10-second scrape, `envoy_session_delivery_open_receipts` lies in the same range over the relays live at the scrape's time.
The record gives the unsure count at each comparison.
A listener the harness kills ends its relays at the harness's kill event, and no open receipts are compared for them; every orderly `relay_end`, those of `run_end_stop` after the workload cut among them, is compared at its own event time with the taps still running.
The ends written after the workload cut are compared by the counters observer's finalizer `counters.shutdown_relay_end` (`ShutdownRelayEndFinalizer`), on every listener's final output, and an end outside its bounds fails the finalizer and so the final result.
The tap joins each `+ACK`, `+WPI` or `-NAK` on an `s-<session id>` consumer to the delivery the relay's listener pulled, seen on that listener's inbox prefix, keyed by relay, stream and stored sequence.
The delivery tap gives each delivery the generations of its consumer that live within the clock margin of the time the tap took it, by the consumer's `CREATED` and `DELETED` advisories.
Where two do, it rules out one that already holds a delivery of the same consumer sequence, or of the same stored sequence and delivery count, since one consumer delivers neither twice; a delivery still between two keeps both, and the binding record lists each one (`comparison.binding.deliveries_between_generations`).
The consumer sequences themselves place nothing: a replicated consumer holds each delivery until its delivered state is replicated, keyed by stored sequence, and a redelivery of that message before then takes the held one's place and turn (nats-server's `addReplicatedQueuedMsg`), so a generation's sequences can skip and come out of order.
A delivery taken when no generation lives within the margin, one with no time, and one every generation within the margin already holds a repeat of are refused (`ErrDeliveryUnplaced`).
A slow tap makes the observation incomplete and fails the comparison: a message a tap's subscription dropped, or a reconnect or close of the tap's connection while it records (the server cuts a slow consumer's connection) (`ErrTapIncomplete`).
The reply tap's subscription to a listener's whole inbox prefix keeps a pull request at the server after the listener has dropped its own subscription, so the server can deliver to a request no listener reads, where in production it would drop the request.
The record lists each delivery taken while its listener held no pull of the session (`comparison.receipts.deliveries_after_relay`): after its relay of the session wrote `relay_end` and before its next `relay_start` of the session, or after a `forget` and before the `consumer_recreated` the relay wrote next; the judge reads none of them.
The taps, the stream reader and the observers connect to the server the run file names as `observer_server`, which no event kills.

| Row | The receipt's frames before T | Class at T |
| --- | --- | --- |
| O1 | one frame, answered `received` only | open for certain |
| O2 | one frame, answered `received` then `nak` | open for certain |
| O3 | one frame, answered `done`, no acknowledgement seen | unsure |
| O4 | one frame, answered `done`, the relay's acknowledgement seen before T | completed for certain |
| O5 | one frame, answered `done`, then a forget record naming it | unsure |
| O6 | a frame forgotten, then a later frame answered `done` and acknowledged before T | completed for certain |
| O7 | a frame forgotten, then a later frame answered `done`, no acknowledgement seen | unsure |
| O8 | one frame answered `done`, its acknowledgement seen only after T | unsure at T |
| O9 | one frame answered `received`, then a forget record naming it, then no other frame | open for certain |
| O10 | a frame answered `done` and forgotten, then a later frame acknowledged before T | completed for certain |

### Moves

A move is a relay start that takes a session over from another listener: of kind `machine` where the session's previous relay ran on another machine, and `binding` where it ran in another process of the same machine whose binding this process took.
The harness tells the kind of its own moves from the `machine_id` and `process_id` of the two relays' records; a session whose previous relay ran in a killed process takes that process's ids from the driver's record of the process it started.
The harness sees each move from its own events and from the new relay's `relay_start`, and observes any other.
The `machine` series equals the harness's own `machine` moves within 1%.
Beside it the record gives three counts the judge does not judge (`comparison.receipts.machine_moves`): the true `machine` moves (relay starts whose session's previous relay, in the records, ran on another machine), the false ones (relay starts whose `move_kind` is `machine` with no such previous relay) and the missed ones (true moves whose `relay_start` names another kind).
A `relay_start` with no `move_kind` counts as none of them and fails the moves comparison: `events.machine-moves`, `probe.moves` and `counters.no-move` each read the records' move kinds beside their series rows.
A `binding` move is a relay start `binding.go` judges a true binding move (`BindingMoves(records).TrueMoveRelays`); `receipts.go` judges no binding move itself.
`h-v-counters` moves no session, and its record says so (`counters.no-move`).

### Binding moves

The harness joins each `relay_start` to its `bind` by `bind_id`, never by the order of the lines, and applies R1's rule: under `holder` each relay the gain starts counts, under `same` none counts, and under `none` a relay counts where its `consumer_created` precedes the process's `process_start` or its `consumer_delivered` is above 0.
The `binding` series equals that count within 1%, and never the harness's own `binding` moves.
Beside it the record gives three counts the judge does not judge: the true `binding` moves (relay starts whose session's previous relay ran in another process of the same machine), the false ones (relay starts R1's rule counted with no such previous relay) and the missed ones (true moves R1's rule did not count).

Each record is checked against the harness's own reads, comparing times on the server's clock with a margin of 1 s plus the largest offset between a server's clock and the harness's that the run measures: each `/varz` read's `now` against the midpoint of that read's send and answer.

- **The binding reads** (`reads_binding.go`), each second in every R7-on run that uses the receipt and move comparison: the consumer info of `listener-<machine id>` (`push_bound`, `created`, delivery subject), and `/connz?subs=1` of every server with all its offset and limit pages.
  A connection subscribing that delivery subject is a main listener connection, named `envoy-listener <ENVOY_INSTANCE_ID>` before the build and privacy suffix `internal/bus` adds; the harness gives every process generation a unique whitespace-free instance id and refuses a duplicate.
  The process is never told from the durable's delivery subject or from a session-consumer connection's fixed name.

- **A `holder` record** agrees when its evidence matches the durable as one of the reads around the judgment saw it, and in that read a connection of another process held the binding; where that read names no connection on the subject, or more than one, the holder is ambiguous, and the record agrees unless the only connection named is the recording process's own.

- **A `none` record** agrees unless both reads show the same other process holding the binding, the durable's creation time is the same in both, and that process neither stopped nor wrote a `relay_end` of cause `binding_lost` between them.

- **A `same` record** follows an earlier bind by the same process, and agrees with the reads around its judgment unless both show the same other process holding the binding, the durable's creation time is the same in both, and that process neither stopped nor wrote a `relay_end` of cause `binding_lost` between them: the delivery change judges the holder first, so a bind that finds another holder is `holder`, never `same`.

- **The reads around a judgment** are the last read before `read_at` and the first after it; where `read_at_source` is `stream_info`, the last read before the process's start and the first read after `read_at`.
  A read is placed by its answer's timestamp of the machine's durable, on the server's clock as `read_at` is.
  A read between the two with no answer of the durable, a chosen read whose `/connz` was not answered whole, or a run whose `/varz` reads measured no offset leaves the record's checks incomplete.

- **Each carried `consumer_created`** equals the server's `created` of that consumer, read after the relay start; a recreation between the two, seen in the consumer advisories, makes the comparison incomplete.

- **Each carried `consumer_delivered`** is at least the delivery tap's deliveries from that consumer, of the generation the tap placed its last delivery by the relay start in, before the judging read (before the process's start for a `stream_info` read), less the margin, and at most those it saw by the relay start; a delivery the tap left between that generation and another counts toward the upper bound alone, and the judge's `events.bind-records` detail gives the count of such deliveries.

- **A relay start of a gain whose `bind_id` names no bind record of its process** fails `events.binding-rule`: R1's rule cannot count it, and the binding series has no harness value.

- **The judge reads both clauses again from `comparison.binding`** (`binding.go`).
  `events.binding-rule` applies R1's rule again to each bind's joined starts, and requires the section's count and the binding series row's harness value to equal it, beside the row's own comparison within 1%.
  `events.bind-records` takes each bind's check of the rule its branch must meet (`holder-evidence` for `holder`, `no-other-holder-throughout` for `none` and `same`), finds a `same` record's earlier bind of its process among the section's binds by the order of their lines, and compares each joined start's carried values again with its `server_created` and the tap's two counts; a missing check or value is incomplete.
  Each bind keeps its `no-other-holder-throughout` check whatever its branch, computed from the reads, so a copy that changes a branch is judged against the original reads.

State table "Bind records": B1 to B7 in `TestTheBindRuleCountsEachGainsStarts`, B8 to B18 in `TestEachBindRecordAgreesWithTheHarnessReads`; the copies of the never-relayed control in `TestTheBindingCopiesFail`.

### The never-relayed population

Side A's supervisor captures each listener's unfiltered stdout and stderr from byte 0 before exec, keyed by process generation and `ENVOY_INSTANCE_ID`, in contiguous numbered parts with offsets, lengths, object generations and hashes, then the child's Wait result, both final EOFs and the spool's flush.
`r7_evidence.go` validates those manifests and streams every raw relay log record, never grep-selected fragments.

- **Incomplete evidence is a failure, never absence.**
  A missing process output, a byte or part gap, a hash mismatch, an I/O, drop or error flag, a missing EOF, Wait or flush, the relay log setting off, or an empty or undemonstrated record stream makes the control incomplete and failed.

- **Every earlier process needs its positive witnesses.**
  Its positive `bind` record, and ordinary non-planted relay records with its `process_id`.

- **The arm and the engaged reports.**
  Exact arm acknowledgements from every live earlier process, and an engaged report for each planted id at the old binding holder before its `SIGTERM`.
  Every process that ran earlier is in the run's spawn and exit inventory; an unaccounted generation fails.

- **Any earlier record of a planted id fails the population clause.**
  A `relay_start`, `run_replaced`, `consumer_recreated`, `forget` or `relay_end` naming a planted id at an earlier process fails `events.unrelayed-population`, even with zero deliveries and even if the remaining ids would meet the floor.

- **Admission comes after the drain.**
  Finalize in this order: keep the settled metric, tap and transcript cut; stop every remaining listener with holds still denying; keep the taps and the cluster alive until every child's Wait, both EOFs and the spool flush; finalize `process_output`; run the population admission and every shutdown `relay_end` comparison; write the one `results.json`.
  The 120-second finalization bound covers these steps inside the 300-second deadline reserve; a timeout or a capture failure writes a failed or incomplete result and admits no population.

- **The replacement's starts** satisfy the bind-id, creation and delivered-count rules: its `bind` shows `holder` with `read_at_source=consumer_info`, and each planted `relay_start` carries `consumer_created` at or after its `process_start` and `consumer_delivered` 0.
  The population is at least one tenth of the restart's moves.

- **The judge reads the population again from its record.**
  `events.unrelayed-population` reads `comparison.never_relayed` (`r7_evidence.go`): it passes only at `admission_stage` `post_drain`, with `planted_ids`, an arm acknowledgement from each earlier process holding exactly those ids with its process id, an engaged report of each planted id, no `earlier_records`, no failure, and a `count` of at least one and at least a tenth of `restart_moves`.
  A spool that is not complete, with its relay log on and both positive witnesses, leaves it incomplete; setup-only or pre-drain evidence, or a record with no planted ids, arm acknowledgements or engaged reports, fails it.

State table "Never-relayed plant", rows U1 to U17, is held by `TestPlantUnrelayedAtBindRegistersBeforeTheBind`, `TestAnOldHoldersEmptyRelayDoesNotQualifyAsNeverRelayed` and `TestUnrelayedPopulationRequiresCompleteR7Evidence`; `TestNeverRelayedAdmissionWaitsForTheThirdReplica` holds a population pending while a third earlier listener still serves.

### The move excess

For each pair of a session and a stored message with at least one ordinary receipt, the harness counts the relays in which it got one, k, and adds k − 1.
The excess is that sum, compared with delivered less the number of such distinct pairs, within 1% of delivered.
Each relay after the first in which a pair got an ordinary receipt adds its 1 to the move that started that relay, so the figures for each move add up to the total.
The record gives the excess for each move, the number of moves of each kind, and apart from them the number of pairs whose only receipts were after a hand-over.
A run with no move has excess 0, and a kill adds nothing.
The plan sets no bound on the excess.

### Missing records and relay ids

Each relay start, run replacement, consumer recreation and relay end that a live listener runs, among those the harness causes, has its record ("The records each caused event must cause", below).
A relay start brings a `relay_id` not seen before, and a run replacement keeps its relay's id.
A caused event with no record, or a relay id that breaks these rules, fails the comparison.
A record the harness did not cause, such as a recreation during the NATS server kill, is recorded and held to the id rules, and its absence fails nothing.
A listener the harness kills writes no record of the relays its death ends: the harness ends them at its own kill event.
A rolling restart's old process stops cleanly, so its `relay_end` records are required.

### Not available

The relay log records exist only in a build that holds the delivery change.
A run of an earlier build (`before_counters: true`: `main` at `9c715778`, and the baseline of `runs/h-v-counters-base.yaml`) reports each comparison of receipts, hand-overs and moves as `not_available`, which is no pass: the judge fails a check that needs one of those clauses on such a run and fails nothing else for it.
`clauses.go` marks those clauses (`BaselineNotAvailable`): `events.receipts`, `events.handover`, `events.open`, `events.machine-moves`, `events.binding-rule`, `events.bind-records`, `events.records`, `events.excess`, `counters.delivered`, `counters.handover`, `counters.open`, `probe.receipts`, `probe.handover`, `probe.open` and `probe.moves`.
A build with `before_counters: false` that writes no record fails; it never reports `not_available`.

### The edge listener

The edge listener keeps its refusal-only workload, and no consumer-delivery session registers with it.
Its API requests are measured: each edge generation gets a fresh machine id and a NATS user of its own, and the record keeps the actual grant-compatible inbox prefix it used on every connection.

### The record and its one exception

`comparison.series` lists every series of the inventory with the program's value, the harness's value, the class, the source and the verdict, side by side, zero rows included.
An exercised series with no row fails the run, and so does a row whose verdict fails.
Only the approved reason values of `envoy_session_consumer_restarts_total` may be `no-outside-count`, each with its measured value and its reason (`TestOnlyRestartReasonsMayHaveNoOutsideCount`).
SDK and raw requests, API codes and metadata, and operation outcomes use their H10A classes, same-head J proof among them; no identity, caller or error label exempts an exercised field.
`TestEverySeriesTheHeadServesHasAComparatorRow` reads the real head and baseline captures, unions the committed Delivery and traffic catalogue and the lifecycle rows, and requires each exercised field and label to have its H9 source and its class; a missing source, a missing current-head proof or missing reader metadata fails.

## API requests (H10A)

The traffic change's code at this head is the authority on the counted connections, the catalogue and the native proof: the bank of `internal/bus/jsapi.go` and the programs that install it, the compiled catalogue `internal/bus/testdata/jetstream-api-catalogue.json`, and `TestJetStreamRequestObservationsKeepTheirSourcesAndCuts` in `cmd/dispatch/jsapi_live_test.go`.
No compatibility alias of the superseded, unshipped API counters is kept: no request-error series, no error or error-kind label, no caller window and no caller exemption.

### Three units

Three units never mix.

- **Requests.**
  The SDK's `RequestSent` and `ResponseReceived` callbacks count request attempts and answers with origin `sdk` and caller `none`, lookups, resets, clean-ups and retries included.
  A raw one-request send and its reply count origin `raw` and the raw call's fixed caller.

- **Raw refusals (F).**
  F counts only an attempt already counted at the raw boundary whose native send proves no publication.
  Validation before that boundary is an operation result alone.
  A permission failure, a decode error or a later confirmation error proves no F.

- **Operation outcomes.**
  Each inventoried repository operation records its final native `success`, `coded_error` or `returned_error` once, with its own caller and kind `api` or `publish`.
  An outcome is never added to or subtracted from any request.

Stream publishes and CONSUMER.MSG.NEXT, accepted or denied, add no API attempt, answer or refusal.
No instrumentation changes a context, a wait, a retry, a native return or a wire effect.

### The nine API series

Each program that installs the bank serves these nine series at this head: the listener, Dispatch, envoy-mcp and natstail.
The compiled catalogue, `internal/bus/testdata/jetstream-api-catalogue.json`, holds each series' type, label names and label values as the code registers them, and the table below agrees with it.

| Series | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `envoy_jetstream_api_attempts_total` | counter | `family`, `origin`, `caller` | A: attempts; SDK caller `none`, raw the native caller |
| `envoy_jetstream_api_answers_total` | counter | `family`, `origin`, `caller`, `code` | R: observed native replies, `none` for success included |
| `envoy_jetstream_api_raw_refusals_total` | counter | `family`, `caller`, `cause` | F: raw attempts already counted, proved not published |
| `envoy_jetstream_api_unresolved_balance` | gauge | `family` | B = A − R − F, the unresolved observation balance |
| `envoy_jetstream_api_cut_timestamp_seconds` | gauge | none | the wall time copied with the bank |
| `envoy_jetstream_api_lifetime_start_seconds` | gauge | none | the immutable real wall-clock start of the lifetime |
| `envoy_jetstream_api_lifetime_id` | gauge | `part`: `0`, `1`, `2`, `3` | exactly four uint32 values |
| `envoy_jetstream_api_cut_valid` | gauge | none | the validity of this copied tuple: `1` for a valid cut, `0` for one that is not |
| `envoy_jetstream_operation_outcomes_total` | counter | `caller`, `kind`, `outcome`, `code` | independent final repository-operation results |

### Origins, callers and families

- **Origins:** the bank counts `sdk` and `raw`.
  The `origin` label's list ends in `other`, which no request takes.

- **Callers, the complete list:** `none`, `session_consumers`, `stored_publish`, `async_publish`, `kv`, `durable`, `stream_state`, `stored_read`, `kept_lane`, `census`, `spent_proofs`, `stream_subjects`, `mcp_bridge`, `tail`, `other`.
  Only SDK requests use `none`; raw requests and operations keep the catalogue's caller.

- **Families** classify the operation of a request's subject, never notification subject families or stream, consumer or inbox names.
  The compiled family table (`internal/bus/jsapi.go`, `apiFamilies`) holds 36 operations, each emitted as its own family label value, then `other`: `INFO`, `STREAM.CREATE`, `STREAM.UPDATE`, `STREAM.NAMES`, `STREAM.LIST`, `STREAM.INFO`, `STREAM.DELETE`, `STREAM.PURGE`, `STREAM.SNAPSHOT`, `STREAM.RESTORE`, `STREAM.MSG.DELETE`, `STREAM.MSG.GET`, `STREAM.PEER.REMOVE`, `STREAM.PEER.EVACUATE`, `STREAM.CANCEL_MOVE`, `STREAM.LEADER.STEPDOWN`, `DIRECT.GET`, `CONSUMER.CREATE`, `CONSUMER.DURABLE.CREATE`, `CONSUMER.NAMES`, `CONSUMER.LIST`, `CONSUMER.INFO`, `CONSUMER.DELETE`, `CONSUMER.PAUSE`, `CONSUMER.UNPIN`, `CONSUMER.RESET`, `CONSUMER.LEADER.STEPDOWN`, `CONSUMER.PEER.REMOVE`, `CONSUMER.PEER.EVACUATE`, `META.LEADER.STEPDOWN`, `META.RESCUE`, `SERVER.REMOVE`, `SERVER.EVACUATE`, `ACCOUNT.PURGE`, `ACCOUNT.STREAM.MOVE`, `ACCOUNT.STREAM.CANCEL_MOVE`, `other`.
  The plan's 18 prefixes, `other` among them, are in that table, and `testdata/api-catalogue-v1.schema.json` requires them and accepts each other operation of the table, keyed by prefix, so a reader binds each prefix to its emitted spelling.
  The catalogue `TestCaptureAPIObservationCatalogue` reads from the compiled tables is committed as `internal/bus/testdata/jetstream-api-catalogue.json`.

- **Operation kinds** `api` and `publish`; **outcomes** `success`, `coded_error`, `returned_error`.
  Each of those two labels' lists ends in `other`, which no operation of the bank takes.

### Codes and raw-refusal causes

- **Ordinary JSON answers** take `code` from `error.err_code`, from the pinned server's finite list as the compiled v2.15.1 catalogue holds it, plus `none` and `other`.
  A code the load cluster's v2.15.3 sends that the v2.15.1 catalogue does not know maps to `other`.
  The list is the compiled catalogue's `codes.ordinary`, the 227 codes 10002 to 10228 (`internal/bus/jsapi.go`, `firstAPIErrorCode` and `lastAPIErrorCode`; `internal/bus/testdata/jetstream-error-codes-v2.15.1.json`).

- **DIRECT.GET answers** take `code` from the `Status` header alone: `404`, `408`, `412`, `413`, `500`, `none`, `other`; the stored body stays opaque.

- **Raw-refusal causes** come from the native refusal cases, as the compiled catalogue maps them: `draining` for `ErrConnectionDraining`, `max_payload` for `ErrMaxPayload` and `reconnect_buffer` for `ErrReconnectBufExceeded`.
  The `cause` label's list ends in `other`, which no path counts.
  `TestCaptureAPIObservationCatalogue` reads these literals from the compiled tables; no alias is guessed.

`TestEveryAPIFieldHasItsDeclaredSourceAndLabels` lists the nine series, the origins, the callers, the prefix cases and the exclusion cases first, and fails on an exercised field it ignores or a label shape it does not know.

### Exclusions

These are observed and kept apart, never counted as API requests: stream publishes with their acknowledgements, CONSUMER.MSG.NEXT accepted or denied (counted for the delivery comparisons), and the requests of the harness's observer identities.
The taps flush with no publish: a flush waits for the server's answer to a ping on the observer connection (`FlushWithContext`), then for the connection's subscriptions to handle every message that came before that answer (`Barrier`), so the harness sends nothing the servers count or the taps must exclude.

### One response, one cut

One metrics response supplies one copied bank cut.
API cut fields are never stitched from two scrapes or filled from an earlier response.

- **Duplicate samples are parsed before any map is built.**
  Exactly one numeric sample for each `part` value `0`, `1`, `2` and `3`, each an integer in [0, 4294967295].
  The ordered four-word tuple is the lifetime's identity; no endian or UUID reading and no identity-valued label is invented.

- **The cut timestamp, the lifetime start, the validity and each family's A, R, F and B come from the same response.**

- **Incomplete.**
  A required field missing, a duplicate part, a NaN or non-finite value, a non-integer or out-of-range counter or identity sample, a counter decrease or reset, an arithmetic overflow, incoherence, or R + F > A makes the interval incomplete.
  An integer at or above 2^53 cannot be represented exactly: it is incomplete, never rounded into equality; 2^53 − 1 is the largest accepted.
  An absent required sample is not zero, with one exception.

- **The four sparse counters.**
  `envoy_jetstream_api_attempts_total`, `envoy_jetstream_api_answers_total`, `envoy_jetstream_api_raw_refusals_total` and `envoy_jetstream_operation_outcomes_total` serve each label combination from its first count in the lifetime.
  In a cut that is otherwise valid, an absent combination of those four reads as 0 within that cut's lifetime, as the traffic change's zero start allows.
  Every other field stays required in every cut from the lifetime's start: the four lifetime-id parts, the lifetime start, the cut timestamp, `cut_valid` and each family's `unresolved_balance`; one of them absent makes the interval incomplete.
  The sparse reading never joins two lifetimes and never makes an invalid cut valid.
  The names and label lists come from the traffic change's code and documents at the merged head.
  `TestAPICutsKeepTheirLifetimeAndRejectIncompleteEvidence` has a sparse row: a combination absent at the opening cut and present at the closing cut of one lifetime, for which the reader returns the closing count as the difference; a copy of the reader that treats that absence as incomplete fails the row, and a cut without `cut_valid` or a family's `unresolved_balance` stays incomplete.

- **Times.**
  A real cut or start time may be fractional seconds; the reader checks its finite order and its independent host brackets, never that it is a whole second.

- **No repair.**
  No clamp, synthetic timestamp, missing-cut replacement or cross-lifetime sum repairs invalid evidence.

`TestAPICutsKeepTheirLifetimeAndRejectIncompleteEvidence` has a row for each invalidity, duplicate equal parts and both torn tuples among them, accepts 2^53 − 1 and rejects an exposed 2^53.

### Endpoints and intervals

At each valid endpoint, B = A − R − F ≥ 0 for each family and for the program's lifetime total.
For two valid cuts of the same lifetime:

| Quantity | Definition |
| --- | --- |
| dA, dR, dF | the change of A, R and F between the two cuts |
| B0, B1 | B at the opening and at the closing cut |
| L | max(0, dR − B0) |
| U | dR + B1, which equals B0 + dA − dF |
| width | U − L |
| elapsed | cut_time1 − cut_time0, which must be positive |
| rate interval | [L / elapsed, U / elapsed], the client-accepted-publish rate |

The host brackets of each request and read are kept, and a timestamp outside them or out of order is rejected.
No request deadline is an accounting allowance.
B is the unresolved observation balance, never requests in flight or an unanswered share.
Ordinary load reports S only as [L, U], never as an observed Q + D.
`TestAPIIntervalsUseBothBalances` covers a late answer, a late raw refusal (exactly F + 1, B − 1, U = 0), equal times, overflow, a reset and a cross-lifetime join.

### Sources and lifetimes

- **The source inventory** holds the listener's main and edge connections, Dispatch's server and `redeliver-webhooks` modes, `envoy-mcp` (`cmd/mcp`) and `natstail` (`cmd/natstail`).
  Their counted connections, registries and prefix settings come from the traffic change's design.
  The probe's and the broker stand-in's `bus.Dial`-only paths, `dispatch-seed` and `natsprobe` are exempt only where that inventory proves they use no JetStream API.

- **Each run declares the modes it starts.**
  Every counted connection it starts appears in its lifetime, user and prefix map and in its cut evidence.
  A mode the run does not start is recorded as not run (`programs_not_run`), never as a measured zero or a passed source row.

- **The recorder is installed before any measured process starts.**
  The one `internal/jsapitap` core records Q, and side B's joined reply view (`reply_tap.go`) records P_k; it is not a second request recorder.
  The reply view subscribes to every measured lifetime prefix, joins replies only to recorded non-NEXT API requests, and keeps the JSON versus DIRECT.GET header provenance of each code.
  D is the independently attributed server denial evidence.

- **Every program generation has a NATS user of its own with the same grants**, which maps short-lived and fixed-name connections without 10-second `/connz` polling.
  An edge generation gets a fresh machine id and records the edge's grant-compatible inbox prefix it actually used as its lifetime prefix.
  The harness's observers have separate users and prefixes and never absorb an unknown connection.

- **Every harness connection that makes a JetStream API request in the ENVOY account is registered before the taps start**, each with a literal inbox prefix of its own: the observer connection, the admin connection that prepares the cluster and drives events and hand-backs, and the short-lived census reader of the settle (`DriverView.HarnessIdentities`).
  Their requests are the observers' requests, never a program's.
  A request whose reply prefix no registered identity or generation holds stays unattributed even where only a harness connection subscribes it, and no publisher is inferred from a subject, a connection name or an observer's wildcard subscription.
  A harness prefix nested in a generation's prefix, or holding one, is refused.

- **A listener generation's native operation client is part of that generation's lifetime.**
  Its NATS user and inbox prefix, prepared before any generation starts (`DriverView.OperationIdentities`), join the generation's users and prefixes, so its requests and denials count toward that listener and toward no other generation, even where one operation prefix is nested in another.

- **A first interval may open at zero only at the served lifetime start**, with the recorder subscribed before exec, a fresh prefix and user on every measured connection, a valid identity and start, and the same-head J9 installation proof.
  The host-before-exec and host-after-cut readings bracket it: host_before ≤ start ≤ cut ≤ host_after.
  It includes every startup and background request of this lifetime and none of an older one; startup counters and identity parts never carry across a restart.
  Missing installation evidence leaves the first interval incomplete.
  `TestAPILifetimeStartupIncludesEveryMeasuredConnection` exercises a fresh-prefix restart and a common future offset of the served times.

### Outside samples

For every cut c, the harness keeps the recorder and log sample taken before it requested c, and a later complete sample.

| Relation | Meaning |
| --- | --- |
| Q_lo + D_lo ≤ A(c) − F(c) | every request the recorder saw, and every attributed denial, before the cut request is counted by the cut |
| R(c) ≤ Q_hi | the cut counts no answer to a request the recorder never saw |
| R_k(c) ≤ P_hi,k, for each code k | the cut counts no answer of code k the reply view never saw |

- **Program and lifetime totals are compared on their own**, independent of the family table; the family rows are consistency checks against the explicit prefix inventory.

- **No window's Q + D is compared with its S bounds, and no quiet interval is completion.**
  Post-cut observations finish by the native and scripted completion reports, the common terminal producer stop, every server log's EOF and flush, and the recorder and reply subscriptions' ordered transport drain and callback fence, before the audit drains.
  That condition never depends on R(c), and the final samples are evaluated even where an inequality is false.

- **A missing, dropped or unattributed observation, or a missing connection, is incomplete** and fails ordinary load.

`TestAPIOutsideSamplesBoundTheCutWithoutInventingS` covers continuing background work, a delayed observation, a denied API request, an excluded publish and NEXT, source totals independent of the family map, and a false doubled-answer comparison after a completed row.

### Operation outcomes

Operation outcomes have a table of their own (`comparison.api.operations`).
Where a scripted offered event maps to one operation, its native final result and its `api-operation-settled` record are compared by kind, caller, outcome and code.
A compound or background operation with no such one-operation record keeps its measured values and its named J-row coverage, never a made-up caller for each request.
The `api_operation` event opens the selected tagged listener's native client with `DriverView.OperationClient`, then makes one `raw_consumer_names` page read as `stream_subjects`, kind `api`.
Its native result comes from the raw `/test/jsapi` answer, not from the operation's settled report.
Raw metrics cuts enclose the call; the measured delta of its native-result label combination must be one, and the control stream must hold one matching settled operation and the uniquely named native completion.
The event stores the native answer, both raw cuts and the exact settled event as immutable objects.
A concurrent operation of the same caller makes the evidence ambiguous and fails the event.
`TestAPIOperationEventRunsTheNativeListenerAndMeasuresItsOutcome` covers the actual command, counts off, a doubled count, and disagreements between the native result and settled report.
`TestAPINativeOperationResultsNeverBecomeRequestEvents` covers one compound result, concurrent SDK requests, raw validation, a native returned error and a changed operation kind or caller.

### Comparator classes

| Class | Evidence |
| --- | --- |
| `request-outside-cumulative` | the Q_lo, D_lo, Q_hi and P_hi samples around each cut, against the cut's A, F and R |
| `endpoint-interval` | two valid cuts of one lifetime and their host brackets: L, U, width and elapsed |
| `derived-bank-identity` | the four identity parts, the lifetime start and the validity of each cut |
| `reader-validated-metadata` | the cut timestamp and its order against the host brackets |
| `native-operation-event` | the native final result and the settled record of one scripted operation |
| `own-head-j-source-proof` | the h-v-api-accounting result of this exact consumer head, its case and its assertion |

Each class needs its evidence; a missing own-head proof is no `no-outside-count`.

### Load relations and the exact own-head proof

| Question | Ordinary load (`h-v-traffic`) | Own-head proof (`h-v-api-accounting`) |
| --- | --- | --- |
| What it proves | each counted connection's cumulative A, R and F lie within the relations to the independent recorder, reply and denial samples; S lies in [L, U] | each source, refusal and background-operation fact exactly, in the native test's isolated server |
| Where it runs | the three-server cluster of the profile run | an external builds Job with its private Postgres; the inherited test starts its own in-process NATS server |
| What it cannot see | a doubled attempt hidden in a wide interval, an omitted late F, an excluded operation counted once | ordinary load's volume |
| Its controls | the four ordinary-load controls, each crossing its measured slack, and the ten reader copies | the thirty proof controls |
| Its clauses | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.api-attribution`, `traffic.operation-outcomes`, `traffic.next-excluded` | `api-accounting.head`, `api-accounting.cases`, `api-accounting.native-exact`, `api-accounting.completeness`, `api-accounting.controls`, `api-accounting.artifacts` |

Each of `counters.api-source-proof`, `recipients.api-source-proof`, `traffic.api-source-proof` and `probe.api-source-proof` requires a passing `h-v-api-accounting` result of the same consumer head; load bounds never replace it.
`api_proof.go` reads each from `comparison.api.proof`: it passes only with the proof's verdict `pass`, all ten cases passed, and its `source_commit` equal to the harness commit of the record the clause judges; another head's proof fails, and a null `comparison.api` or an incomplete proof is incomplete.
The comparison writer fills `comparison.api.proof` with `APIProofOf` from the `h-v-api-accounting` end record of that head.

### The own-head proof

`h-v-api-accounting` is an external builds Job: side A's external-test primitive (README, "External tests") with side B's registered executor `api_accounting` (`api_proof_job.go`).
The executor resolves `source_commit` to the exact consumer head, fixes the native command, the private database and the export setting, and records the case and control metadata; an old image's or another head's result never satisfies it.
It reruns at every new head, base-forward merges and empty carry commits included; no carry rule applies to it.

The native command, from `packages/envoy` inside the Job:

```sh
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  ENVOY_API_PROOF_DIR="$RUN/api-proof" \
  go test -v -count=1 \
  -run '^TestJetStreamRequestObservationsKeepTheirSourcesAndCuts$' ./cmd/dispatch
```

- **`LEGION_TEST_PG_DSN` is set inside the Job** to its own Postgres, never inherited from a sessions URL; missing database configuration fails and never selects a skip.
  The executor starts the Job's private Postgres with CI's settings (`.github/scripts/postgres-service-settings.sh --command`), apart from the attempt's own, which allows too few connections for the test, and gives the test its DSN as `LEGION_TEST_PG_DSN`.

- **The outer test file has no build constraint.**
  Child observation binaries use the inherited `envoy_observation_test` build; the native counts-off cases J5 and J6 use the traffic change's counts-off mechanism.

- **`ENVOY_API_PROOF_DIR` is a test-process export setting**, never a production setting or route.
  Side B adds sink calls to `cmd/dispatch/jsapi_live_test.go` and `jsapi_proof_export_test.go`, keeps every original condition, expected value and native action, and records the original and edited blob hashes and the diff for review.
  The export hashes the actual listener and Dispatch binaries before `cmdtest` cleans them up.

- **The export streams** each case's started and finished verdicts (both counts-off cases included), native results, the fixture's accepted-publish S evidence, raw metrics and cuts with host times, the recorder evidence, hook reports, exact assertions and failures, binary and source identities, and the catalogue literals.
  An export failure fails the check, and the export derives no native expected count from metrics.
  Each case writes its scripted S evidence (`fixture_accepted_publish`, the fixture's own map, never an observed outcome) before its window, and J9 writes its observed restart recorder count as soon as it reads it, so a case whose window aborts keeps its own export and still reads failed; J9's coherent cuts, old lifetime and restart, and J10's ordered case, are subtests of their own, so one failure leaves the others' evidence.
  The artifacts clause counts S evidence only with a declared source (`fixture_accepted_publish` or `recorder_requests`).

- **Each cut names the count reports issued before it.**
  The observation build numbers every count report of a bank under the lock that orders counts against cuts, and each `api-cut-copied` report carries the number of reports issued before its copy (`report_count`).
  The native test waits for exactly those reports, then requires the cut's counts and the reports to agree both ways, and fails at once with both where they differ; it never waits for bank totals to match the reports and never reads a missing field as zero.
  A valid closing cut opens the window's exact-delta step before that reconciliation, so a fault that changes counts without reports fails the exact delta, and an invalid cut still fails the closing cut.

- **The ledger and the Go exit and output show the named test and all ten cases executed and passed**, none skipped or absent; a successful exit with no tests fails.
  `TestAPIProofRequiresEveryNativeCaseAndArtifact` judges real exported captures, missing cases, a skip, missing S evidence and wrong-head evidence among them.

| Case | Native subtest | Required independent events, barriers and assertions |
| --- | --- | --- |
| J1 | `coded_answers` | SDK wrapper success and a coded answer, and a raw coded reply; wait for native answer accounting and the operation-settled reports. SDK origin `sdk` and caller `none`; the raw caller kept; each operation records its actual final return. JSON answers use `error.err_code`; DIRECT.GET reads only `Status`, never the stored body. |
| J2 | `compound_and_concurrent` | A missing-consumer `AddConsumer` makes a not-found lookup then a create while another SDK operation runs. Every lookup, create and concurrent request event is counted on its own, with exactly one final compound outcome. No wrapper caller enters SDK request labels. |
| J3 | `listing_pages` | Seed 1025 consumers with adequate limits; the real migration runs through offsets 0 and 1024, with a later-page coded failure and a held-answer timeout. Each page is raw `stream_subjects`; the timeout stays in B; each failure reaches the migration's caller; consumer names after a failure is held before startup goes on; legacy channel exhaustion never stands in for success. |
| J4 | `permission_sets` | Real narrowed grants, nonzero accepted and denied API, and separate denied publishes and NEXT, accepted NEXT kept too; denials fenced by real server records and native settlement. An API denial adds A and B, no R or F; a publish or a NEXT adds no API A, R or F, even when denied. |
| J5 | `local_refusals` | For raw, legacy and typed clients each, induce the native `ErrConnectionDraining`, `ErrMaxPayload` and `ErrReconnectBufExceeded`. A raw counted refusal adds A = 1, F = 1, B = 0; the SDK versions A = 1, B = 1, F = 0. Raw validation before the boundary adds an operation result alone; after a reconnect the recorder still sees no request. Counts-off parity for errors and wire effects. |
| J6 | `unclear_ends` | On the legacy and typed paths, confirm the sent request at the recorder, hold its answer, then cancel the native context; also call an already closed connection. Each SDK attempt stays in B, no R or F; the sent request appears once, the closed client's not at all. Repeated with counts off: identical native errors and wire effects, no observer-made refusal. |
| J7 | `late_answer` | The native answer arrives inside its unchanged deadline, with answer accounting parked outside both mutexes; the opening cut is taken after that deadline and the accounting released in the window. B0 includes the earlier attempt; dR includes the late event and no new attempt. Endpoint balances, no deadline lookback. |
| J8 | `late_raw_refusal` | The native raw refusal accounting is parked across the opening cut. Isolated row B0 = 1, dA = dR = 0, dF = 1, B1 = 0: F rises by one, B falls by one and both upper-bound expressions are exactly zero. A dropped late F fails these assertions even where two wrong upper bounds agree. |
| J9 | `cuts_and_lifetimes` | Independent fixture clock readings delimit (1,0,0,1), (2,0,0,2), (2,1,0,1), (2,2,0,0). Reject the mixed (1,2,0,0), a recomputed negative B, a clamp, missing endpoints and cross-lifetime joins. `SIGTERM` and Wait the old listener; a host-before reading; restart with a fresh prefix on every measured connection; hold periodic work after startup; read the closing cut, then host-after. A new immutable lifetime, host_before ≤ start ≤ cut ≤ host_after, fresh-prefix startup and background coverage only, and the documented zero-start installation proof. |
| J10 | `every_reset_request` | A real ordered subscription's idle heartbeat (`nats.IdleHeartbeat`, default 5 s) and bounded native inactivity checks, no fake reset. After the buffer drains or an admin deletion, gate every reset request after its attempt and before the native `RequestWithContext`; both the delete and the create report `PARKED` at closed gates before the client closes. Release every gate and reconcile every nonzero delete, create and retry SDK callback by family through native completions and the subscription's closure: no answers or F, B grows by their exact total. |

The J9 consumer adapter reads the actual exported metrics with side B's duplicate-aware lifetime and cut reader; its completeness assertions are side B's checks, never a promise of an upstream interval reader.

### The thirty proof controls

Every control is committed: `runs/controls/api-proof-<id>.yaml`, with `controls/api-proof-<id>.patch` for a source fault, or `controls/api-proof-<id>.json` for the two saved-input completeness copies `missing-endpoint` and `missing-lifetime-part` alone.

- **A source copy** runs, in the same Job, the unmodified command and then the same command in a separate git worktree of the exact head, with the committed patch checked and applied by `git apply` from that worktree's root before compiling; the harness's checkout is untouched.
  It runs the same full native command, with the inter-case setup and every original assertion; its ledger requires the owning case and the named target failure, and keeps every other actual native failure.

- **A saved-input copy** runs the consumer reader on a separate copy of the Job's actual native evidence, after the unmodified full command passed in the same Job.

- **What never satisfies a control:** a compile or infrastructure failure, an absent export, an unmatched error, a no-op change, or an existing patch file with no same-head failure evidence.
  A copy never weakens or edits an assertion.
  A control is verified only when its unchanged native or completeness assertion fails as named while the unmodified original passes.

- **The judge and a source copy's exit.**
  A source copy's command must exit nonzero, and every executor but the load one passes only a child that succeeded.
  The judge's registry takes one predicate for each executor that may accept a matched control's nonzero exit (`RegisterControlExit`); `api_proof.go` registers the API proof's.
  The judge asks it only where nothing else fails the check, the run expects failures, and the execution is complete, with a real nonzero exit, no signal or timeout, every artifact stored and every finalizer passing; the API predicate also requires the record's plan, the unmodified run's pass, the matched control with its target executed and failed, a complete export and the same exit in the ledger.
  An executor with no predicate fails every child that did not succeed, as before.

| Control id | Owning case | Required failing assertion | Changed behavior | Files | Expected failing clause |
| --- | --- | --- | --- | --- | --- |
| `subtract-operations` | J2 | request and code delta | subtract J2's compound operation, of the consumer `jsapi-compound`, from request answers; every other consumer keeps its answers | `runs/controls/api-proof-subtract-operations.yaml`, `controls/api-proof-subtract-operations.patch` | `api-accounting.native-exact` |
| `sdk-wrapper-caller` | J2 | source and caller delta | give SDK callbacks the wrapper's caller during concurrent work | `runs/controls/api-proof-sdk-wrapper-caller.yaml`, `controls/api-proof-sdk-wrapper-caller.patch` | `api-accounting.native-exact` |
| `sdk-error-as-refusal` | J5 | SDK F must stay zero | count a native SDK local error as F, through the bank's reporting raw refusal counter | `runs/controls/api-proof-sdk-error-as-refusal.yaml`, `controls/api-proof-sdk-error-as-refusal.patch` | `api-accounting.native-exact` |
| `validation-as-attempt` | J5 | validation A and F both zero | count pre-boundary raw validation as A | `runs/controls/api-proof-validation-as-attempt.yaml`, `controls/api-proof-validation-as-attempt.patch` | `api-accounting.native-exact` |
| `deadline-lookback` | J7 | the endpoint-bound assertion | replace B0 with a deadline lookback | `runs/controls/api-proof-deadline-lookback.yaml`, `controls/api-proof-deadline-lookback.patch` | `api-accounting.native-exact` |
| `drop-late-refusal` | J8 | F + 1, B − 1, both U = 0 | drop F accounting after the opening cut | `runs/controls/api-proof-drop-late-refusal.yaml`, `controls/api-proof-drop-late-refusal.patch` | `api-accounting.native-exact` |
| `mixed-cut-stored-b` | J9 | permissible tuple and time, and completeness | mix the old A = 1 with the new R = 2, F = 0, B = 0 | `runs/controls/api-proof-mixed-cut-stored-b.yaml`, `controls/api-proof-mixed-cut-stored-b.patch` | `api-accounting.native-exact` |
| `mixed-cut-negative-b` | J9 | a negative or incoherent endpoint is incomplete | recompute that mixed B as −1 | `runs/controls/api-proof-mixed-cut-negative-b.yaml`, `controls/api-proof-mixed-cut-negative-b.patch` | `api-accounting.native-exact` |
| `clamp-invalid` | J9 | an invalid endpoint must be incomplete | accept an invalid endpoint by clamping B to zero | `runs/controls/api-proof-clamp-invalid.yaml`, `controls/api-proof-clamp-invalid.patch` | `api-accounting.native-exact` |
| `join-lifetimes` | J9 | a cross-lifetime interval is incomplete | join the old and the new process lifetimes | `runs/controls/api-proof-join-lifetimes.yaml`, `controls/api-proof-join-lifetimes.patch` | `api-accounting.native-exact` |
| `late-install` | J9 | fresh-prefix startup Q ≤ A − F | install the observers after the first startup requests | `runs/controls/api-proof-late-install.yaml`, `controls/api-proof-late-install.patch` | `api-accounting.native-exact` |
| `future-times` | J9 | `J9 restart: host clock bound`, the restart clock assertion | move the restarted listener's served start and cut beyond host_after, only where its inbox prefix ends in `_restart` | `runs/controls/api-proof-future-times.yaml`, `controls/api-proof-future-times.patch` | `api-accounting.native-exact` |
| `first-reset-gate-only` | J10 | both parked before closure | let the second selected reset request bypass its closed gate | `runs/controls/api-proof-first-reset-gate-only.yaml`, `controls/api-proof-first-reset-gate-only.patch` | `api-accounting.native-exact` |
| `reset-deletes-only` | J10 | exact nonzero create count | count deletes and omit creates | `runs/controls/api-proof-reset-deletes-only.yaml`, `controls/api-proof-reset-deletes-only.patch` | `api-accounting.native-exact` |
| `legacy-channel-list` | J3 | raw page deltas and the native failure | use `js.ConsumerNames` and hide the timed-out page | `runs/controls/api-proof-legacy-channel-list.yaml`, `controls/api-proof-legacy-channel-list.patch` | `api-accounting.native-exact` |
| `double-answer` | J1 | J1's closing cut: the doubled answers make R exceed A, which the cut's reading rejects before the exact delta is read | count every API answer twice | `runs/controls/api-proof-double-answer.yaml`, `controls/api-proof-double-answer.patch` | `api-accounting.native-exact` |
| `publish-as-attempt` | J4 | excluded publish A, R, F zero | count a denied stream publish as an API attempt | `runs/controls/api-proof-publish-as-attempt.yaml`, `controls/api-proof-publish-as-attempt.patch` | `api-accounting.native-exact` |
| `next-as-attempt` | J4 | excluded NEXT A, R, F zero | count a denied NEXT as an API attempt | `runs/controls/api-proof-next-as-attempt.yaml`, `controls/api-proof-next-as-attempt.patch` | `api-accounting.native-exact` |
| `balance-as-inflight` | J6 | the balance is not in flight | serve the unresolved B as requests in flight | `runs/controls/api-proof-balance-as-inflight.yaml`, `controls/api-proof-balance-as-inflight.patch` | `api-accounting.native-exact` |
| `observer-refuses-native` | J5 | counts-on and counts-off native parity | return an observer-made error before the native client call | `runs/controls/api-proof-observer-refuses-native.yaml`, `controls/api-proof-observer-refuses-native.patch` | `api-accounting.native-exact` |
| `operation-per-request` | J2 | one compound outcome | count a final operation outcome for each SDK request | `runs/controls/api-proof-operation-per-request.yaml`, `controls/api-proof-operation-per-request.patch` | `api-accounting.native-exact` |
| `double-attempt` | J1 | exact native attempt delta | count every API attempt twice from J1's first fixture call, at the counting site, which still reports once; a wider load interval is no detection | `runs/controls/api-proof-double-attempt.yaml`, `controls/api-proof-double-attempt.patch` | `api-accounting.native-exact` |
| `double-coded-answer` | J1 | J1's closing cut: the doubled coded answers make R exceed A, which the cut's reading rejects before the exact delta is read | count the nonzero coded answer twice | `runs/controls/api-proof-double-coded-answer.yaml`, `controls/api-proof-double-coded-answer.patch` | `api-accounting.native-exact` |
| `publish-as-refusal` | J4 | excluded publish F zero | count a denied stream publish as a proved API refusal, through the bank's reporting refusal counter | `runs/controls/api-proof-publish-as-refusal.yaml`, `controls/api-proof-publish-as-refusal.patch` | `api-accounting.native-exact` |
| `next-as-refusal` | J4 | excluded NEXT F zero | count a denied NEXT as a proved API refusal, through the bank's reporting refusal counter | `runs/controls/api-proof-next-as-refusal.yaml`, `controls/api-proof-next-as-refusal.patch` | `api-accounting.native-exact` |
| `missing-endpoint` | J9 | a missing endpoint is incomplete | remove the exported closing native cut | `runs/controls/api-proof-missing-endpoint.yaml`, `controls/api-proof-missing-endpoint.json` | `api-accounting.completeness` |
| `missing-lifetime-part` | J9 | the four-part identity is required | remove one numeric identity part from the exported native cut | `runs/controls/api-proof-missing-lifetime-part.yaml`, `controls/api-proof-missing-lifetime-part.json` | `api-accounting.completeness` |
| `drop-coded-answer` | J1 | exact coded-answer delta | omit a native coded answer from J1's first fixture call, at the counting site, which still reports it | `runs/controls/api-proof-drop-coded-answer.yaml`, `controls/api-proof-drop-coded-answer.patch` | `api-accounting.native-exact` |
| `wrong-raw-caller` | J1 | exact raw caller delta | give a raw observation another caller | `runs/controls/api-proof-wrong-raw-caller.yaml`, `controls/api-proof-wrong-raw-caller.patch` | `api-accounting.native-exact` |
| `swap-operation-kind` | J1 | the native operation kind and outcome | move `api` and `publish` operation outcomes between kinds | `runs/controls/api-proof-swap-operation-kind.yaml`, `controls/api-proof-swap-operation-kind.patch` | `api-accounting.native-exact` |

The proof Job's driver records the native command's exit and the per-case ledger, then runs the consumer-reader copies with the normal `envoy-judge`.
`TestAPIProofRejectsAnUnmatchedControlFailure` rejects an unrelated apply, compile or missing-evidence failure for every native control.

### The clauses of h-v-api-accounting

Side A's external-test primitive writes no `comparison` for this run, so `api_proof.go` judges the six clauses from the end record: the record of the finalizer `api_accounting.proof` (the ledger, the archive, the J9 completeness copies and a control's match) and `execution.extension`.
Plan v52 (line 1320) requires of the normal run "the exact native command, all J1-J10/counts-off rows, every native assertion passing, complete artifacts, this exact head and all declared controls"; the clauses split that so:

| Clause | Passes when | Otherwise |
| --- | --- | --- |
| `api-accounting.head` | the record's harness commit is a full commit, and the finalizer's and the extension's `source_commit` are that same consumer head | another head's result fails; a harness commit that is not a full commit is incomplete |
| `api-accounting.cases` | J1 to J10 and the counts-off rows all executed in go test's output and the export, none skipped or absent, and `go test` ran the named test | a case absent, skipped or not run to its end, or no test run, fails; no exit or no export is incomplete |
| `api-accounting.native-exact` | the command exited 0, its root test and every case passed, and no native assertion failed | any of those fails |
| `api-accounting.completeness` | the J9 completeness copies read pass: on the run's own native cuts, on a source control's unmodified run's, and on an input copy only where its named check passes | a check that fails fails, and an input copy whose named check does not pass fails, as that control expects; an incomplete reading is incomplete |
| `api-accounting.controls` | a normal run applies no control: no control in the record, the extension or the knobs; a control run's named control matched, its target case ran and its named assertion failed while the unmodified run passed | a control on a normal run, or an unmatched control, fails, so an unrelated failure never satisfies `expect_fail`; a control whose evidence is missing is incomplete |
| `api-accounting.artifacts` | the export's archive is stored, the export started, finished and complete, every expected artifact stored, and the stored export holds a binary record, hashed before cleanup, of the listener's observation build, Dispatch and the counts-off listener, and S evidence of each of J1 to J10 | any missing fails; a judge with no reader of the attempt's store is incomplete |

A record with no finalizer `api_accounting.proof` leaves every clause incomplete.

### The four ordinary-load controls

Each runs an isolated stated fixture with the same-head native proof as its prerequisite, and saves the unmodified row's attempt slack (A − F) − (Q_lo + D_lo), answer slack Q_hi − R and per-code slack P_hi,k − R_k, and the actual induced change.
The mutation must cross its recorded relation: a copy that only widens an S interval, never crosses the relation or only times out is no passing control.

| Control run | Fixture | Required failure | Expected failing clause |
| --- | --- | --- | --- |
| `runs/controls/traffic-late-install.yaml` | a fresh lifetime, nonzero missed startup requests and no unrelated unresolved work | the paired fresh-start row's Q_lo + D_lo ≤ A − F crossed by more than its saved attempt slack | `traffic.api-cumulative` |
| `runs/controls/traffic-denied-raw-as-refusal.yaml` | raw denied API attempts after their denial records are visible, the denied count above the measured slack | the induced difference exceeds the saved attempt slack | `traffic.api-cumulative` |
| `runs/controls/traffic-double-answer.yaml` | an isolated coded row that finishes every expected request and reply, with no unrelated later traffic | R ≤ Q_hi and R_k ≤ P_hi,k crossed | `traffic.api-cumulative` |
| `runs/controls/traffic-unmapped-denial.yaml` | a mapping removed that owns an actual nonzero denial | the denial is unattributed | `traffic.api-attribution` |

The exact double-attempt, omitted late F and excluded-operation faults stay in the own-head J proof even where ordinary intervals are wider.

### The ten reader copies

Each mutates the saved real cut fields or raw samples of an immutable successful same-head `h-v-traffic` result, with the source's hash and the exact transformation recorded; each is a labelled derived fixture, never a real capture.
`envoy-judge -copy <id>` applies it, and `TestAPICutsKeepTheirLifetimeAndRejectIncompleteEvidence` and the traffic judge report each invalid form incomplete.
These copies are added consumer checks: they never replace the compiled native J controls.

Each file is the copy's definition, which `api_compare.go` embeds and registers as the copy kind of its `id`: its `check`, its `expected_clause` and its `transformation.op` (`mix_cuts`, `remove_part`, `duplicate_part`, `part_out_of_range`, `remove_cut`, `decrease_counter`, `raise_balance`, `clamp_balance`, `change_identity` or `cut_time_past_host`).
The op changes the closing cut of the first interval of two complete cuts that it can change, and leaves every status, verdict and slack the reader wrote; the copy expects exactly its clause.
The readers judge each cut, interval and sample again from its fields: the cut's reasons from its parts, times, validity, families and totals; the interval from its lifetime's cuts by index; the sample from its values and its cut.
Evidence the record reports complete or a pass that its fields make incomplete fails, so the copy fails its clause and the clauses that need it (`clauses.go`); evidence the record itself calls incomplete stays incomplete.
An interval whose endpoints carry two lifetimes' parts or served starts is `endpoint_incomplete`: comparison-v1 holds no reason of its own for a join.
`TestTheTrafficReaderCopiesFailTheirClause` judges each committed copy of a record made from the contract capture's lifetimes: its clause fails, the clauses its failure blocks fail, and every other API clause passes.

| Copy | Mutation | Expected failing clause |
| --- | --- | --- |
| `controls/traffic-reader-mixed-cut.json` | an incoherent tuple from two captured cuts | `traffic.api-coherent` |
| `controls/traffic-reader-missing-part.json` | one numeric identity part absent | `traffic.api-coherent` |
| `controls/traffic-reader-duplicate-part.json` | the same part repeated, even with an equal value | `traffic.api-coherent` |
| `controls/traffic-reader-out-of-range-part.json` | a part that is not a uint32 integer | `traffic.api-coherent` |
| `controls/traffic-reader-missing-endpoint.json` | the closing cut absent | `traffic.api-interval` |
| `controls/traffic-reader-counter-reset.json` | a counter that decreases inside one lifetime | `traffic.api-interval` |
| `controls/traffic-reader-invalid-balance.json` | R + F > A, or a stored B that differs from A − R − F | `traffic.api-coherent` |
| `controls/traffic-reader-clamped-balance.json` | invalid evidence falsely reported complete after a clamp | `traffic.api-coherent` |
| `controls/traffic-reader-join-lifetimes.json` | endpoints from two different identities | `traffic.api-interval` |
| `controls/traffic-reader-future-time.json` | a served start or cut beyond the independent host upper bound | `traffic.api-coherent` |

The API clause dependencies are those of `clauses.go`: `traffic.api-interval` needs `traffic.api-coherent`; `traffic.api-cumulative` needs `traffic.api-coherent` and `traffic.api-attribution`; `traffic.series` needs every API leaf, `traffic.operation-outcomes` and `traffic.api-source-proof`.
A primary invalidity gives its exact leaf failure, and a downstream row names `blocked_by` and the declared closure, never a false pass or an unrelated new failure.

## Committed census coverage (H10B)

This replaces the old blanket rule of no reset and no census change; it changes neither the delivery behavior nor the profile workload.
Ordinary exact-load windows stay stable.
The named reader cases below run isolated, after the profile's producers stop, in Jobs and stream state of their own; their stop, delete and purge operations are allowed only in those cases' run files, never as profile faults.
The service durables' floor checkpoints share the bucket `envoy_census`, so the reset and erasure cases compare census and recipient evidence only, never floor totals across a bucket erasure.

### The authoritative record and the program observations

A census comparison is one authoritative harness record and, beside it, each program's observations.

| Part | Field | Literal at this head and its source |
| --- | --- | --- |
| Authoritative record | stream identity | the record's `stream` (`internal/censusstate/records.go`), the stream's `bus.StreamIDMetadataKey` identity |
| Authoritative record | bucket incarnation | the creation time of the stream `KV_envoy_census`, from the harness's own stream info read |
| Authoritative record | baseline sequence and writer time | the record's `baseline_sequence` and `baseline_written_at`, the writer's UTC wall clock |
| Authoritative record | frontier F, awaited identities | `frontier`, `awaited` (at most 256 sequences, each at or below F) |
| Authoritative record | committed U | `uncounted` |
| Authoritative record | commit revision and nonce | the KV entry's revision of `census/frontier`, and the record's `nonce` |
| Authoritative record | the read | the harness's own user reads `census/frontier` from the bucket's leader and records the read's time |
| Normal program observation | U, baseline sequence, baseline time | one scrape's `envoy_stream_messages_uncounted_total`, `envoy_stream_census_baseline_sequence` and `envoy_stream_census_baseline_timestamp_seconds`, with the scrape's start and end times; no incarnation and no nonce |
| Tagged program observation | served incarnation, revision, nonce | `GET /test/census`: `served`, `epoch`, `bucket`, `record.revision`, `record.nonce` and the record's other fields |

- **One committed snapshot.**
  U, the baseline sequence and the baseline time are one committed snapshot, never a mix of local clocks or scrapes.
  The baseline identity is the stream, the sequence and the real writer time: a changed time opens a segment even where the sequence is unchanged.
  An incarnation change with missing or contradictory baseline evidence is incomplete.

- **A normal build.**
  The harness reads the committed record with its own user and records the commit and read time; one later scrape, started after that commit, must serve U, the baseline sequence and the baseline time equal to that snapshot.
  A lower, stale or mismatching sample holds S3; no match by the bound is incomplete.

- **A tagged build** (C3, C4, C5, `uncounted_window` and the contract captures).
  The control's census read also names the served incarnation and the nonce and revision, required only there.

- **Both kinds** keep the independently read committed record, the stream, removal and awaited completion, and the baseline identity.
  An old nonzero U never wins a maximum in a new baseline.
  A listener whose current incarnation holds no record serves no U or baseline sample (`internal/censusstate/series.go`), and the reader records that absence, never a zero or a stale sample.

### Completion

Completion is per independently observed scripted or stored identity through the fence, never a topic match, a quiet time, an empty consumer or F alone.

- For each retained identity, the current commit covers it and it has left the awaited list through a completed count.

- A proved removal enters U once, by a successful commit; the record keeps the raw record, its nonce and the stream-read proof (no message, the stream's first sequence, the next get).

- A timeout, a denial or an error proves no removal.

- Awaited entries above an unrelated fence never justify dropping a required identity, and the reader imposes no whole-stream silence, no F equal to the stream's last sequence and no empty unrelated awaited list.

- Every stored background identity, from the independent ordered stream consumer, is in the compared fence, never called unscripted noise.

`TestCensusCompletionRequiresCommittedIdentities` covers F ahead but still awaited, a retained redelivery, a failed reconciliation, a proved removal once, an uncertain or repeated nonce, an empty consumer with retained data, and over-bound or truncated awaited inputs.
Missing final coverage fails ordinary load.

### Segments and local counts

- **The recipient and stored-size histograms are each listener's own.**
  The reader sums each process's observed increment within its segment, keeps a stopped process's last observation, and uses the kill fence for a killed process.

- **Repeats.**
  A clean holder stop repeats nothing.
  A kill, a hold-expiring pause or a consumer-leader move before a commit can repeat only the explicitly identified counted-but-uncommitted batch, at most 256 distinct identities, never a blanket allowance; a leader move after a commit repeats nothing.
  The record keeps the pin id and the batch evidence, and an unexpected unproved holder change or reset makes an ordinary comparison incomplete.

- **U is the maximum of the compared copies within the same segment, never their sum.**

- **Resets are process-local increments of `envoy_stream_census_resets_total`, summed by process generation.**
  API counters and identity parts are never summed across lifetimes.
  The live-session and role gauges keep no stopped-process sample.

`TestCensusSegmentsKeepLocalIncrementsAndCommittedTotals` reads real batch and record captures and derived repeated-batch cases, rejects an unexplained blanket 256 allowance, and covers both the normal served-U equality proof and the tagged nonce and incarnation proof.

### Record-only loss and full erasure

- **Record-only loss**, with a surviving census consumer, starts from that consumer's saved `AckFloor.Stream` boundary and a fresh real writer time.
  One winning new-record writer adds one reset; U starts at zero before new classified holes.
  A removal below the new floor during the loss cannot be reconstructed; one above the floor counts in U.

- **Full erasure**, the bucket and the census consumer both absent at an all-listener restart, starts at the stream's current first sequence, with unknown earlier coverage, no recovered history and no reset.
  More than 256 retained old messages can be counted again; old and new histogram and U history are never joined as exact, and the hand-over bound does not apply to this recount.

- **The writer time is the record's own.**
  Never a stream's creation, a process start or a metric's fake time; normal commits and the nonce read-back keep that writer time.

- **A reset is a segment boundary, never a negative rate.**

### Eligibility

The harness never clones the listener's recipient judgment as a second predicate.
For normal scripted registrations it records the deliberately eligible recipient sets and the actual stored identities; for retained-old-row cases it declares the expected exclusions and positive controls independently, then verifies the actual stored-row delivery-filter premises.

- The long-lived known and interest lifetime rules stay, eligible stopped records among them; gone or live host state alone is no cutoff.

- Candidates are deduplicated and the envelope's sender is excluded.

- Direct delivery to an own old project agent subject is kept only for a known row or record: an unknown id makes no session.

- A role-marked forward counts as `role`, never as the holder's `session`; cursor, expiry, resume and take-over subjects count for no session or role recipient.

- A service durable needs a `durable_name` and a matching or unfiltered subject and is neither a session `s-` consumer nor the census; name-only `p-` and ephemeral consumers are excluded.

- LIST pages hold 256 and API NAMES pages 1024.

For C1, the case driver's seeder reuses the `storeRawRow` pattern of `cmd/listener/recipients_lost_lane_test.go`: it marshals an exported `store.Interest` and puts the older row through the harness's own interest-bucket user after the normal registration.
Side B's tagged read-only `recipient-row-observed` report gives each listener's cached full row and its hash, the known-session topics and the delivery-filter judgment, from the same filter delivery uses, with no production route; readiness also proves that no independent matching known-record path admits an excluded fixture again.
`TestTheHarnessCountsEachStoredMessagesEligibleRecipients` extends its declared-fixture rows for these cases; a metric is never fixture readiness.

### The reader cases

| Row | Case | Run file | Required setup and observations |
| --- | --- | --- | --- |
| C0 | stable profile | `runs/h-v-recipients.yaml` | A normal build: the scripted set of every producer, family and kind, then the unchanged ten-minute provisional profile. The census holder, consumer and record stay stable; scripted recipients compare exactly and profile family counts within 1%. An unexpected unproved repeat or reset is incomplete, never an allowance. |
| C1 | stored-row eligibility | `runs/h-v-recipients-eligibility.yaml` | Each excluded fixture registers normally with only its own inbox and a non-matching literal topic; then old `store.Interest` rows are seeded and `recipient-row-observed` is armed and read on both tagged listeners, with their cached full-row hashes. For `notifications.team.judged-squad`: `notifications.>` and `*.team.>`; the actual controller lane without its role; `notifications.envoy.exceptions.foo.bar` for the pair `notifications.envoy.exceptions.foo.*` and `notifications.envoy.exceptions.*.bar`. That exact subject is added to the private test stream with keeper retention confirmed. Excluded count 0 and each literal positive control count 1 are declared before any metric is read; the topic match, the filter exclusion and the positive inclusion are confirmed before the publish. |
| C2 | awaited evidence | `runs/capture-contract.yaml` and saved-reader cases | A nonempty recorded awaited list, captured through the census's start and count barriers before reader code. A retained scripted identity at or below F but still awaited is pending, never completion. The exact no-message, first-sequence and next-get proof plus the committed U classify a removal once; a timeout, a denial or a failed reconciliation keeps it pending or incomplete. Reader and capture evidence, never a kill added to the profile. |
| C3 | record-only loss | `runs/h-v-recipients-record-loss.yaml` | Stop the profile producers. Hold every listener at `census-before-fetch` after a committed batch; publish three, purge the middle one, release within the pin's TTL and settle U > 0 with the retained identities counted and both listeners current. Save the metrics and the census consumer's floor. `SIGTERM` both, delete the bucket only, remove a retained message already below the floor, restart both and store a fresh marker to win a pin. New record: one summed reset, U = 0, the removal below the floor counts nothing. Repeat three-and-purge-the-middle above the new floor under holds; settle another set: U = 1 and every retained new identity once. A segment, never a negative reset rate. |
| C4 | full erasure | `runs/h-v-recipients-full-erasure.yaml` | Save a completed segment with U > 0. Append and settle 300 fixtures after every earlier hole and keep them. `SIGTERM` all; delete the bucket and the census consumer; remove a prefix past every earlier hole, leaving 258 counted fixtures; add seven fresh messages and delete one unread interior message. Save the first sequence, restart all with no local state, and wait for committed coverage. The new segment counts the 258 retained and six fresh once, U = 1 for the new interior hole alone, no prefix count and no reset. More than 256 repeated retained observations is an exact identity and count property, never a 1% tolerance. Unknown pre-baseline history; no exact joined total. |
| C5 | same sequence, new time | `runs/h-v-recipients-same-sequence.yaml` | Repeat full erasure with no stream message deleted. Record host time T1 just before the restart and T2 just after both current baseline observations. The same sequence; a later real writer time within [T1, T2], served identically from both committed snapshots. A changed time alone opens another segment; no API or metric fake clock supplies it. |
| G1 | two-process binding | `runs/h-v-traffic-binding-owned.yaml` | A tagged process A with nonzero sessions and roles; A2 with the same machine id and its own instance and prefix. While A has fresh evidence, A contributes and A2 serves no samples, not zero samples. `SIGTERM` A; wait for A2's positive binding evidence and `relaying=true`; A2 contributes the stated counts. A machine-id-only copy double-counts before the stop and fails. |
| G2 | binding evidence expiry | `runs/h-v-traffic-binding-expiry.yaml` | Establish A's positive evidence; hold only its binding consumer-info replies while other traffic and PING stay usable. Delete and recreate the binding durable so A2 gets positive evidence. From A's last actual positive evidence, advance only A's metric clock to +45 s, trigger the normal probe and wait for a failed `binding-read-settled` despite a nil probe result. Advance to the 90-second boundary: A serves no gauge contribution and A2 is correct; A's delivery-owned state is unchanged and no expiry-made `relaying=false` appears. A real role delivery reaches A2. A wrong nil-return refresh at 45 s still contributes at 90 s and fails. Real API cut times are bracketed independently, and the real census baseline time is unchanged. |

The record-loss and erasure Jobs use real clocks, two or more listeners on the harness's own cluster, and census holds that end within the pin's TTL.
At a case's final census observation, the listeners hold before the next fetch after every counted message is committed, the observation is taken, and then they stop cleanly.
The stream's actual first sequence is checked before and after each deliberate restart; an unintended retention change fails the row.
The census cases publish their own messages on `notifications.team.envoyload-census-case`, a team topic the stream captures and no session follows.
C1's controller lane is the lane of a project of the case's own, `envoyload-c1`, as `bus.ControllerNoticeLane` builds it from `contracts.ControllerRoleToken`: no session of the run holds or claims its role.
The pin TTL the holds end within is the census durable's `PinnedTTL`, read from its consumer info on the observer connection when a case that holds starts.
C0 makes no change, so its stream is the observer connection's reads: the committed record (`NATSCensusCommitted`), the stream's bounds and the census durable; it starts once the first generations answer, so its reads before `ReaderCaseDriver.Profile` come before the profile's first phase, and the act once the producers stop waits for it.
Every other case needs the harness's own connection for its changes, which side A's driver does not give yet (`ReaderCaseDriver.HarnessConn`), and its record names it.
The case drivers' `TestCensusReaderCasesKeepTheirScopedMutations` and `TestGaugeCasesHoldOnlyTheirMetricClock` own the case setups; the comparator's census and freshness reader tests use their inputs.

## Binding freshness affects metrics only (H10C)

- **A contribution** to the live-session and role gauges needs the existing delivery-owned state true, the process not stopping, and positive binding evidence younger than 90 seconds for the current binding generation and subscription subject.

- **Positive evidence.**
  A bind or rebind comes from the immutable private holder of the listener's binds, never from a changed ownership setter.
  A successful current-generation consumer-info read refreshes at its monotonic read start.
  A failed, skipped, old-generation, old-subject or nil-probe-only result refreshes nothing.

- **The expected freshness comes from the actual successful binding and read events**, never from the collector's freshness stamp, which a fault can change.

- **No sample is distinct from a sample of 0.**
  An unclean transition may keep the old contribution only within its 90-second evidence bound.

- **Metric expiry changes nothing else**: no delivery-owned or `relaying=false` transition, and no new periodic probe.

- **The response-hold core.**
  G2 needs the reply holder outside `testing.TB`: side B extracts the existing `testnats.StartReplyHoldRelay` implementation to `internal/replyholdrelay`, with its context, error and `Close` API, and `testnats` keeps its wrapper.
  It forwards real requests, PING and other traffic and holds only A's selected binding-info replies.
  It is a fault tool, never the request recorder; a hold bypass or a missing failed-read report fails the case's setup.

`TestBindingGaugeContributionsUseOnlyPositiveEvidence` covers absent against zero, expiry at 90 s, read start against delayed completion, skipped, failed and nil probes, an old generation or subject, unchanged delivery state, and the isolation of the real API wall time and the census baseline time.
The positive G1 and G2 captures come before these readers.

## The thirteen census and freshness copies

Each kind is fixed here.
A runtime copy is a compiled fault: `controls/<id>.patch` and `runs/controls/<id>.yaml` on an isolated head copy, whose unmodified setup must pass; the patch changes only measured behavior, never expected inputs, assertions or independently recorded native evidence.
A reader copy is `controls/<id>.json`, applied by `envoy-judge -copy <id>` to an immutable successful result.
No copy rescues a failed original: every original C and G row must pass.

| Copy | Kind | Row | Mutation | Expected failing clause |
| --- | --- | --- | --- | --- |
| `recipients-topic-only` | runtime: `runs/controls/recipients-topic-only.yaml`, `controls/recipients-topic-only.patch` | C1 | count the explicitly excluded topic-matching rows | `recipients.eligibility` |
| `recipients-sum-uncounted` | reader: `controls/recipients-sum-uncounted.json` | C3 | sum both replicas' nonzero U | `recipients.committed-uncounted` |
| `recipients-stale-reset` | reader: `controls/recipients-stale-reset.json` | C3 | reuse the pre-reset U in the new segment | `recipients.record-loss` |
| `recipients-negative-reset-rate` | reader: `controls/recipients-negative-reset-rate.json` | C3 | report the decrease as a negative rate | `recipients.record-loss` |
| `recipients-join-erasure` | reader: `controls/recipients-join-erasure.json` | C4 | join the erased segments as one exact history | `recipients.full-erasure` |
| `recipients-cap-recount` | reader: `controls/recipients-cap-recount.json` | C4 | cap the exact repeated retained identities at 256 | `recipients.full-erasure` |
| `recipients-recover-history` | reader: `controls/recipients-recover-history.json` | C4 | invent erased counts, U or reset history | `recipients.full-erasure` |
| `recipients-erasure-reset` | reader: `controls/recipients-erasure-reset.json` | C4 | add a reset for both objects missing | `recipients.full-erasure` |
| `recipients-stream-created-time` | reader: `controls/recipients-stream-created-time.json` | C5 | use the stream's creation in place of the bracketed writer time | `recipients.baseline-clock` |
| `recipients-ignore-awaiting` | reader: `controls/recipients-ignore-awaiting.json` | C2 | accept frontier-only completion while a retained fixture identity is awaited | `recipients.completion` |
| `recipients-failed-read-removal` | reader: `controls/recipients-failed-read-removal.json` | C2 | class a timeout or a denial as a proved removal | `recipients.completion` |
| `binding-machine-only` | runtime: `runs/controls/binding-machine-only.yaml`, `controls/binding-machine-only.patch` | G1 | count by machine id, not by fresh contributing process | `traffic.binding-gauges` |
| `binding-nil-refresh` | runtime: `runs/controls/binding-nil-refresh.yaml`, `controls/binding-nil-refresh.patch` | G2 | refresh the metric evidence on a nil `durableProbe` return with no successful native read | `traffic.binding-freshness` |

## The probe and its stops (H11)

`h-v-probe` runs the probe built with `-tags=envoy_observation_test`, since `ENVOY_PROBE_CONTROL_ADDR` and the stops' controls exist only in that build.
The listener uses the observation build's native-clock mode described below.
The probe still uses `clocktest.Fake`, whose timers never fire by themselves, so `probe_clock.go` drives only the probe's clock at real-time pace through `/test/clock`.

- **Seeding.**
  Before the probe's first send the pacer sets the clock to the harness's wall clock, then every 100 ms moves it forward to the wall clock's reading, never back, and reads it with `GET /test/clock`.
  The record holds each move's request time, answer time and the clock's reading.

- **Within 1 s.**
  The probe's clock stays within 1 s of the wall clock at every read; a read outside 1 s fails the run.
  Each move and read has a one-second wall-clock HTTP deadline, and a deadline failure outside the planned down interval fails the run and cancels the pacer.

- **The form of the clock call.**
  The probe's control takes both forms on `POST /test/clock`, a set to a moment (`{"set": time}`) and an advance (`{"advance": D}`), and answers each as `GET /test/clock` does (`cmd/envoy-probe/clock_observation.go`; `cmd/envoy-probe/README.md`, "The observation build").
  That README says to move a running process's clock only forward.
  The head capture of the probe's control, `captured/head-<sha>/probe-control/`, is not committed at this head.

- **The evaluator** scrapes the probe every 10 s, the listener and Dispatch every 60 s, evaluates rules every 30 s and reads `/api/v1/alerts` and `/api/v1/rules` every 5 s (side A's `evaluator.go`).
  A rule whose series a `before_counters: true` build does not serve is `not_served` and fails nothing; for every other build it fails the run.

| Row | Stop | Timed to | After |
| --- | --- | --- | --- |
| P1 | the role path alone, by releasing the claim | the first role receipt line after the phase starts | the claim is released within 1 s of that line, and claimed again after 3 minutes |
| P2 | both paths, by holding receipts | the first receipt line | the hold starts within 1 s and ends after 3 minutes |
| P3 | sends paused (the pacer keeps running) | the first send line | the pause starts within 1 s and the sends resume after 3 minutes |
| P4 | the process ended | the first send line | the pacer stops and joins, `SIGKILL` through the run's probe control within 1 s, no clock read while it is down; after 3 minutes the run file's next probe generation starts with its sends paused, its clock is seeded, a new pacer generation starts, and sends resume only after the first successful clock read |
| P5 | a receipt at 58 s | three phases of the probe's scrape (just after, between, just before), read from Prometheus's `lastScrape` | one message answered at 58 s at each phase, each on a process P5 starts: at its phase's first send line it ends the run's process as P4 does but at once and starts the run file's next probe generation at the moment that generation's target's `lastScrape` gives for the first two phases, and after those two receipts it does so again for the third phase, each start timed by `ProbeGridStart` |

The stops act on the probe the run starts itself, through the run's probe control (side A's `ProbeControl`, `EventContext.Probe`).
The paced probe's first process is the generation the run started before its rule evaluator, taken as it is, since the run chose the moment it started and a process's start sets its send grid; each process P4 and P5 start is the run file's next generation, which the control's `StartNext` starts once its `Kill` has ended the one before (`ProbeStarterOf`).
Each process's control client (`ProbeControlClient`) calls its generation's control address, and its lines follow its generation's spooled standard output.
So a run of P4 and P5 names four generations of the probe: the run's first, two for P5's starts and one for P4's.
P5's record keeps each of its restarts as an event of its own: `first_restart_event`, which starts the process its first two phases run on, and `restart_event`, for its third phase.

`TestEachProbeStopIsTimedToItsPhase` holds P1 to P5 on lines it writes, P4 also on a fake of the run's probe control, P5's two timed starts each at its grid moment with a row whose slipped start misses a phase, and P1, P2, P3 and P5's hold of a receipt to 58 s also on the head capture's lines and answers (`probe-control/`), each captured call replayed in the capture's order; the capture kills no probe and has no Prometheus, so P4, P5's restarts and P5's `lastScrape` are on the test's own.
`TestTheProbeControlClientReadsEachCapturedAnswer` reads each answer of `probe-control/` with the lines its call caused, fails each changed answer as its call would fail, and reads the normal build's refusal of `ENVOY_PROBE_CONTROL_ADDR`; `TestThePacedProbeClockFollowsTheWallClock` runs on real processes.
The stops are the live alert controls of `h-v-probe`: each makes its alert fire, and normal delivery makes none.
The probe's receipts, hand-over receipts, open receipts and moves compare as H10 says.

The judge decides two clauses of `h-v-probe` from `comparison.probe` itself, judged again from its own fields (`probe_control.go`); each is incomplete where a field it reads is null or absent, and fails where a condition breaks.

- **`probe.intervals`.**
  The run's evaluator scraped the probe at most every 10 s and the listener every 60 s, and evaluated the rules every 30 s (`intervals`, as the evaluator's record holds them).
  The probe's lines show each path sent on a grid of 15 s, every two sends of one process a whole number of 15 s apart and some two exactly 15 s apart, and each overdue message counted 60 s after its send (`paths[].sends`, `paths[].overdue`).

- **`probe.delivery-each-15s`.**
  Each path records a receipt at least every 16 s, the probe's 15 s and the 1 s within which the pacer holds the probe's clock to the wall clock, from its first send to its last (`paths[].sends`, `paths[].receipts`).
  The stops' windows excuse a longer gap on their paths: P1's on the role path, P2's, P3's and P4's on both, from `action_at` to `ended_at`; each message P5 held on its path, from its send to its receipt; and P5's restart on both, from its kill to the next process's resume.
  A gap fails where the stretch of it no window covers is longer than 16 s; a stop whose window the record cannot tell leaves the clause incomplete.

## Run rules of side B

`run_rules_counters.go` registers these rules with `run.go`'s registry; `TestACountersRunFileRefusesWhatItsChecksForbid` has one refused row for each, and the same event accepted in a run of side A's checks.

- `plant_unrelayed_at_bind`, the one maker that arms `relay-before-first-start`, only in a run of `clauses.go`'s variant `unrelayed_plant` (`VariantUnrelayedPlant`) that is a `must_pass` control of `h-v-events` with observed builds (`envoy_observation_test`) for every listener generation, the relay log on, an ordinary session at every listener and complete arm-set and log evidence: `runs/controls/events-binding-unrelayed.yaml` (`counters-unrelayed-plant-only-in-its-control`).
  The plant alone triggers the rule: a run of the variant with no plant passes it, and the judge reads that run's `events.unrelayed-population` incomplete.

- No consumer-delivery session on the edge listener.

- No move event in a run of `h-v-counters`.

- No phase that tells a silenced session to answer again in a run of `h-v-counters`; the one exception is `forget_then_complete`'s session.

- No unscoped listener, server, consumer or bucket change inside an ordinary exact-load window; only the named H10B and H10C cases after the profile's producers stop, and their tagged capture fixtures.

- No `uncounted_window` or `repair_at_confirm` in a run whose listeners lack `envoy_observation_test`.

- No kill of the server the taps use (`observer_server`).

- In a run that compares the census, a purge or a message delete goes only once the census consumer's floor passes the last sequence it removes; the scoped H10B cases and `uncounted_window` are the declared exceptions (`TestEveryRemovalInACensusRunWaitsForTheCensusFloor`).

- The knob `census_case` only in a run of `h-v-recipients`, its value one of the census cases of `census_cases.go`: `stable_profile` (C0), `stored_row_eligibility` (C1), `record_only_loss` (C3), `full_erasure` (C4) or `same_sequence_new_time` (C5).
  Every case but `stable_profile` needs the listeners built with `envoy_observation_test` and two listener replicas at least, and `record_only_loss`, `full_erasure` and `same_sequence_new_time` restart every replica as a later generation of its own.

- The knob `gauge_case` only in a run of `h-v-traffic`, its value one of the binding freshness cases of `binding_gauge_cases.go`: `two_process_binding` (G1) or `binding_evidence_expiry` (G2), with the listeners built with `envoy_observation_test` and A2 a second generation of A's machine.

- The knob `probe_stops` only in a run of `h-v-probe`: a mapping from a phase of the run to the stop of `probe_control.go` it makes, `P1` to `P5`, each once and none in the run's first phase, the normal delivery every stop follows.
  The probe is built with `envoy_observation_test`, whose control the stops use, and each start of a later generation of the program `probe` that `P4` and `P5` make needs a generation of its own: one for `P4` and two for `P5`, so a run of both names four.

- A `registration_refusal` whose cause the fault route makes (`cmd/listener/fault_refusal_<cause>.go`) only in a run whose listener build carries `tags: [envoyharnessrefusal]`, the refusal build, which never holds the count_at_send fault of `envoyharnessfault` (`counters-refusal-faults-need-the-refusal-build`); the maker also refuses such a cause at a listener whose recorded build lacks the tag.

- A `registration_refusal` of the cause `identity_issuer_unavailable` only in a run whose listener build sets the identity issuer pair `ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE`, the issuer one no server of the run serves: with no issuer the listener answers an identity token as any unknown bearer, 401, not the cause's 503 (`counters-issuer-refusal-needs-an-issuer`). The harness gives an edge listener no `ENVOY_OIDC_*` setting, which an edge refuses.

- A run of `h-v-api-accounting` is a run of `executor: api_accounting` with H10A's native command as written, `source_commit: head`, its mode's artifacts, no build and no harness control; a control names its committed file, owning case and failing step in the knobs `api_proof_control`, `api_proof_case` and `api_proof_step`, and expects its one clause (`api_proof_job.go`; refused rows in `TestEveryAPIProofRunFileParsesAndNamesItsControl`).

Side B's counters observer reads each of the three knobs and runs the case or the stops it names after the profile's producers stop, or in the phases it names; `run.go` leaves a knob of another side to that side's rule (`sideAKnobs`).

`run_end_stop` is the driver's own end of the run, no event of a run file, and no rule refuses it.

## Shared shapes, their writers and readers

Each shape side B reads or writes, with its writers, its readers and the test that holds it, named before the code.

| Shape | Writers | Readers, each with its test |
| --- | --- | --- |
| Attributed denial records | the NATS servers' error logs; the collector's immutable offset-addressed parts and its program map | `denial_logs.go` on the spike Job's real captures, then the joint captures (`TestDenialLogOffsetsDeduplicateCollectionNotEvents`, `TestDenialComparisonRejectsMissingProgramOrLogPart`, `TestServerDenialsAndJSONErrorsAreObservedSeparately`) |
| Raw API bank response and typed interval | the traffic change's coherent collector: native `/metrics` bytes, with host brackets | `api_cuts.go`, `api_compare.go`; `comparison.api`; the judge (`TestAPICutsKeepTheirLifetimeAndRejectIncompleteEvidence`, `TestAPIIntervalsUseBothBalances`) |
| Prefix, user, connection and lifetime map and zero-start evidence | side A's supervisor and auth; `program_lifetimes.go`; the native proof | reply and denial attribution, the API reader and the startup comparison, `comparison.api.lifetimes` (`TestAPILifetimeStartupIncludesEveryMeasuredConnection`) |
| Q, P_k and D samples before and after each cut | the one `internal/jsapitap` recorder, `reply_tap.go`, the complete server logs and the independent terminal drain | `api_compare.go`; the judge; `comparison.api.lifetimes[].samples` (`TestAPIOutsideSamplesBoundTheCutWithoutInventingS`, `TestAPIRepliesJoinOnlyTheirRecordedRequests`) |
| Native operation returns, apart from requests | the original operation boundary and its `api-operation-settled` report; the captured native results | `api_operations.go`; `comparison.api.operations`; the native J proof (`TestAPINativeOperationResultsNeverBecomeRequestEvents`) |
| The compiled catalogue and the native J ledger and control report | side B's test sink and `TestCaptureAPIObservationCatalogue`; the original native assertions and the accepted-publish S ledger | the contract capture's raw artifacts, `api_proof.go`, `api_proof_job.go`, `testdata/api-catalogue-v1.schema.json`, `testdata/api-proof-v1.schema.json`, the proof judge (`TestAPIProofRequiresEveryNativeCaseAndArtifact`, `TestAPIProofRejectsAnUnmatchedControlFailure`, `TestEveryAPIFieldHasItsDeclaredSourceAndLabels`) |
| The census committed segment and its completion and removal record | the census record and frontier, the snapshot and baseline series, the pin and stream proofs; the tagged control's incarnation and nonce where served | `census_evidence.go`, `settle.go`, `census_compare.go`; `comparison.census` (`TestCensusCompletionRequiresCommittedIdentities`, `TestCensusSegmentsKeepLocalIncrementsAndCommittedTotals`, `TestTheComparisonWaitsForTheRunToSettle`) |
| Full stored-row premises | a normal registration, then an actual interest-bucket old row, and the tagged `recipient-row-observed` report | the census case driver and the recipient comparator, with no copied eligibility policy (`TestCensusReaderCasesKeepTheirScopedMutations`, `TestTheHarnessCountsEachStoredMessagesEligibleRecipients`; the C1 Job) |
| Positive binding evidence and the metric-only clock | the listener's private bind holder and raw read event; the tagged report of the original state and of the read start's generation and subject | `binding_gauge_cases.go`, `binding_gauges.go`; `comparison.binding_gauges` (`TestBindingGaugeContributionsUseOnlyPositiveEvidence`, `TestGaugeCasesHoldOnlyTheirMetricClock`; the G1 and G2 Jobs) |
| The external-test executor, its finalizer and its artifacts | side A's generic executor and results hook; side B's `api_accounting` executor and observers | the one final result, the check and clause registries, every downstream schema (`TestExternalTestExecutionRetainsItsRealExitAndArtifacts`, `TestARunFileNamesItsBuildsPhasesEventsAndFault`) |
| The relay log records and their setting | the delivery change; the head capture saves them | `listener_log.go` (`TestTheListenerLogGivesEachRelayEvent`, `TestEveryRelayRecordCauseHasACapture`); the comparator (`TestReceiptsSplitByEachRelaysBoundary`, `TestTheBoundaryLiesInsideTheHarnessesBracket`, `TestEachReceiptIsGivenItsRelay`) |
| The missing-consumer line | the listener | `listener_log.go` (`TestTheListenerLogGivesEachMissingConsumerLine`); `restart_lost` and `repair_at_confirm` |
| The observation build, its barriers and its census read | the delivery change and the traffic change; side B adds `registration-before-confirm` | `repair_at_confirm` (`TestRepairAtConfirmDeletesOnlyAtTheBarrier`), `uncounted_window` (`TestTheUncountedWindowHoldsTheCensusBeforeAFetch`), `listener_control.go` (`TestTheListenerControlClientReadsEachCapturedAnswer`); `TestTheRegistrationBeforeConfirmBarrierHoldsOneRegistration` |
| The `relay-before-first-start` arm, engaged and discarded protocol and its final tagged audit | side B, in the existing observation control and the identity-start hook | the head capture's `binding-never-relayed/`; `listener_control.go`; `TestEveryNewRelayIdentityHonorsAnArmedStartHold`; the rows U1 to U17 |
| The complete child-output spool manifest | side A's `process_logs.go`, started before exec | `r7_evidence.go` and `listener_log.go` (`TestProcessLogSpoolsCoverTheWholeChildOutput`, `TestUnrelayedPopulationRequiresCompleteR7Evidence`) |
| The `/metrics` series of both branches and `cmd/listener/testdata/served-series.txt` | the delivery change and the traffic change | `compare.go` (`TestEverySeriesTheHeadServesHasAComparatorRow`); the baseline resolver |
| The refusal-cause markers of `docs/architecture.md` and `bus.SubjectFamily` | the delivery change and the traffic change | `refusal_events.go` (`TestEveryRefusalCauseOfTheDocsHasAMaker`); `TestTheScriptedSetStoresAMessageInEveryFamily` |
| The probe's control address, its `ENVOY_PROBE_*` settings, its two session identities and one JSON line per send or receipt | the delivery change; the head capture saves the actual lines and answers | `probe_control.go` (`TestEachProbeStopIsTimedToItsPhase`, `TestTheProbeControlClientReadsEachCapturedAnswer`); `probe_clock.go` (`TestThePacedProbeClockFollowsTheWallClock`) |
| The rules file, `alertrules` and the `promtool` pin | the delivery change | side A's evaluator, read by side B's probe and counter checks |
| The test build flags of both branches | the delivery change and the traffic change; side B checks their linker paths after each forward merge | side A's renderer passthrough, proved by side B's `TestTheRenderedBuildPassesEachFlagOfTheRunFile` |
| H10's receipt, bind and move record in `results.json` | `delivery_tap.go`, `ack_tap.go`, `listener_log.go`, `reads_binding.go`, `stream_reader.go` and the sessions' transcripts | the comparator (`TestReceiptsSplitByEachRelaysBoundary`, `TestOpenReceiptsLieBetweenTheirSets`, `TestTheBindRuleCountsEachGainsStarts`, `TestEachBindRecordAgreesWithTheHarnessReads`, `TestTheMoveExcessIsTheSumOfKMinusOne`, `TestTheMovesSeriesEqualsTheMovesTheHarnessMadeAndSaw`); the judge (`TestTheJudgeReadsEachCountersCheckFromItsRecord`); downstream readings of the excess and the moves, through `testdata/comparison-v1.schema.json` |
| `comparison` in `results.json` | `compare.go` and the readers above, after the settle | `judge_counters.go`; downstream readings ("Stable field paths"), through `testdata/comparison-v1.schema.json` |
| `api-proof.jsonl`, the executor's extension object and its finalizer `api_accounting.proof`'s record (each case's ledger, the export's archive, the J9 completeness rows, a control's match) | side B's sink in the native test; `api_proof_job.go` | `api_proof.go`; the judge of `h-v-api-accounting`; `testdata/api-proof-v1.schema.json` |
| `catalogue.json` | `TestCaptureAPIObservationCatalogue` | `TestEveryAPIFieldHasItsDeclaredSourceAndLabels`; `testdata/api-catalogue-v1.schema.json` |

## Side B's event catalogue

Each name between the two markers below is an event of side B.
Each has a maker in `events_counters.go`, `events_lifecycle.go`, `refusal_events.go` or `relay_refusal_events.go`, registered with `events.go`'s registry, and a record field `events.<name>` in `testdata/results-v1.schema.json`, which side B adds with the makers.
`TestEveryEventOfTheCatalogueHasAMakerAndARecord` reads these names with side A's.
Each row names the evidence outside the program that the event happened and the relay log records it must cause; the head capture's `listener-relay-events/` binds each row to the records a real listener writes (`TestEveryCausedEventNamesItsRecordsAndItsEvidence`).

<!-- envoyload:catalogue:begin -->

| Name | Kind | Parameters | What the driver does | Evidence outside the program | Relay log records it causes | Record |
| --- | --- | --- | --- | --- | --- | --- |
| `pause_relays` | event | `share`, `answer_again_after` (none) | That share of the phase's sessions, taken from those that still answer, stops answering (absent), so their relays pause after `relayReceiptWait` (3 s) and restart their consumers with reason `redeliver`. In a run of `h-v-counters` each stays silent until the settle; `answer_again_after`, a duration past `relayReceiptWait` that only `runs/controls/probe-handover-as-delivered.yaml` names, has each answer again that long after its pause. | the transcripts; each session consumer's creations after its first, from the consumer advisories | `forget` (cause `pause`) at each pause, and `consumer_recreated` at each start that recreates the consumer, in the same relay; no `relay_start` and no `relay_end` | `events.pause_relays` |
| `restart_lost` | event | `count`, `wait_for_alert` (default `false`); `register_after_alert` (default `false`) alone | For each restart, starts a restart-target session of its own: a fresh session id, subscribed to its own agent subject alone, answering every frame `done`, at the next live listener replica that relays the run's sessions; stores one message for it and waits within the settle bound for its `done`, after which it must owe nothing: each frame answered `done`, at least one `done`, no message after its last receipt. Reads its consumer's `delivered.stream_seq`, deletes `s-<session id>` with `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.s-<session id>` as the harness's own user, waits at most 30 s for the listener's missing-consumer line for that session, then registers the session with its own body and `delivery.resume` at its last `done`; from the delete to that registration the session sends no registration of its own. With `wait_for_alert: true` each target is a session of the run (`LifecycleSessions.StartKept`), its message is sent through its listener's send route, and the step ends once the line is logged, leaving the session without its consumer and its registrations held while the schedule runs on. A later `restart_lost` with `register_after_alert: true`, which names no `count` and no `wait_for_alert`, registers each such session of the run only once `envoy_session_without_consumer` fires, or its `for` plus 60 s has passed since the delete; a wait that would pass the settle bound fails at once and leaves that session to a later one, and no such session left fails the step. A target that owes, a wait past 30 s, or a `consumer_start` other than the last `done`'s sequence plus one, fails the step. | the target's message and its `done` frame; the delete's answer; the line `session relay paused: the session has no consumer; its next registration creates one` with its `session_id`; the alert's wait, with when it fired; the registration's answer with its `consumer_start`; the new consumer's `CREATED` advisory; the owed count, 0, read before the delete | none required: the registration makes the consumer, and a record it causes is held to the id rules | `events.restart_lost` |
| `repair_at_confirm` | event | `count` | Needs listeners built with `envoy_observation_test`. For each repair, starts a restart-target session as `restart_lost` does, which must owe nothing, arms `registration-before-confirm` for it, sends its registration, and when the control reports the barrier reached for that session deletes `s-<session id>` as `restart_lost` does and releases the barrier within 1 s; from the arm to the answer the session sends no registration of its own. A hold over 1 s, the relay's missing-consumer line, or an answer other than 200 fails the step. | the target's message and its `done` frame; the arm; the barrier's report; the delete's answer; the hold's length; the release; the new consumer's `CREATED` advisory; the registration's answer; the listener's log | none required: the confirm read makes the consumer again, and a record it causes is held to the id rules | `events.repair_at_confirm` |
| `resume_session` | event | `sessions` | Each of that many direct-only sessions that owes nothing closes its connection, keeps its consumer and registers again with the same listener with `delivery.resume` at the stream id and sequence of its last `done`. | each registration's answer and its `gap` | no `relay_start` and no move; a run replacement it makes keeps its relay's id | `events.resume_session` |
| `plant_gap` | event | none | At setup, before any session registers, stores 20 messages on a stream subject of its own, waits until the census durable's `ack_floor.stream_seq` passes the twentieth, deletes each with `$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS`, deletes each wake report the stream holds first (each listener stores one, `listener_ready`, as it starts, before any setup hook runs), and reads the stream's first sequence, which must be above the 20; any other message held first fails the setup. During the run a fresh direct-only session registers with a resume point at the fifth of them, and its answer must say `gap: true`; it then sends two heartbeat registrations with the same resume point, and only after the second's answer does the driver store the session's first message. | the 20 sequences and their deletes' answers; each wake report deleted with its delete's answer; the stream's first sequence after them; the answer's `gap` and `consumer_start`; each heartbeat's answer; the first frame's `Envoy-Gap` | `relay_start` (cause `registration`) at the session's listener | `events.plant_gap` |
| `forget_then_complete` | event | `machine_id`, `messages` (11) | After the `lost` window, on a fourth listener replica that relays this session alone: the session registers there, the driver stores `messages` − 1 messages for it, which the session answers `received`, then, with the session silent, the last, which it leaves unanswered; after 3 s the relay forgets every frame and its next pass sends them again in the same relay; the session answers each `done`; the driver waits for the acknowledgement tap's `+ACK` of each, reads the replica's open-receipts gauge at the next scrape, then deregisters the session cleanly. A relay start between a message's two frames, a missing forget record, a gauge or an end count other than 0, or a wait past the settle bound fails the step. | the acknowledgement tap; the scrape; the delete's answer | `relay_start` (cause `registration`); one `forget` (cause `pause`) whose `stream_seqs` name all the messages; no `relay_start` between a message's two frames; `relay_end` with `open_receipts` 0 at the deregistration | `events.forget_then_complete` |
| `uncounted_window` | event | `messages` | Needs listeners built with `envoy_observation_test`. Arms `census-before-fetch` through the observation control of every listener, waits for the holder's `reached` event, publishes `messages` messages on a stream subject of its own and purges them, then releases the holds, all within a hold shorter than the census durable's pin as the build sets it (`censusPinnedTTLBuild`). No listener stops and no batch is held unrecorded. | each arm's answer; the holder's `reached` event; each publish's acknowledgement; the purge's answer; each release's answer | none | `events.uncounted_window` |
| `plant_unrelayed_at_bind` | event | `machine_id`, `new_instance_id`, `planted` | Only in `runs/controls/events-binding-unrelayed.yaml`, in place of `rolling_restart`, through the same listener start, `SIGTERM` and registration calls. Mints `planted` fresh session ids and arms `relay-before-first-start` for the whole set on every live earlier listener process, each of which relays an ordinary session, waiting for every acknowledgement; starts the unarmed replacement `new_instance_id` with the replica's machine id, its own address and inbox prefix; waits for its `/v1`; registers each planted id there alone while the old process holds the binding; waits for every engaged report from the old holder; takes the kill fence; sends the old holder `SIGTERM`; then moves the old holder's sessions to the replacement at their next registration, as `rolling_restart` does. It stores no message for a planted id before the replacement binds, and from the replacement's start to the old holder's `SIGTERM` takes at most 45 s. It records setup readiness alone, never the final absence. | each arm acknowledgement with its process id and exact set; each engaged report; the replacement's start and `/v1` answer; each registration's answer; the old holder's Wait result | the replacement's `bind` (`branch` `holder`, `read_at_source` `consumer_info`) and a `relay_start` (cause `binding`) for each planted id with `consumer_created` at or after its `process_start` and `consumer_delivered` 0; no record naming a planted id at an earlier process | `events.plant_unrelayed_at_bind` |
| `registration_refusal` | event | `cause`, `count` (1), `listener`; `project` at the edge listener, by default the workload's own project (`workloadProject`); `machine_id` for `not_ready`; `claim_listener` for `edge_bus_unavailable` | Makes `count` refusals of `POST /v1/interests/subscribe` of the one `cause` at the listener generation `listener`, by that cause's maker in `refusal_events.go`: a request whose shape the listener refuses; a change of the broker stand-in's answer to a token of the maker's own (an outage, a revoked token, a held or lapsed membership, a token of no project the edge serves); a reload that refuses the listener's NATS user the subjects the cause's read or write uses, put back once the requests are answered; for `not_ready`, registrations at the generation `listener`, which the maker starts beside the live replica of `machine_id` and stops once its `/v1` gate opens, sent while that start runs, since the run's start returns only once the generation is ready; or, where none of those reaches the cause, a registration carrying `Envoy-Harness-Fault: <cause>` at a listener built with `envoyharnessrefusal`, whose `cmd/listener/fault_refusal_<cause>.go` plants it; the maker refuses a listener of another build before it sends anything. Each answer that is not the cause's refusal fails the step. A reload refuses every registration of its listener while it lasts, so its causes go to a listener no simulated session registers with. | each registration's answer: its status, `Retry-After` and body; the stand-in's changes; each reload's answer and the reload that puts the authorization back | none required: a record it causes is held to the id rules | `events.registration_refusal` |
| `keep_owed_recipient` | event | `state` (`unresponsive` or `live`), `messages` (3; at least 1 for `live`) | Starts one fresh session as a session of the run, not of its step (`LifecycleSessions.StartKept`), so no later step stops it, at the next listener replica that relays the run's sessions. It follows a topic of its own, `notifications.team.envoyload-<session id>`, reads each frame and answers none, and sends no `done`. With `state: unresponsive` its registrations are held for the rest of the run, so the listener reads it unresponsive from its live window (`ENVOY_SESSION_LIVE_WINDOW`, 5 minutes) on and gone at the gone horizon; with `state: live` it sends its heartbeats. It sends `messages` messages to the recipient through its listener's send route and waits, within the settle bound, for the stream reader to hold each on the recipient's own subject and for a frame of each in its transcript; each stays owed until the settle. It waits out no window. | each registration's answer; each send's answer; each owed message as the stream reader holds it and its first frame | the relay's `forget` (cause `pause`) and `consumer_recreated` at each pause, in the same relay; no `relay_start` after its first | `events.keep_owed_recipient` |
| `sends_unresponsive` | event | `sends` (4), `duplicates` (1, fewer than `sends`) | Once the listener's registry (`GET /v1/registry/<session id>?include=unresponsive`, read each second within the settle bound) reads each recipient `keep_owed_recipient` kept with `state: unresponsive` unresponsive, makes `sends` sends to them in turn (`POST /v1/messages/send`) from a sender id that is no session, the last `duplicates` each under the idempotency key of an earlier send to the same recipient. Each answer must be 200, a `duplicate` exactly where the send repeats a key, and name the recipient `unresponsive`, or no state where the listener answers `no_receiver`; the stream must store one message on the recipient's own subject for each send that is no duplicate, and the registry must still read each recipient unresponsive after them. | each registry read; each send's answer with its `duplicate`, `recipient_state`, `state` and `last_seen`; the messages the stream stored for the recipient | none required: a record it causes is held to the id rules | `events.sends_unresponsive` |
| `fanout_unresponsive` | event | `messages` (3) | Once the registry reads each recipient `keep_owed_recipient` kept with `state: unresponsive` unresponsive, stores `messages` messages on that recipient's own topic, which no other session follows, as the harness's own NATS user; the fan-out of each skips that follower, whose own consumer holds the message for it. | each registry read; each message the stream stored | none required: a record it causes is held to the id rules | `events.fanout_unresponsive` |
| `reap_sessions` | event | `sessions`, or `await: true` | With `sessions`, starts that many fresh direct-only sessions as sessions of the run, at the replicas that relay the run's sessions in turn, and holds their registrations for the rest of the run; nothing is stored for them, so none owes anything. With `await: true`, waits within the settle bound until the registry reads each session an earlier `reap_sessions` silenced, and none has seen reaped yet, gone (a 404 naming `state: gone`): the harness never stops them, so only the reaper's delete at the gone horizon makes them gone. The run's listener build sets `ENVOY_SESSION_GONE_HORIZON` short enough for the sessions to pass it inside the run, and longer than any other wait with no registration, and `ENVOY_SESSION_REAP_INTERVAL`. | each registration's answer; each registry read naming the session gone; its consumer's `DELETED` advisory after its hold, from the acknowledgement tap | none required: the reap ends the session's relay, and a record it causes is held to the id rules | `events.reap_sessions` |
| `nak_recipient` | event | `messages` (5) | Starts a fresh direct-only session that answers every frame `nak` at the first replica that relays the run's sessions, stores `messages` messages for it, and once its transcript shows a frame of each answered `nak`, has it answer every later frame `done`: the relay sends the copy a nak earns no sooner than its first nak delay (1 s), so each message is answered `nak` once and its next copy completes it. A message with no `nak`, or no `done` after it, within the settle bound fails the step. | the transcript's frames and answers; the acknowledgement tap's `-NAK` entries of its consumer | none | `events.nak_recipient` |
| `expire_kept_copies` | event | `copies` (3) | Needs the listener built with a keep window shorter than the settle bound (`roleKeepWindowBuild`). Starts a fresh sender session that answers every frame `done`, and publishes `copies` messages from it to a fresh role nobody holds (`POST /v1/messages/publish`), each of which the listener must keep (202, `kept`, `kept_until`). It waits until the last copy's window has ended, and fails at once where that is past the settle bound; then a fresh claimant takes the role (`POST /v1/roles/set`), and the walk of its claim drops each copy, past its window, with an expiry under `kept_hour` and a dead letter to its sender. The stream must store one dead letter on the sender's own subject for each copy within the settle bound. | each publish's answer; the claim; each dead letter the stream stored and its frame | none | `events.expire_kept_copies` |
| `dead_letters` | event | `letters` (3) | Starts a fresh sender session that answers every frame `done`, and publishes `letters` messages from it to a fresh role nobody holds, each with a payload asking for the delivery mode `btw`, each of which the listener must keep (202). A fresh claimant, whose registration advertises no delivery mode, takes the role inside the copies' window, and the walk of its claim ends each copy, refused for its mode, with a dead letter to its sender and no expiry. A claim answered once the first copy's window has ended, or fewer dead letters on the sender's own subject within the settle bound, fails the step. | each publish's answer; the claim; each dead letter the stream stored and its frame | none | `events.dead_letters` |
| `relay_refusal` | event | `reason`, `count` (3) | Makes `count` refusals by a session's relay of the one `reason` of `envoy_session_delivery_refusals_total` that a message the harness stores can cause, `too_large`: starts a fresh direct-only session that answers every frame `done` at the first listener replica that relays the run's sessions, and stores `count` messages on its own subject one after another, as the harness's own NATS user, each an envelope 64 bytes below the server's max payload, which the stream stores whole and whose frame, with the relay's headers, NATS refuses, so the relay acknowledges it unsent and counts its first refusal under `too_large`. It waits, at most 20 s from its first store, for the session consumer's acknowledgement floor to pass its last message, reads the session's transcript 5 s after its last store, and then sets the session absent, so the run's delivery accounting counts each refused message intentionally absent and no settle waits for its frame. A frame of one of its messages in the transcript fails the step, naming the message, and so does a wait past 20 s. A reason no harness input can cause (`RelayRefusalsNotExercised`: the edge's six verdicts and `other`) starts and stores nothing, and its record names the cause. | each message as the stream reader holds it, with its event id, stream sequence and stored time; the session consumer's acknowledgement floor; the session's transcript | `relay_start` (cause `registration`) at the session's listener; a `forget` (cause `other`) only where the relay's acknowledgement of a refused message fails | `events.relay_refusal` |
| `api_operation` | event | `listener`, `method: raw_consumer_names`, `caller: stream_subjects`, `kind: api` | Opens the listener generation's native operation client through its tagged control, reads one consumer-names page, and stops the client. The one-times phase runs it at 4 minutes and the ten-times phase at 3 minutes, with the same action in each runtime control. | The independent native HTTP answer, the raw settled operation event, two raw coherent metrics cuts with host brackets, and their measured operation-counter delta | none | `events.api_operation` |

<!-- envoyload:catalogue:end -->

The makers read the listener's log through `listener_log.go` and the tagged control through `listener_control.go`, behind interfaces whose tests use fakes; the alert's wait of `restart_lost` also reads the evaluator's alerts.
The kill fence, through `events.go`'s hooks: the victim's scrape and the taps' snapshot just before a kill, and the old process's scrape just before a rolling restart's `SIGTERM`, which `plant_unrelayed_at_bind` also takes before the old holder's `SIGTERM` (`TestTheKillFenceKeepsTheVictimsLastScrape`).
The maker tests are `TestHvCountersRefusesAPhaseThatLetsASilencedSessionAnswerAgain`, `TestRestartLostDeletesOnlyAConsumerThatOwesNothing`, `TestRepairAtConfirmDeletesOnlyAtTheBarrier`, `TestAResumeRegistrationOwesNothingAndKeepsItsListener`, `TestPlantGapRegistersBelowTheStreamsFirstSequence`, `TestForgetThenCompleteEndsWithNoOpenReceipts`, `TestTheUncountedWindowHoldsTheCensusBeforeAFetch` and `TestPlantUnrelayedAtBindRegistersBeforeTheBind`; for the makers of `events_lifecycle.go`, `TestKeepOwedRecipientOwesItsMessagesInItsState`, `TestSendsToAnUnresponsiveRecipientCountOnlyThoseStoredForIt`, `TestEachTopicDeliveryToAnUnresponsiveFollowerIsCountedSkipped`, `TestReapSessionsWaitsForTheReaperAtTheGoneHorizon`, `TestANakRecipientAnswersEachMessageNakOnceAndThenDone`, `TestKeptCopiesPastTheirWindowEachExpireWithADeadLetter` and `TestKeptCopiesTheClaimantsModeRefusesEachEndWithADeadLetter`; and, for `relay_refusal`, `TestARelayRefusalRecordsEachMessageItsRelayRefusedTooLarge`, `TestARelayRefusalFailsOnAFrameThatReachedItsSession` and `TestARelayRefusalOfAReasonNoStoredMessageCausesRecordsItsCause`.

The lifecycle makers of `events_lifecycle.go` act through `LifecycleSessions`, an optional extension of the session driver that the load workload's driver carries: a request to a listener generation under the run's bearer, a start of a session of the run rather than of its step, and a role claim recorded in the recipient ledger.
A schedule runs its events one after another, so none of them waits out a live window or a gone horizon: `keep_owed_recipient` and `reap_sessions` with `sessions` start their sessions and return, and the later events find them in the run's own record and act once the listener's registry reads them unresponsive or gone.
Each record names under `feeds` each series its count feeds, with its labels and the harness's count, which the comparator reads as that series' harness value: `keep_owed_recipient` `envoy_session_delivery_owed_oldest_seconds` of its state, with no count, since the comparator ages the messages its transcript shows owed; `sends_unresponsive` `envoy_sends_unresponsive_total`; `fanout_unresponsive` `envoy_fanout_unresponsive_skipped_total`; `reap_sessions` `envoy_sessions_reaped_total` and `envoy_session_ends_total{how="reaped"}`; `nak_recipient` `envoy_session_delivery_outcomes_total{outcome="nak"}` and `envoy_relay_replies_total{word="nak"}`; `expire_kept_copies` the outcomes `expired` and `dead_letter`, `envoy_session_delivery_expiries_total{reason="kept_hour"}`, `envoy_role_kept_expired_total{kept_by="listener",stale="false"}` and `envoy_role_dead_letters_total{result="stored"}`; `dead_letters` the outcome `dead_letter` and `envoy_role_dead_letters_total{result="stored"}`.

The refusal makers of `refusal_events.go` are side B's events too: one maker for each cause between the markers of `docs/architecture.md`, "Registration refusals", sent to the edge listener or to a listener the run names, by a request's shape, a change of the broker stand-in's answer or a targeted reload, and by a tagged fault file `cmd/listener/fault_refusal_<cause>.go` only where no request and no reload reaches the cause (`TestEveryRefusalCauseOfTheDocsHasAMaker`).
The fault files are built under the tag `envoyharnessrefusal` alone, never `envoyharnessfault`, whose count_at_send fault counts every frame received at its send (`TestEachHarnessRefusalFaultIsPlantedOnlyInTheRefusalBuild`, `TestTheRefusalBuildCountsEachFrameAtItsReceipt`); the run rule `counters-refusal-faults-need-the-refusal-build` refuses a fault cause at a listener of another build.
Each answer's HTTP status and body, the stand-in's answer and the reload's answer are the evidence outside the program, against `envoy_registrations_refused_total{cause}`.
They are one event, `registration_refusal`, whose `cause` parameter chooses the maker; its row is between the markers above.

The relay refusal maker of `relay_refusal_events.go` is side B's event `relay_refusal`.
The listener counts `envoy_session_delivery_outcomes_total{outcome="refused"}` and `envoy_session_delivery_refusals_total{reason}` only at a relay's first refusal of a message (`cmd/listener/delivery_identity.go`, `refusedLocked`), so the harness's count of both is the messages the records of `relay_refusal` list under `refused`, by their `reason`.
Each entry names the message's `session`, `event_id`, `stream_seq` and `stored_at`, and `frame_seen`, whether a frame of it reached the session by 5 s after its store.
A message the harness stores can cause `too_large` alone; `RelayRefusalsNotExercised` names each other reason of the docs with why no harness input causes it, and the record of a `relay_refusal` of such a reason holds that cause under `not_exercised` in place of `refused` (`TestEveryDeliveryRefusalReasonOfTheDocsIsMadeOrNamedNotExercised`).
`TestARelayRefusalRecordsEachMessageItsRelayRefusedTooLarge` runs the maker against a listener build and reads the listener's two series beside its record.

## The records each caused event must cause

One row for each event and maker of both catalogues, with the records it must cause and its evidence outside the records (H10, "Missing records and relay ids").
Where a row says the capture decides, the head capture's `listener-relay-events/` fixes the exact kind and cause, and the row is updated with it before `listener_log.go` is written.

The comparison reads these records from the run (`expectedRecordsOf`): from each event's own record and evidence, from every registration answer the record holds, and from every listener's relay log records.
Each record must lie from its event's start, or from the `SIGTERM` that makes it, to the run's end: the end of `run_end_stop` or the last relay log record, whichever is later.
`rolling_restart`'s gain starts lie within the run's settle bound of its end.
A pause's `forget` and `consumer_recreated` lie before the session's next registration another listener accepted.
A relay end a stop makes is expected of each relay the records show running at the stop's `SIGTERM`, and for `rolling_restart` at its start.
Where a row says the capture decides, any cause is taken; a `bind` is matched on any cause, since its `holder` is its `branch`.
An event no row reads, and an event whose record names fewer sessions than it counts, leave the input missing in the comparison, each named, never a pass.

| Event or maker | Records it must cause (kind, process, cause) | Evidence outside the records |
| --- | --- | --- |
| `register` | `relay_start` (cause `registration`) at the assigned replica's process | the registration's answer, from that listener |
| `clean_stop` | `relay_end` at the relay's process; its cause the capture decides | the delete's answer |
| `new_delivery_epoch` | `run_replaced` (cause `new_epoch`), keeping the relay's id | the registration's answer |
| `reconnect` | none: a reconnect's new pass writes no record; a run replacement keeps the relay's id | the registration's answer; frames from the same reply inbox |
| `reconnect_all` | at each new listener a `relay_start` (cause `registration`), a `machine` move; at the old listener the relay's `relay_end`, its cause the capture decides | each registration's answer; frames from the new listener's reply inbox |
| `slow_recipients`, `absent_recipients`, `pause_relays` | `forget` (cause `pause`) and `consumer_recreated` in the same relay; no `relay_start` | the transcripts; the consumer advisories |
| `kill_delivering_replica` | none at the killed process (the harness ends its relays at its kill event); at a survivor a `relay_start` (cause `registration`) for each moved session, a `machine` move | the process's Wait result; registration answers at the survivors; frames from their reply inboxes |
| `rolling_restart` | the new process's `bind` (`holder`); a `relay_start` (cause `binding`) for each relay its gain starts, within the settle bound; the old process's `relay_end` for each relay, cause `listener_stopping` or `binding_lost` and no other, each with its `open_receipts` | both processes' starts and Wait results; the new process's `/v1` answer; registration answers at the new address |
| `kill_nats_server` | none required; a record it causes, such as a recreation, is held to the id rules | the supervisor's kill and start; the first publish the stream accepts after the kill |
| `revoke_credential` | none required; a record it causes is held to the id rules | the reload's answer; the stand-in's answers |
| `nojs_requests` | none | the `NOJS` advisories on the audit connections |
| `run_end_stop` | each remaining relay's `relay_end` at its listener, cause `listener_stopping`, or `binding_lost` where the stop's drain cleared the binding first, with its `open_receipts` | each child's Wait result and both output EOFs |
| `drop_after_storage`, `count_at_send` | none | side A's catalogue |
| `lost_publish_answer`, `paused_former_holder`, `role_transfer_unread_mail`, `expired_or_restored_stream` (side A's store faults) | none required; after a restore a `consumer_recreated` may report a lower `last_seq`, checked in its own bracket | side A's catalogue |
| `restart_lost`, `repair_at_confirm` | none required (the registration or the confirm read makes the consumer) | side B's catalogue |
| `resume_session` | no `relay_start`; a run replacement keeps the relay's id | side B's catalogue |
| `plant_gap` | `relay_start` (cause `registration`) | side B's catalogue |
| `forget_then_complete` | `relay_start`, one `forget` (cause `pause`), no `relay_start` between a message's frames, `relay_end` with `open_receipts` 0 | side B's catalogue |
| `uncounted_window` | none | side B's catalogue |
| `plant_unrelayed_at_bind` | the replacement's `bind` (`holder`) and planted `relay_start` records; none for a planted id at an earlier process | side B's catalogue |
| `registration_refusal` | none required (a refused registration starts no relay); a record it causes is held to the id rules | each answer's status and body; the stand-in's answer; the reload's answer |
| `keep_owed_recipient` | the relay's `forget` (cause `pause`) and `consumer_recreated` at each pause, in the same relay; no `relay_start` after its first | side B's catalogue |
| `sends_unresponsive`, `fanout_unresponsive`, `reap_sessions`, `nak_recipient` | none required; a record they cause is held to the id rules | side B's catalogue |
| `expire_kept_copies`, `dead_letters` | none | side B's catalogue |
| `relay_refusal` | `relay_start` (cause `registration`) at the session's listener; none for a refusal, and a `forget` (cause `other`) only where the relay's acknowledgement of a refused message fails | each stored message as the stream reader holds it; the session consumer's acknowledgement floor; the session's transcript |
| The probe stops P1 to P5 | none required at the listener | the probe's JSON lines; the pacer's record; Prometheus's `lastScrape` |

## The checks of side B

Each check's runs are committed run files under `runs/`, so a tester runs the same files.
Each runs as the README's "Running a run" says, from `packages/envoy`:

```sh
go run ./loadtest envoy-job render -run loadtest/envoyload/runs/<file>.yaml \
  -results-folder <folder> -bucket <bucket> -label-domain <label-domain> \
  -harness-commit <commit> -session "$OMP_SESSION_ID" -title '<session title>' \
  -out "$TMPDIR/<run>.yaml"
go run ./loadtest envoy-judge -check <check id> -bucket <bucket> -results-folder <folder> \
  -run <run id> -job-record "$TMPDIR/<run>-job.json"
```

The judge prints a verdict for every clause of the check and exits 0 only when every required clause passes, or when the control's exact expanded expected-failure set fails and every other clause passes.
`-copy <id>` judges a registered copy of a run's record, a reader copy under `controls/` among them.
The clause ids are those of `clauses.go`; a record with no verdict for a required clause is incomplete and never passes.
`TestEveryCheckHasItsRunFilesAndControls` reads the required clause ids below with side A's, and every file the tables below name must be committed; side B's `TestEveryCountersCheckHasItsRunFilesAndControls` reads every table below.

### Listener clock modes

The ordinary head runs `h-v-counters`, `h-v-traffic`, `h-v-probe` and `hb-v-production`, and controls that repeat those runs, use listener builds tagged `envoy_observation_test` with `ENVOY_OBSERVATION_CLOCK=native`.
Presence cycles, census-list scheduling and binding-metric freshness use real clocks in this mode.
Clock reads and binding reports observe those active clocks; clock mutations are refused.
With the setting absent, the observation build retains its controlled clocks.
An explicit value other than `native` is refused; a normal build refuses the setting whenever it is present.
The run's `BuildResult.Tags` and `BuildResult.Settings` retain the tag and mode with the build identity.
The independent refusal and count-at-send fault tags remain separate.
The baseline and normal/read-only C0 remain unchanged; controlled-clock reader cases, including G1/G2, omit the mode setting.
The after-merge proof keeps the probe's normal build and production intervals.
It exercises an observation-tagged, native-clock listener against the Job's own cluster, not a deployed untagged listener.

<!-- envoyload:checks:begin -->

| Check | Run files | Controls | In the pod |
| --- | --- | --- | --- |
| `h-v-events` (side B's clauses; side A's are in the README) | `runs/h-v-events-counters.yaml` (side A's event schedule of `runs/h-v-events.yaml`, with the check `h-v-events` and the observers `core,counters`: the move pass of `kill_delivering_replica` and `rolling_restart`, each with its `messages_after_move`, and `reconnect_all`) | `runs/controls/events-count-at-send.yaml` (side A's schedule of `runs/h-v-events-count-at-send.yaml`, `count_at_send` with `absent_share: 0.1`, the listener built with `envoyharnessfault`); `runs/controls/events-no-move.yaml` with `controls/h-v-events-no-move.patch` on the build (the delivery change counts no move); `runs/controls/events-binding-as-machine.yaml` with `controls/h-v-events-binding-as-machine.patch` on the build (each `binding` move labelled `machine`); `runs/controls/events-binding-unrelayed.yaml` (`variant: unrelayed_plant`, `plant_unrelayed_at_bind`, observed listener builds with the relay log on, the 45-second plant bound, `must_pass`), and its record's four copies `own-moves`, `branch-none`, `zero-delivered` and `added-same` (a `same` bind record with a new `bind_id`, by a process that bound before, whose judgment lies between two reads that both show another process holding the binding, with one creation time in both and no stop and no `binding_lost` relay end of that process between them); the copy `drop-move-kind` of the move pass's record (the `move_kind` dropped from one `relay_start` the kill caused); `runs/controls/events-drop-kill-start-record.yaml` with `controls/h-v-events-drop-kill-start-record.patch` on the harness (`listener_log.go` drops the record of one relay start the kill caused); `runs/controls/events-double-after-move.yaml` with `controls/h-v-events-double-after-move.patch` on the build (each ordinary receipt counted twice at a listener that took a session over; the kill at minute 2, the moved sessions a third of all; insufficient evidence below one tenth of the ordinary receipts there) | `go run ./loadtest envoy-judge -check h-v-events -run <run id> -copy own-moves`, then `-copy branch-none`, `-copy zero-delivered`, `-copy added-same` and `-copy drop-move-kind` |
| `h-v-counters` | `runs/h-v-counters.yaml` (15 minutes and no move, the listener built with `ENVOY_SESSION_GONE_HORIZON` at 14 minutes 30 seconds, `ENVOY_SESSION_REAP_INTERVAL` at 10 seconds, the identity issuer pair `ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE` naming an issuer no server of the run serves (`http://127.0.0.1:9`) for `identity_issuer_unavailable`, and the test build flag `roleKeepWindowBuild` at 30 seconds: its first phase, the run's first 4 minutes, the isolated `lost` window, made by `restart_lost`, with one more `restart_lost` of `wait_for_alert: true` that leaves its session without its consumer for the missing-consumer alert and 101 refusals of one cause by `registration_refusal` for the refusal alert, in which `reap_sessions` holds the registrations of 3 sessions owed nothing and `keep_owed_recipient` with `state: unresponsive` those of a recipient owed nothing yet, so that no session there owes a message it does not answer, then from the second phase's start `keep_owed_recipient` with `state: live`, a recipient that sends its heartbeats with 3 messages owed to it to the run's end, the planted gap with two heartbeats by `plant_gap`, the forget case on a fourth replica by `forget_then_complete`, one refusal of each other cause the docs list, the fault-route causes at the listener build with `envoyharnessrefusal`, `pause_relays`, `nak_recipient`, `expire_kept_copies`, `dead_letters`, `relay_refusal` with `reason: too_large` and `count: 3`, three messages its own session's relay refuses as too large, once the held recipient reads unresponsive `sends_unresponsive` with 5 sends and 2 duplicates and `fanout_unresponsive` with 3 topic deliveries, the messages it owes to the run's end, `restart_lost` with `register_after_alert: true` for the alert's session and `reap_sessions` with `await: true` for the 3 reaped at the gone horizon); `runs/h-v-counters-repair.yaml` (10 minutes, the head's listener built with `envoy_observation_test`: the isolated `repair` window of `repair_at_confirm`, then the `uncounted` window of `uncounted_window` at `census-before-fetch`); `runs/h-v-counters-base.yaml` (`commit: baseline`, `before_counters: true`, `variant: pre_counter_baseline`, the listener built with the head run's gone horizon and reap interval, the lifecycle events `reap_sessions`, `keep_owed_recipient`, `sends_unresponsive` and `fanout_unresponsive` at the head run's times, each receipt comparison `not_available`) | `runs/controls/counters-count-at-send.yaml` (`count_at_send` with `absent_share: 0.1`, the listener built with `envoyharnessfault` and `envoyharnessrefusal`); `runs/controls/counters-values-duplicate-twice.yaml` with `controls/h-v-counters-duplicate-twice.patch`; `runs/controls/counters-values-nak-twice.yaml` with `controls/h-v-counters-nak-twice.patch`; `runs/controls/counters-values-stored-plus-ten.yaml` with `controls/h-v-counters-stored-plus-ten.patch`; `runs/controls/counters-values-owed-age-plus-thirty.yaml` with `controls/h-v-counters-owed-age-plus-thirty.patch`, the four entries of the counters-values patches; `runs/controls/counters-alerts-refusal.yaml` (the refusal rule's threshold unreachable by a rule override); `runs/controls/counters-alerts-missing.yaml` (the missing-consumer rule's threshold unreachable by a rule override); `runs/controls/counters-alerts-restart.yaml` (the restart rule's threshold unreachable by a rule override), the three entries of the counters-alerts thresholds; `runs/controls/counters-no-redeliver.yaml` with `controls/h-v-counters-no-redeliver.patch` (`pause_relays` yielding at least 10% of all restarts); `runs/controls/counters-redeliver-as-lost.yaml` with `controls/h-v-counters-redeliver-as-lost.patch` (`pause_relays` in the `lost` window, at least one `redeliver` there and at least 10% of the planted `lost` restarts); `runs/controls/counters-gap-each-heartbeat.yaml` with `controls/h-v-counters-gap-each-heartbeat.patch` on the build; `runs/controls/counters-forget-stays-open.yaml` with `controls/h-v-counters-forget-stays-open.patch` on the harness. Each paused session stays silent until the settle; every listener of these runs is built with `envoyharnessrefusal`. | none |
| `h-v-recipients` | `runs/h-v-recipients.yaml` (C0, `census_case: stable_profile`: the unchanged scripted producers, families and kinds, then the ten-minute normal profile); `runs/h-v-recipients-eligibility.yaml` (C1, `census_case: stored_row_eligibility`, the listeners built with `envoy_observation_test`); `runs/h-v-recipients-record-loss.yaml` (C3, `census_case: record_only_loss`, the listeners built with `envoy_observation_test`); `runs/h-v-recipients-full-erasure.yaml` (C4, `census_case: full_erasure`, the listeners built with `envoy_observation_test`); `runs/h-v-recipients-same-sequence.yaml` (C5, `census_case: same_sequence_new_time`, the listeners built with `envoy_observation_test`), each of C1 to C5 an own-cluster Job after the producers stop; C2's awaited capture in `runs/capture-contract.yaml` | `runs/controls/recipients-publish-route.yaml` with `controls/recipients-publish-route.patch` on the build (C0's run, `census_case: stable_profile`, with the recipients counted on the publish route alone, as `recipientCounts` does at main); `runs/controls/recipients-topic-only.yaml` with `controls/recipients-topic-only.patch` on the build (runtime copy of C1, `census_case: stored_row_eligibility`); the ten reader copies of "The thirteen census and freshness copies", each judged with `-copy <id>` | `go run ./loadtest envoy-judge -check h-v-recipients -run <run id> -copy <id>` for each reader copy; the `h-v-api-accounting` result of the same head |
| `h-v-api-accounting` | `runs/h-v-api-accounting.yaml` (`executor: api_accounting`: the exact H10A native command in an external Job with its private Postgres, all of J1 to J10 and the counts-off rows, and every artifact) | `runs/controls/api-proof-subtract-operations.yaml` with `controls/api-proof-subtract-operations.patch`; `runs/controls/api-proof-sdk-wrapper-caller.yaml` with `controls/api-proof-sdk-wrapper-caller.patch`; `runs/controls/api-proof-sdk-error-as-refusal.yaml` with `controls/api-proof-sdk-error-as-refusal.patch`; `runs/controls/api-proof-validation-as-attempt.yaml` with `controls/api-proof-validation-as-attempt.patch`; `runs/controls/api-proof-deadline-lookback.yaml` with `controls/api-proof-deadline-lookback.patch`; `runs/controls/api-proof-drop-late-refusal.yaml` with `controls/api-proof-drop-late-refusal.patch`; `runs/controls/api-proof-mixed-cut-stored-b.yaml` with `controls/api-proof-mixed-cut-stored-b.patch`; `runs/controls/api-proof-mixed-cut-negative-b.yaml` with `controls/api-proof-mixed-cut-negative-b.patch`; `runs/controls/api-proof-clamp-invalid.yaml` with `controls/api-proof-clamp-invalid.patch`; `runs/controls/api-proof-join-lifetimes.yaml` with `controls/api-proof-join-lifetimes.patch`; `runs/controls/api-proof-late-install.yaml` with `controls/api-proof-late-install.patch`; `runs/controls/api-proof-future-times.yaml` with `controls/api-proof-future-times.patch`; `runs/controls/api-proof-first-reset-gate-only.yaml` with `controls/api-proof-first-reset-gate-only.patch`; `runs/controls/api-proof-reset-deletes-only.yaml` with `controls/api-proof-reset-deletes-only.patch`; `runs/controls/api-proof-legacy-channel-list.yaml` with `controls/api-proof-legacy-channel-list.patch`; `runs/controls/api-proof-double-answer.yaml` with `controls/api-proof-double-answer.patch`; `runs/controls/api-proof-publish-as-attempt.yaml` with `controls/api-proof-publish-as-attempt.patch`; `runs/controls/api-proof-next-as-attempt.yaml` with `controls/api-proof-next-as-attempt.patch`; `runs/controls/api-proof-balance-as-inflight.yaml` with `controls/api-proof-balance-as-inflight.patch`; `runs/controls/api-proof-observer-refuses-native.yaml` with `controls/api-proof-observer-refuses-native.patch`; `runs/controls/api-proof-operation-per-request.yaml` with `controls/api-proof-operation-per-request.patch`; `runs/controls/api-proof-double-attempt.yaml` with `controls/api-proof-double-attempt.patch`; `runs/controls/api-proof-double-coded-answer.yaml` with `controls/api-proof-double-coded-answer.patch`; `runs/controls/api-proof-publish-as-refusal.yaml` with `controls/api-proof-publish-as-refusal.patch`; `runs/controls/api-proof-next-as-refusal.yaml` with `controls/api-proof-next-as-refusal.patch`; `runs/controls/api-proof-missing-endpoint.yaml` with the saved input `controls/api-proof-missing-endpoint.json` (saved-input copy); `runs/controls/api-proof-missing-lifetime-part.yaml` with the saved input `controls/api-proof-missing-lifetime-part.json` (saved-input copy); `runs/controls/api-proof-drop-coded-answer.yaml` with `controls/api-proof-drop-coded-answer.patch`; `runs/controls/api-proof-wrong-raw-caller.yaml` with `controls/api-proof-wrong-raw-caller.patch`; `runs/controls/api-proof-swap-operation-kind.yaml` with `controls/api-proof-swap-operation-kind.patch`. Each patch applies to the build under test in a jj workspace of its own; the whole original must pass, and each copy must fail its recorded assertion. | none: the result names this exact consumer head |
| `h-v-traffic` | `runs/h-v-traffic.yaml` (the listener built with `envoy_observation_test` and three plugin versions offered by `session_plugins`; unchanged hooks, actions, sizes, distributions and retries, then ten times the session cardinality, with `resume_session`, one `api_operation` in each phase, and the denied API requests of `registration_refusal` with `cause: no_grant` at a replica with no share of the sessions); `runs/h-v-traffic-binding-owned.yaml` (G1, `gauge_case: two_process_binding`, the listener built with `envoy_observation_test`, own cluster); `runs/h-v-traffic-binding-expiry.yaml` (G2, `gauge_case: binding_evidence_expiry`, the listener built with `envoy_observation_test`, own cluster) | `runs/controls/traffic-late-install.yaml` with `controls/traffic-late-install.patch` and `session_plugins`; `runs/controls/traffic-denied-raw-as-refusal.yaml` with `controls/traffic-denied-raw-as-refusal.patch` and `session_plugins`; `runs/controls/traffic-double-answer.yaml` with `controls/traffic-double-answer.patch` and `session_plugins`; `runs/controls/traffic-unmapped-denial.yaml` with `controls/traffic-unmapped-denial.patch` and `session_plugins`, each on the measured code of the listener and Dispatch and each crossing its saved slack; `runs/controls/traffic-operation-counts-off.yaml` with `controls/traffic-operation-counts-off.patch` and `session_plugins`; `runs/controls/traffic-operation-double-outcome.yaml` with `controls/traffic-operation-double-outcome.patch` and `session_plugins`, each keeping the native action and changing only operation counts; `runs/controls/traffic-values-session-id-label.yaml` with `controls/h-v-traffic-session-id-label.patch` and `session_plugins`; `runs/controls/traffic-values-skip-reply.yaml` with `controls/h-v-traffic-skip-reply.patch` and `session_plugins`; `runs/controls/traffic-values-next-histogram-bucket.yaml` with `controls/h-v-traffic-next-histogram-bucket.patch` and `session_plugins`; `runs/controls/traffic-values-redelivery-as-transition.yaml` with `controls/h-v-traffic-redelivery-as-transition.patch` and `session_plugins`, the four entries of the traffic-values patches; `runs/controls/binding-machine-only.yaml` with `controls/binding-machine-only.patch` (runtime copy of G1, `gauge_case: two_process_binding`); `runs/controls/binding-nil-refresh.yaml` with `controls/binding-nil-refresh.patch` (runtime copy of G2, `gauge_case: binding_evidence_expiry`); the ten reader copies of "The ten reader copies", each judged with `-copy <id>` | `go run ./loadtest envoy-judge -check h-v-traffic -run <run id> -copy <id>` for each reader copy; the `h-v-api-accounting` result of the same head, which load bounds never replace |
| `h-v-probe` | `runs/h-v-probe.yaml` (the provisional one-times profile, 5 minutes normal and then P5, P1, P2, P3 and P4, each in the phase `probe_stops` names for it, with the probe's observation build `envoy_observation_test`, its clock paced by `probe_clock.go`, beside the listener's native-clock observation build, and the program `probe`, built from `cmd/envoy-probe`, with a second and a third generation for P5's two starts and a fourth for P4's) | the stops are the live alert controls; `runs/controls/probe-values-last-send-plus-thirty.yaml` with `controls/h-v-probe-last-send-plus-thirty.patch` on the probe's build and the stops of `probe_stops`; `runs/controls/probe-values-overdue-twice.yaml` with `controls/h-v-probe-overdue-twice.patch` on the probe's build and the stops of `probe_stops`, the two entries of the probe-values patches; `runs/controls/probe-handover-as-delivered.yaml` with `controls/h-v-probe-handover-as-delivered.patch` on the build, the stops of `probe_stops`, and `pause_relays` on a stated share of the profile's sessions, which answer again after their pause (insufficient evidence where hand-over receipts are below 2% of the ordinary receipts; where the rules file counts the `redeliver` restarts that `pause_relays` makes, a rule override the record names raises the restart rule's threshold) | none |
| `hb-v-production` (this branch's production check, the tester's after the merge; its clauses `hb-production.merge-build`, `hb-production.cluster`, `hb-production.probe-series`, `hb-production.rule-states`, `hb-production.no-unplanted-fire`, `hb-production.counters-complete` and `hb-production.counters-tolerance`, which side B's judge gives) | `runs/hb-v-production.yaml` (rendered with `-harness-commit` set to the merge commit on `main`: the provisional one-times profile for 10 minutes with the probe's normal build, the program `probe`, built from `cmd/envoy-probe`, the rule evaluator at the production intervals, the relay log on, and the observers `core,counters`) | the same run rendered with `-harness-commit` set to the merge commit's first parent; a copy of complete results with one counter comparison outside its tolerance, which `TestTheProductionJudgeFailsACounterOutsideItsTolerance` judges | none |

| Capture run | What it captures |
| --- | --- |
| `runs/capture-head.yaml` | the head capture Job: metrics, probe controls and lines, role-send lines, the relay log records and frames, the binding reads, the never-relayed fixtures, API requests, JSON errors, denials, server logs and program maps |
| `runs/capture-baseline.yaml` | the baseline capture Job: the baseline build's metrics, an absent program recorded as absent |
| `runs/capture-contract.yaml` | the contract capture Job (`TestCaptureConsumerContractShapes`, `TestCaptureAPIObservationCatalogue` and the native J command): `contract-<head>/` |

| Check | Side B's required clause ids |
| --- | --- |
| `h-v-events` | `events.receipts`, `events.handover`, `events.open`, `events.machine-moves`, `events.binding-rule`, `events.bind-records`, `events.records`, `events.excess`, `events.unrelayed-population` |
| `h-v-counters` | `counters.no-move`, `counters.sent`, `counters.delivered`, `counters.handover`, `counters.completed`, `counters.nak`, `counters.refused`, `counters.expired`, `counters.deadletter`, `counters.gap`, `counters.minute-stored`, `counters.minute-delivered`, `counters.minute-refused`, `counters.minute-again`, `counters.minute-deadletter`, `counters.owed-age`, `counters.awaiting`, `counters.refusal-causes`, `counters.missing-consumer`, `counters.restart`, `counters.lifecycle`, `counters.forget-case`, `counters.open`, `counters.alert-refusal`, `counters.alert-missing`, `counters.alert-restart`, `counters.series`, `counters.lost-window`, `counters.repair-window`, `counters.api-source-proof` |
| `h-v-recipients` | `recipients.scripted`, `recipients.maximum`, `recipients.families`, `recipients.webhook`, `recipients.outbox`, `recipients.other`, `recipients.eligibility`, `recipients.completion`, `recipients.committed-uncounted`, `recipients.record-loss`, `recipients.full-erasure`, `recipients.baseline-clock`, `recipients.api-source-proof` |
| `h-v-api-accounting` | `api-accounting.head`, `api-accounting.cases`, `api-accounting.native-exact`, `api-accounting.completeness`, `api-accounting.controls`, `api-accounting.artifacts` |
| `h-v-traffic` | `traffic.served`, `traffic.logical`, `traffic.records`, `traffic.retries`, `traffic.role-caller-log`, `traffic.versions`, `traffic.hooks`, `traffic.actions`, `traffic.sizes`, `traffic.cardinality`, `traffic.registrations`, `traffic.resume`, `traffic.role-sends`, `traffic.live-sessions`, `traffic.session-starts`, `traffic.session-ends`, `traffic.roles`, `traffic.relay-replies`, `traffic.webhooks`, `traffic.check-observations`, `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.api-attribution`, `traffic.operation-outcomes`, `traffic.api-source-proof`, `traffic.next-excluded`, `traffic.binding-gauges`, `traffic.binding-freshness`, `traffic.series` |
| `h-v-probe` | `probe.intervals`, `probe.delivery-each-15s`, `probe.late-no-alert`, `probe.role-stop-alert`, `probe.both-stop-alert`, `probe.send-stop-alert`, `probe.process-stop-alert`, `probe.normal-no-alert`, `probe.last-send`, `probe.oldest`, `probe.overdue`, `probe.histogram`, `probe.series`, `probe.receipts`, `probe.handover`, `probe.open`, `probe.moves`, `probe.api-source-proof` |
| `hb-v-production` | `hb-production.merge-build`, `hb-production.cluster`, `hb-production.probe-series`, `hb-production.rule-states`, `hb-production.no-unplanted-fire`, `hb-production.counters-complete`, `hb-production.counters-tolerance` |

| Control run, copy or input | Expected failing clause ids, or `must_pass` | Expanded `expect_fail` |
| --- | --- | --- |
| `runs/controls/events-count-at-send.yaml` | `events.receipts`, `events.excess` | `events.receipts`, `events.excess` |
| `runs/controls/events-no-move.yaml` | `events.machine-moves`, `events.binding-rule` | `events.machine-moves`, `events.binding-rule` |
| `runs/controls/events-binding-as-machine.yaml` | `events.machine-moves`, `events.binding-rule` | `events.machine-moves`, `events.binding-rule` |
| `runs/controls/events-drop-kill-start-record.yaml` | `events.records` | `events.records` |
| `runs/controls/events-double-after-move.yaml` | `events.receipts`, `events.excess` | `events.receipts`, `events.excess` |
| `runs/controls/events-binding-unrelayed.yaml` | `must_pass`, with `events.unrelayed-population` among its passing clauses | none |
| copy `own-moves` of that record | `events.binding-rule`; the original population evidence stays valid after the final drain | `events.binding-rule` |
| copy `branch-none` of that record | `events.binding-rule`; also `events.bind-records`, only where the unchanged surrounding reads contradict the copied `none` branch, computed from the original reads before the branch changes | `events.binding-rule`, or `events.binding-rule`, `events.bind-records` |
| copy `zero-delivered` of that record | `events.bind-records` | `events.bind-records` |
| copy `added-same` of that record | `events.bind-records` | `events.bind-records` |
| copy `drop-move-kind` of the move pass's record (the `move_kind` dropped from one `relay_start` the kill caused) | `events.machine-moves` | `events.machine-moves` |
| `runs/controls/counters-count-at-send.yaml` | `counters.delivered` | `counters.delivered`, `counters.series` |
| `runs/controls/counters-values-duplicate-twice.yaml`, the entry `controls/h-v-counters-duplicate-twice.patch` | `counters.lifecycle` | `counters.lifecycle`, `counters.series` |
| `runs/controls/counters-values-nak-twice.yaml`, the entry `controls/h-v-counters-nak-twice.patch` | `counters.nak` | `counters.nak`, `counters.series` |
| `runs/controls/counters-values-stored-plus-ten.yaml`, the entry `controls/h-v-counters-stored-plus-ten.patch` | `counters.minute-stored` | `counters.minute-stored`, `counters.series` |
| `runs/controls/counters-values-owed-age-plus-thirty.yaml`, the entry `controls/h-v-counters-owed-age-plus-thirty.patch` | `counters.owed-age` | `counters.owed-age`, `counters.series` |
| `runs/controls/counters-alerts-refusal.yaml`, the refusal rule's threshold | `counters.alert-refusal` | `counters.alert-refusal` |
| `runs/controls/counters-alerts-missing.yaml`, the missing-consumer rule's threshold | `counters.alert-missing` | `counters.alert-missing` |
| `runs/controls/counters-alerts-restart.yaml`, the restart rule's threshold | `counters.alert-restart` | `counters.alert-restart` |
| `runs/controls/counters-no-redeliver.yaml` | `counters.restart` | `counters.restart`, `counters.series` |
| `runs/controls/counters-redeliver-as-lost.yaml` | `counters.lost-window` | `counters.lost-window` |
| `runs/controls/counters-gap-each-heartbeat.yaml` | `counters.gap` | `counters.gap`, `counters.series` |
| `runs/controls/counters-forget-stays-open.yaml` | `counters.forget-case`, `counters.open` | `counters.forget-case`, `counters.open`, `counters.series` |
| `runs/controls/recipients-publish-route.yaml` | `recipients.webhook`, `recipients.outbox`, `recipients.families`, `recipients.scripted`, `recipients.maximum` | `recipients.scripted`, `recipients.maximum`, `recipients.families`, `recipients.webhook`, `recipients.outbox` |
| `runs/controls/recipients-topic-only.yaml` | `recipients.eligibility` | `recipients.eligibility` |
| copy `recipients-sum-uncounted` | `recipients.committed-uncounted` | `recipients.committed-uncounted` |
| copy `recipients-stale-reset` | `recipients.record-loss` | `recipients.record-loss` |
| copy `recipients-negative-reset-rate` | `recipients.record-loss` | `recipients.record-loss` |
| copy `recipients-join-erasure` | `recipients.full-erasure` | `recipients.full-erasure` |
| copy `recipients-cap-recount` | `recipients.full-erasure` | `recipients.full-erasure` |
| copy `recipients-recover-history` | `recipients.full-erasure` | `recipients.full-erasure` |
| copy `recipients-erasure-reset` | `recipients.full-erasure` | `recipients.full-erasure` |
| copy `recipients-stream-created-time` | `recipients.baseline-clock` | `recipients.baseline-clock` |
| copy `recipients-ignore-awaiting` | `recipients.completion` | `recipients.completion` |
| copy `recipients-failed-read-removal` | `recipients.completion` | `recipients.completion` |
| `runs/controls/api-proof-subtract-operations.yaml` (J2) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-sdk-wrapper-caller.yaml` (J2) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-sdk-error-as-refusal.yaml` (J5) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-validation-as-attempt.yaml` (J5) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-deadline-lookback.yaml` (J7) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-drop-late-refusal.yaml` (J8) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-mixed-cut-stored-b.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-mixed-cut-negative-b.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-clamp-invalid.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-join-lifetimes.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-late-install.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-future-times.yaml` (J9) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-first-reset-gate-only.yaml` (J10) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-reset-deletes-only.yaml` (J10) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-legacy-channel-list.yaml` (J3) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-double-answer.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-publish-as-attempt.yaml` (J4) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-next-as-attempt.yaml` (J4) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-balance-as-inflight.yaml` (J6) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-observer-refuses-native.yaml` (J5) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-operation-per-request.yaml` (J2) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-double-attempt.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-double-coded-answer.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-publish-as-refusal.yaml` (J4) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-next-as-refusal.yaml` (J4) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-missing-endpoint.yaml` (J9) | `api-accounting.completeness` | `api-accounting.completeness` |
| `runs/controls/api-proof-missing-lifetime-part.yaml` (J9) | `api-accounting.completeness` | `api-accounting.completeness` |
| `runs/controls/api-proof-drop-coded-answer.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-wrong-raw-caller.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/api-proof-swap-operation-kind.yaml` (J1) | `api-accounting.native-exact` | `api-accounting.native-exact` |
| `runs/controls/traffic-values-session-id-label.yaml`, the entry `controls/h-v-traffic-session-id-label.patch` | `traffic.cardinality` | `traffic.cardinality` |
| `runs/controls/traffic-values-skip-reply.yaml`, the entry `controls/h-v-traffic-skip-reply.patch` | `traffic.relay-replies` | `traffic.relay-replies` |
| `runs/controls/traffic-values-next-histogram-bucket.yaml`, the entry `controls/h-v-traffic-next-histogram-bucket.patch` | `traffic.series` | `traffic.series` |
| `runs/controls/traffic-values-redelivery-as-transition.yaml`, the entry `controls/h-v-traffic-redelivery-as-transition.patch` | `traffic.check-observations` | `traffic.check-observations` |
| `runs/controls/traffic-late-install.yaml` | `traffic.api-cumulative` | `traffic.api-cumulative`, `traffic.series` |
| `runs/controls/traffic-denied-raw-as-refusal.yaml` | `traffic.api-cumulative` | `traffic.api-cumulative`, `traffic.series` |
| `runs/controls/traffic-double-answer.yaml` | `traffic.api-cumulative` | `traffic.api-cumulative`, `traffic.series` |
| `runs/controls/traffic-unmapped-denial.yaml` | `traffic.api-attribution` | `traffic.api-cumulative`, `traffic.api-attribution`, `traffic.series` |
| `runs/controls/traffic-operation-counts-off.yaml` | `traffic.operation-outcomes` | `traffic.operation-outcomes`, `traffic.series` |
| `runs/controls/traffic-operation-double-outcome.yaml` | `traffic.operation-outcomes` | `traffic.operation-outcomes`, `traffic.series` |
| copy `traffic-reader-mixed-cut` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-missing-part` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-duplicate-part` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-out-of-range-part` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-missing-endpoint` | `traffic.api-interval` | `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-counter-reset` | `traffic.api-interval` | `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-invalid-balance` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-clamped-balance` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-join-lifetimes` | `traffic.api-interval` | `traffic.api-interval`, `traffic.series` |
| copy `traffic-reader-future-time` | `traffic.api-coherent` | `traffic.api-coherent`, `traffic.api-cumulative`, `traffic.api-interval`, `traffic.series` |
| `runs/controls/binding-machine-only.yaml` | `traffic.binding-gauges` | `traffic.binding-gauges` |
| `runs/controls/binding-nil-refresh.yaml` | `traffic.binding-freshness` | `traffic.binding-freshness` |
| `runs/controls/probe-values-last-send-plus-thirty.yaml`, the entry `controls/h-v-probe-last-send-plus-thirty.patch` | `probe.last-send` | `probe.last-send`, `probe.series` |
| `runs/controls/probe-values-overdue-twice.yaml`, the entry `controls/h-v-probe-overdue-twice.patch` | `probe.overdue` | `probe.overdue`, `probe.series` |
| `runs/controls/probe-handover-as-delivered.yaml` | `probe.receipts`, `probe.handover` | `probe.series`, `probe.receipts`, `probe.handover` |

<!-- envoyload:checks:end -->

Before a control runs, each leaf clause it must fail is expanded through `clauses.go`'s aggregate dependencies (`ExpandExpectedFailures`), and `expect_fail` holds that exact expanded set, the third column above.
A `must_pass` run has an empty `expect_fail`.
The judge checks both the failures and any unexpected pass, and refuses an unrelated extra failure.
A control whose patch does not apply, or whose build fails, is an infrastructure failure and never satisfies its expected failure; run `git apply --check` on each patch before building its copy.
Each entry of a source list of patches or rule thresholds is a run file of its own, `runs/controls/<source>-<entry>.yaml`, which applies that one patch or override and expects that one entry's expanded set, and the record keeps its patch and its clause: a run that applied every patch at once could let one patch's failure hide another patch that causes none.
Each control of `runs/h-v-counters.yaml`, `runs/controls/counters-*.yaml`, repeats that run's schedule, so a change to the run moves its controls with it: the same checks, observers, seed, builds with their settings, flags and tags, programs, phases, events and settle, and only what a control changes for itself, its `expect_fail`, a rule override or knob, a patch added to the harness or to a build, a tag added to a build, a fault on a phase whose base has none, or an event added to a phase (`TestEachCountersControlRepeatsItsBaseRunsSchedule`).
A check whose evidence lies in several run files has a case variant for each run file but its normal one (side A's `variantKinds` in `clauses.go`), and each such run file declares it: `runs/h-v-counters-repair.yaml` `repair_window` (`counters.repair-window`); `runs/h-v-recipients-eligibility.yaml` and `runs/controls/recipients-topic-only.yaml` `census_eligibility` (`recipients.eligibility`); `runs/h-v-recipients-record-loss.yaml` `census_record_loss` (`recipients.committed-uncounted`, `recipients.record-loss`); `runs/h-v-recipients-full-erasure.yaml` `census_full_erasure` (`recipients.full-erasure`); `runs/h-v-recipients-same-sequence.yaml` `census_same_sequence` (`recipients.full-erasure`, `recipients.baseline-clock`); `runs/h-v-traffic-binding-owned.yaml` and `runs/controls/binding-machine-only.yaml` `gauge_two_process` (`traffic.binding-gauges`); and `runs/h-v-traffic-binding-expiry.yaml` and `runs/controls/binding-nil-refresh.yaml` `gauge_binding_expiry` (`traffic.binding-freshness`).
A record of a case run is judged on its variant's clauses alone, a normal record on the clauses no variant names, and the check passes only where the record of each of its run files passes its own variant's clauses: a record of one of them alone is no pass.
Each reader copy of a case is judged on that case's record.

- **The never-relayed population is a control-only prerequisite.**
  `events.unrelayed-population` is required by `runs/controls/events-binding-unrelayed.yaml` (`variant: unrelayed_plant`) and its four copies, never by the ordinary event run.
  It is validated from the immutable raw process streams, control reports and consumer records before any copy applies; `own-moves` changes only the expected binding count, and `branch-none`, `zero-delivered` and `added-same` change the parsed rule and check view, never the raw population evidence.
  A failed population cannot be rescued by a copy; the judge also has the captured old-empty-relay record and incomplete-stream copies as negative population rows.

- **`count_at_send` runs a faulty build on purpose.**
  Its fault clause, side A's `events.count-at-send`, records the expected excess while side B's receipt equality fails; the judge accepts the control only with that exact expected failure.

- **`h-v-architecture`'s clauses are side A's in `clauses.go`.**
  Side A's pass is preliminary until the whole branch, side B's commits on it, is checked.

- **The old request-error and caller-window runs and patches are removed.**
  Their fault classes stay proved by the explicit native copies: an omitted coded answer, a wrong raw caller, an operation-kind swap, doubled attempts, and denied publishes and NEXT counted as API.
  The unrelated cardinality, relay-reply, body-bucket and transition controls stay.

## The comparison record

`comparison` in `results.json` is side A's extension object (`$defs.extension` of `testdata/results-v1.schema.json`), which requires only its `schema` number.
Side B fills it after the settle and validates it with `testdata/comparison-v1.schema.json`.
The API proof record of `h-v-api-accounting` is `testdata/api-proof-v1.schema.json`, and the compiled catalogue a head's capture writes is `testdata/api-catalogue-v1.schema.json`.
The three schemas refer to each other by their `$id` (`urn:envoyload:comparison-v1`, `urn:envoyload:api-proof-v1`, `urn:envoyload:api-catalogue-v1`), so side B's validator loads all three.

- **A section a run makes no comparison of is `null`, never left out.**
  A record whose `checks` include `h-v-counters`, `h-v-recipients`, `h-v-traffic` or `h-v-probe` needs `api` and its `proof`; `h-v-recipients` needs `census`; `h-v-probe` needs `probe`.

- **`before_counters: true`** makes `receipts`, `binding` and `never_relayed` null and needs at least one `not_available` row; `before_counters: false` allows none.

- **No alias validates.**
  A series row whose name starts `envoy_jetstream_` must be one of the nine API series, with exactly its labels, an H10A class, `caller` `none` for origin `sdk` and never `none` for origin `raw`; an `error` label, an unknown series or a caller exemption is refused.
  `no-outside-count` is refused on every series but `envoy_session_consumer_restarts_total`.

- **No repair validates.**
  An interval joins two cuts of one lifetime by index, or opens at the lifetime's zero start with its installation evidence; it has no field that could name a second lifetime.
  A complete cut has all four identity parts, no duplicate part, finite values and integer counts at most 2^53 − 1; an incomplete interval carries no L, U, width or rate, so a clamped bound cannot pass as complete.
  A census segment has `joined_to_previous: false`, and a full erasure has `unknown_history_before: true`.

- **Absent is not zero.**
  A census or gauge sample is `{"present": false, "value": null}` when the scrape served none; a normal build's census observation has no incarnation or nonce field.

- **No native proof is missing.**
  An API proof record has all ten cases and both counts-off rows, each executed and not skipped; an original (`mode: normal`) has every case passed, exit code 0, a complete export and no control; a control names one of the thirty identities with its fixed owning case and expected clause.

- **The per-minute readings, the role-send log and the series counts are judged again from their values.**
  `minutes`, `role_sends` and `cardinality` are null where the run makes no such comparison: the per-minute readings are `h-v-counters`' 15-minute run's, and the role-send log and the series counts `runs/h-v-traffic.yaml`'s.
  The judge decides `counters.minute-stored`, `counters.minute-delivered`, `counters.minute-refused`, `counters.minute-again` and `counters.minute-deadletter` from the minute windows of their reading, `traffic.role-caller-log` from `role_sends` and `traffic.cardinality` from `cardinality`, never from a verdict the record wrote: each passes where every row passes, fails on a failed row, and is incomplete where its field is null, holds no row, or a row lacks a value.
  A minute window's served value is the increase over the window, summed over the listeners, of the reading's series: `envoy_stream_messages_stored_total{family}` for `stored`, and `envoy_session_delivery_outcomes_total` with `outcome` `received` for `delivered`, `refused` for `refused`, `nak` and `redelivered` for `again`, and `dead_letter` for `deadletter`; the harness's count is its own events of the window, for `refused` the messages its `relay_refusal` stored in the window that a relay refused, never a registration refusal; the two agree within 1%.
  For `again` the harness's count is the sessions' `nak` replies and the frames their own subscriptions received with an `Envoy-Delivered` above 1, side A's record of each frame on its arrival (`DriverRecord.Arrivals`), an absent session's among them.
  A gap of a session's own subscription ("The oldest owed age") misses a frame only where a relay of that session that ran during it sent one, and a relay sends a frame only of a delivery it pulled from the session's consumer, so the delivery tap's pulled deliveries decide it: each delivery pulled from that consumer by a relay that ran during the gap, from that relay's start until it ended or the gap ended first, must have its frame among the frames the session's subscription received before the gap's start, the same stored sequence, stored time and delivery count, since the frame of a delivery pulled just before the gap may go out after the connection closed; the tap names the stream and not its identity, which the stored time stands for.
  Where no relay of the session ran during the gap, or every such delivery's frame arrived before it, the gap missed no frame and the window keeps its count.
  Where a delivery was pulled in the gap, or before it with no frame of it arrived before it, or the tap gives no record of the deliveries, or the gap names no session, each window that the span from the gap's start until the relays that ran during it ended, or the gap ended first, overlaps has no count, incomplete, its reason naming the session, the span and the pull or why there is no record.
  The comparison writer's record lists each such gap under `subscription_gaps`, with the relays that ran during it, the branch that held (`no_relay`, `no_pull`, `pulled`, `no_delivery_record` or `every_session`) and its evidence.
  A role send fails where no line, or the line of another send, is matched to it, and a line no send is matched to fails; with `log_complete` false a missing line is no evidence, and the comparison is incomplete.
  The series counts check each series the phase with ten times the sessions serves and the other does not, label by label: a value of the metric's declared list, `other` included where the list in code takes it, passes as `declared`; a value of a label kept whole (a plugin, a plugin version, a webhook's route, event or hook, and the labels below with no list in code) passes as `offered` only where the harness offered it in both phases, from the run's own script; a histogram bucket's `le` passes as `bucket`; any other value, a label the metric does not declare, a metric the reader holds no declaration of, and growth beyond the added series the record lists each fail the metric, naming the added series and the value no rule passed.
  The declared lists are the pinned catalogue's (`internal/bus/testdata/jetstream-api-catalogue.json`) for the JetStream API series and the series table's of `docs/architecture.md`, "Delivery and traffic series", for the others, with the lists in code it names: the subject families, the service-durable values, the refusal causes, the delivery statuses and the webhook action list (`webhook.ListedActions`).
  Every other metric a served-series file lists, and every series of Dispatch's own that its head capture answers, has a declaration too, from the list in code its callers pass: `envoy_listener_requests_total`'s `credential`, `envoy_role_kept_expired_total`'s `kept_by` and `stale`, the `result` of the dead letters and expiry notices, the legacy subjects' `kind`, the issuer gauge's `issuer`, the delivery duration's `delivery_status`, and Dispatch's publish-failure `reason`, held forwards' `holder_state`, named roles' `held` and CSP reports' `directive`, `format` and refusal `reason`; a plain counter's list takes no `other`.
  A label with no list in code is kept whole: the requests' `path`, the received messages' `source` and `topic_prefix`, the start time's `machine` and the refused bodies' `path`.
  `TestEveryLabelTheHeadCaptureServesIsDeclared` reads every `/metrics` answer of the head captures against the declarations.
  A phase with no session count, or a second phase with no more sessions than the first, is incomplete.

| Section | What it holds | Writers |
| --- | --- | --- |
| `checks`, `observers`, `before_counters` | the side B checks the record serves, the observers that ran (`counters` among them), and whether the build predates the delivery change | `compare.go` |
| `series` | every inventoried series of every program, with its program and harness values (or range), class, source, tolerance, verdict and `blocked_by` | `compare.go`, `durables.go` |
| `alerts` | each rule's expected and observed states and times, and its clause | `compare.go`, from side A's evaluator |
| `receipts` | relays and their records, stream readings and brackets, first receipts by class, `done` replies to forgotten frames, open sets, moves, the excess, missing records, the tap's completeness | `receipts.go` |
| `binding` | bind records, their checks and joined starts, the starts of a gain whose bind id no bind record holds (`unjoined_starts`), R1's count against the series, true, false and missed moves, the clock margin | `binding.go` |
| `never_relayed` | `planted_ids`, `arm`, `engaged`, `spool`, `admission_stage`, `count`, `restart_moves`, `earlier_records`, verdict | `r7_evidence.go` |
| `not_available` | each comparison a `before_counters: true` build cannot make, with its clause | `receipts.go` |
| `api` | measured lifetimes with identity, connections, installation, cuts, intervals and samples; modes not run; observers; denial log parts and attributions; operation outcomes; the same-head proof | `api_cuts.go`, `api_compare.go`, `api_operations.go`, `api_proof.go`, `program_lifetimes.go`, `denial_logs.go` |
| `census` | the authoritative committed records, each program's observations, per-identity completion with each removal's proving read or failed read, segments with the evidence of their starts (saved floor, first sequence, restart bracket, stream creation), their starting, largest and increased U, retained identities counted again, local increments and repeated batch, resets by process generation, and C1's eligibility evidence; the writer builds it with `CensusComparisonOf` from a reader case's record (`census_cases.go`) and the independent stream consumer's read of each stored message, `CensusComparison.Derive` fills every derived field, and each reader derives them again and fails a record that states otherwise | `census_evidence.go`, `census_cases.go`, `census_compare.go`, `settle.go` |
| `binding_gauges` | each process generation's positive evidence, results that refresh nothing, metric-clock moves, expected and served contributions, and the unchanged checks | `binding_gauges.go`, `binding_gauge_cases.go` |
| `probe` | the pacer's generations and moves, the stops P1 to P5, the run's evaluator's intervals, and each path's sends, receipts and overdue counts from the probe's lines | `probe_clock.go`, `probe_control.go` |
| `owed_age` | the rule the build serves, with its commit, the series that chose it, and the read counter and read deadline its docs give; the run's controls; each 10-second sample of `live` and `unresponsive`: its time, state and rule, the served maximum and each listener process's part in it, the range's ends and the message of each, or the full gauge's expected message, whether it is compared, its verdict and why; and the counts by state; `counters.owed-age` is read from the samples' values ("The oldest owed age") | `owed_age.go` |
| `minutes` | each minute window of each per-minute reading: the reading, the window, the labels, the served increase, the harness's count, the class, tolerance and verdict | `compare.go` |
| `role_sends` | whether every listener output was read whole, each role send the harness made with its matched log line or none, and each line no send is matched to | `compare.go` |
| `cardinality` | the two phases with their live sessions and the values the harness offered of each label kept whole, and each program's metric with its series count in each and each series the second added, its labels and the rule that passed each | `compare.go`; the comparison writer fills each phase's `offered` from the run's own script, the values its drivers offered of every label kept whole, with the `path` `/v1/registry/` of `envoy_listener_requests_total` in each phase in which the observer read a held session's registry ("The oldest owed age", "The registry states"), and a value it does not write passes no rule |

### Stable field paths

These paths keep their names and meanings in every later version of the three schemas; a later version adds fields beside them.
Downstream readings of the move excess, of the moves and of the API attribution, the recovery driver and the benchmark read them, and each is told the schema's path and head after the schema commit.

- `comparison.schema`, `comparison.checks`, `comparison.before_counters`

- `comparison.series[].program`, `.instance_id`, `.series`, `.labels`, `.class`, `.source`, `.program_value`, `.harness_value`, `.harness_lower`, `.harness_upper`, `.exercised`, `.verdict`, `.blocked_by`

- `comparison.alerts[].rule`, `.expected`, `.pending_at`, `.firing_at`, `.verdict`

- `comparison.receipts.relays[].relay_id`, `.session_id`, `.process.machine_id`, `.process.process_id`, `.process.instance_id`, `.boundary`

- `comparison.receipts.open_sets[].at`, `.kind`, `.open_for_certain`, `.unsure`, `.program_value`

- `comparison.receipts.moves[].kind`, `.from`, `.to`, `.at`

- `comparison.receipts.excess.total`, `.delivered`, `.distinct_pairs`, `.by_move[]`, `.moves_by_kind.machine`, `.moves_by_kind.binding`, `.pairs_only_after_handover`

- `comparison.binding.rule_count`, `.series_value`, `.true_moves`, `.false_moves`, `.missed_moves`, `.clock.margin_s`, `.binds[].branch`, `.binds[].starts[]`

- `comparison.never_relayed.planted_ids`, `.arm`, `.engaged`, `.spool`, `.admission_stage`, `.count`

- `comparison.not_available[].clause`

- `comparison.api.lifetimes[].program`, `.instance_id`, `.lifetime_id`, `.lifetime_start`, `.cuts[].totals`, `.cuts[].families`, `.cuts[].cut_timestamp`, `.cuts[].status`, `.intervals[].L`, `.intervals[].U`, `.intervals[].elapsed_s`, `.intervals[].status`, `.samples[].relations`

- `comparison.api.operations[].caller`, `.kind`, `.outcome`, `.code`, `.verdict`

- `comparison.api.proof.source_commit`, `.verdict`

- `comparison.census.authoritative[].baseline_sequence`, `.baseline_written_at`, `.committed_uncounted`, `.nonce`, `comparison.census.segments[].start`, `.uncounted_max`, `.unknown_history_before`, `comparison.census.resets[]`

- `comparison.binding_gauges.processes[].expected[]`, `.samples[]`

- `comparison.owed_age.build.commit`, `.build.rule`, `.build.deciding_series`, `.samples[].at`, `.samples[].state`, `.samples[].rule`, `.samples[].served`, `.samples[].low_s`, `.samples[].high_s`, `.samples[].low_message`, `.samples[].high_message`, `.samples[].expected_message`, `.samples[].compared`, `.samples[].verdict`, `.samples[].reason`, `.counts`

- `comparison.minutes[].reading`, `.from`, `.to`, `.labels`, `.program_value`, `.harness_value`, `.verdict`

- `comparison.role_sends.log_complete`, `.sends[].path`, `.sends[].caller_class`, `.sends[].caller`, `.sends[].line`, `.sends[].verdict`, `.unmatched_lines[]`, `.verdict`

- `comparison.cardinality.low.phase`, `.low.live_sessions`, `.low.offered[]`, `.high.phase`, `.high.live_sessions`, `.high.offered[]`, `.metrics[].program`, `.metrics[].metric`, `.metrics[].low_series`, `.metrics[].high_series`, `.metrics[].added[].series`, `.metrics[].added[].labels`, `.metrics[].added[].rules`, `.metrics[].added[].verdict`, `.metrics[].verdict`

- `comparison.probe.intervals.probe_scrape_s`, `.intervals.listener_scrape_s`, `.intervals.evaluation_s`, `.paths[].path`, `.paths[].sends[].generation`, `.paths[].sends[].sent_at`, `.paths[].receipts[].at`, `.paths[].overdue[].sent_at`, `.paths[].overdue[].at`, `.stops[].stop`, `.stops[].action_at`, `.stops[].ended_at`, `.stops[].receipts[].receipt.path`, `.stops[].receipts[].receipt.sent_at`, `.stops[].receipts[].receipt.at`, `.stops[].first_restart_event.end.killed_at`, `.stops[].first_restart_event.start.resume.answer_at`, `.stops[].restart_event.end.killed_at`, `.stops[].restart_event.start.resume.answer_at`

- In an API proof record: `source_commit`, `mode`, `cases.J1` to `cases.J10` `.verdict`, `counts_off.J5`, `counts_off.J6`, `binaries[]`, `control.id`, `control.matched`, `verdict`

- In a catalogue record: `source_commit`, `series`, `callers`, `families`, `raw_refusal_causes`, `codes`, `cut_valid`

No request-level error or caller alias is written for a downstream reader.

