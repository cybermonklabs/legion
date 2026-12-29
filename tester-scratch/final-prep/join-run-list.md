# Recipient join run-or-carry list

The architect requires joining #11527, recipient writer at 3594db6ca0b14fcf368eb616f82590cf72a24afa, before #12926 merges. The joined SHA is not yet known. No joined result is claimed.

RUN once at the joined SHA:
- c-burst's three actual plain/parent/session cases; controls only where joined code changes their causal paths, reuse existing input generator.
- c-order's named outbox cases, whose batch/read/publisher/record paths change. Current positive root inventory is jobs/1d6e245b/plan-outbox.json, label pos-outbox-order (74), excluding burst3 already separated. Add repaired mixed-session fixture.
- All controls whose edited function or named case the join changes in batch.go, batch_read.go, publisher.go, delivered_graph.go and recipient records. Carry other final controls from their actual 1d6e245b execution or earlier qualifying head. No control with compile failure or wrongly succeeding case qualifies.
- TestTheOutboxRunsNoRecipientLookupForAMarkedEvent.
- TestAnEventAnOlderBuildWroteReachesTheRecipientsTheLookupsName.
- TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished.
- TestTheLookupPathWritesARowForEachSessionTheEventReached.
- TestALostHoldKeepsTheRowOfARoleItsRecordLeavesOut.
- New joined case: a batched send without a confirmed answer cannot write its recipient row after the hold is lost; effective control removes that guard.
- Cmd/dispatch first successful process cases and target remainder; one test fixture is being corrected (credential keeper no longer accepted), so no cmd result at1d6e qualifies.
- Two-real-build roll and control27, whose single publish site now calls publishCopy. First setup/test at1d6e never ran (missing tag then known compile defect), so no rerun of passed behavior.
- Envoy's three failed build-vet targets, plus checks reached by the joined Go source and required Gazelle. Infra/daemon/tag-set passes remain carried if their inputs remain qualified.

CARRY from1d6e where not reached by join:
- Real grant/containment/API/infra cases in plan-rest:14 top-level cases, each passed.
- Graphstore2 labels, unless joined graph API changes them.
- Bus2.10 fallback row if bus code and its old-server runner unchanged; recipient join can change outbox path, so judge that part from actual joined diff.
- Module vet targets that passed and whose inputs the join does not change; no whole-module repetition without affected input.
- c-stream/control import carries from the original runs qualified by one reader. c-import positive own final scan is running; source changes may require rescan, not rerunning planted controls.

Evidence preserved at final/1d6e245b and logs/1d6e245b-*. No stopped or not-yet-observed Job counts as pass. c-burst is recorded59131850; c-order failed055231fa at1d6e because f36f wrongly passed and cmd tests could not compile. Those are repaired in the joined change, not waived.
