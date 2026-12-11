// The target process proof's relay rows (verification-results-targets.ts), the second part of
// check v-ci-relay: ci.yaml's selection-report job sends the snapshot ci.yaml's changes job wrote
// (.github/ci-notes/ci.md#the-selection-report-relay), and Dispatch stores it only where GitHub's
// record of the check run the snapshot names, the fixture's job of that check run, is the changes
// job of the relay's own run and attempt. Row 1 is stored, and the target it names not selected
// derives as R1 says; rows 2 to 4 are each refused, naming the cause, and store nothing. Each fault
// v-ci-relay's negative control names makes its row fail: a Dispatch that admits any job of
// ci.yaml stores row 2, one that skips the run and attempt comparison stores row 3, and one that
// reads the job from the snapshot's own words stores row 4's second snapshot.
import { equalEvidence } from "../ci-target-results-compare";
import type { Relay } from "./verification-results-target-action";
import { base, block, source } from "./verification-results-target-common";
import type { TargetRig } from "./verification-results-target-rig";

/** One refused send: what it is, its fault of the relay, the producer the snapshot names in its
 *  own words where they are not the record's, and what Dispatch's refusal says. */
interface RefusedSend {
  what: string;
  relay: (relay: Relay) => Relay;
  words?: (relay: Relay) => Relay["producer"];
  says: string[];
}

const anotherJob = (sender: string) => (relay: Relay) => ({ ...relay, sender });
const recordedAs = (change: Partial<Relay["producer"]>) => (relay: Relay) => ({
  ...relay,
  producer: { ...relay.producer, ...change },
});
const relayOnly = ["CHECK_NOT_THIS_JOBS", "only ci.yaml's verified selection-report job sends"];

const refusedRows: { id: string; sends: RefusedSend[] }[] = [
  {
    id: "relay-row-2-another-job-of-ci-yaml-refused",
    sends: [
      { what: "the changes job's own report", relay: anotherJob("changes"), says: relayOnly },
      { what: "a report of lint", relay: anotherJob("lint"), says: relayOnly },
    ],
  },
  {
    id: "relay-row-3-another-run-or-attempt-refused",
    sends: [
      {
        what: "a snapshot of another run",
        relay: (relay) => recordedAs({ runId: relay.runId + 1 })(relay),
        says: ["CHECK_RUN_NOT_THE_RUNS", "only from the changes job of its own run"],
      },
      {
        what: "a snapshot of another attempt of the same run",
        relay: (relay) => ({ ...relay, runAttempt: relay.producer.runAttempt + 1 }),
        says: ["CHECK_RUN_NOT_THE_RUNS", "only from the changes job of its own attempt"],
      },
    ],
  },
  {
    id: "relay-row-4-another-named-job-refused",
    sends: [
      {
        what: "a snapshot that names another job",
        relay: recordedAs({ name: "lint" }),
        says: ["CHECK_NOT_THIS_JOBS", "only ci.yaml's changes job writes the snapshot"],
      },
      {
        what: "a snapshot whose own words name changes while GitHub records lint",
        relay: recordedAs({ name: "lint" }),
        words: (relay) => ({ ...relay.producer, name: "changes" }),
        says: ["CHECK_NOT_THIS_JOBS", "only ci.yaml's changes job writes the snapshot"],
      },
    ],
  },
];

export async function runRelayRows(rig: TargetRig): Promise<void> {
  await rig.proof.runCase("relay-row-1-changes-snapshot-stored", () => storedRelay(rig));
  for (const row of refusedRows)
    await rig.proof.runCase(row.id, () => refusedRelay(rig, row.id, row.sends));
}

/** The selection reports stored with a row of label, with each relay and producer identity. */
async function storedFor(rig: TargetRig, label: string): Promise<string> {
  return rig.proof.sql(
    `select coalesce(string_agg(concat_ws('|',h.header->>'job',h.header->>'job_name',h.header->>'check_run_id',h.header->>'producer_job',h.header->>'producer_check_run_id',h.header->>'run_id',h.header->>'run_attempt'),',' order by h.recorded_at),'') from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id where h.project_key='TGT' and r.target='${label}'`
  );
}

async function storedRelay(rig: TargetRig): Promise<undefined> {
  const { proof, actionRun, bundle, selection, outcome } = rig;
  const id = "relay-row-1-changes-snapshot-stored";
  const label = `//proof:${id}`;
  const issue = await proof.seedIssue("TGT", id, block("target", label));
  await actionRun({ directory: bundle(label), head: base });
  const relay = rig.relay();
  await selection(label, source, base, { relay: () => relay });
  equalEvidence(
    "the relay's stored report and verified relay and producer identities",
    await storedFor(rig, label),
    [
      relay.sender,
      relay.sender,
      relay.checkRunId,
      relay.producer.name,
      relay.producer.checkRunId,
      relay.runId,
      relay.runAttempt,
    ].join("|")
  );
  await outcome(issue, "target", source, "pass", { execution: "executed", base, terminal: base });
  return undefined;
}

async function refusedRelay(rig: TargetRig, id: string, sends: RefusedSend[]): Promise<undefined> {
  const { proof, actionRun, bundle, selection, outcome } = rig;
  const label = `//proof:${id}`;
  const issue = await proof.seedIssue("TGT", id, block("target", label));
  await actionRun({ directory: bundle(label), head: base });
  const counts =
    "select (select count(*) from ci_selection_reports where project_key='TGT')::text || '/' || (select count(*) from ci_selection_rows r join ci_selection_reports h on h.id=r.report_id where h.project_key='TGT')::text";
  for (const send of sends) {
    const before = await proof.sql(counts);
    const result = await selection(label, source, base, {
      relay: send.relay,
      words: send.words,
      refused: true,
    });
    if (!result.refused) throw new Error(`${id}: Dispatch stored ${send.what}`);
    for (const said of send.says)
      if (!result.log.includes(said))
        throw new Error(`${id}: the refusal of ${send.what} does not say ${said}: ${result.log}`);
    equalEvidence(`${id}: ${send.what} stored nothing`, await storedFor(rig, label), "");
    equalEvidence(`${id}: refusal stored no headers or rows`, await proof.sql(counts), before);
  }
  await outcome(issue, "target", source, "no_result");
  return undefined;
}
