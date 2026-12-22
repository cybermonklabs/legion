// The writes the phases make: a project and an issue as alice, and the step and plan writes of the
// daemon, with recordWrite checking the record each one must append.
import { frames, framesOf } from "./bus";
import { sleep } from "./clock";
import { asDaemon, daemon, type Json, must, req } from "./http";
import { options } from "./options";
import { lastSeq, logAfter, logHead, stepRecord, withoutAudience, withoutChanged } from "./reads";
import { recordSubject, recordTypes } from "./records";
import { check } from "./report";
import { sessions } from "./state";

export async function makeProject(name: string): Promise<void> {
  const answer = await req(
    "POST",
    "/api/v1/projects",
    { cookie: sessions.alice },
    { key: options.project, name }
  );
  if (answer.status >= 300 && answer.status !== 409)
    throw new Error(`create project ${options.project}: ${answer.status} ${answer.text}`);
}

export async function newIssue(title: string, who = sessions.alice): Promise<string> {
  return String(
    (
      await must(
        "POST",
        "/api/v1/issues",
        { cookie: who },
        { project: options.project, spec: "A run.\n", title }
      )
    ).key
  );
}

export const identity = (step: number, role: string, type: string, generation = 1) => ({
  generation,
  kind: "step",
  role,
  step,
  task: "default",
  type,
});
export const retro = {
  generation: 1,
  kind: "retro",
  role: "implementer",
  step: 0,
  task: "default",
};
export const agentOf = (key: string, role: string) =>
  `legion-${options.project.toLowerCase()}-${key.toLowerCase()}-${role}`;

export interface Expect {
  event: boolean;
  type: string;
  changed?: string[];
  node: string;
}

// recordWrite makes one step or plan write as the daemon and checks the record it must append: one
// row of the events log that no issue owns, its payload the route's answer and (for a step) the steps
// read's record plus changed, but for plan_document, which the steps read fills from the plan in
// force and the event carries as null, published once on the record family and on no issue subject,
// and the issue's sequence unmoved. A write that sets nothing appends no row and publishes nothing.
export async function recordWrite(
  label: string,
  key: string,
  path: string,
  body: Json,
  expect: Expect
): Promise<void> {
  const cursor = await logHead();
  const seqBefore = await lastSeq(key);
  const framesBefore = frames().length;
  const answer = await asDaemon("PUT", path, body);
  check(
    `${label}: answers 200`,
    answer.status === 200,
    `${answer.status} ${answer.status === 200 ? "" : answer.text.slice(0, 300)}`
  );
  const rows = (await logAfter(cursor)).filter((event) => recordTypes.includes(event.type));
  const seqAfter = await lastSeq(key);
  check(
    `${label}: the issue's last_seq does not move`,
    seqAfter === seqBefore,
    `${seqBefore} -> ${seqAfter}`
  );
  if (!expect.event) {
    await sleep(1500);
    const late = frames()
      .slice(framesBefore)
      .filter((frame) => recordTypes.includes(frame.event.type));
    check(
      `${label}: appends no record and publishes none`,
      rows.length === 0 && late.length === 0,
      `log +${rows.length}, bus +${late.length}`
    );
    return;
  }
  const row = rows.find((event) => event.type === expect.type);
  check(
    `${label}: appends exactly one ${expect.type} row`,
    rows.length === 1 && row !== undefined,
    rows.map((event) => `${event.id}:${event.type}`)
  );
  if (row === undefined) return;
  check(
    `${label}: no issue owns the row (issue_key null), and its payload names the issue`,
    row.issue_key == null && row.payload?.issue === key,
    {
      issue_key: row.issue_key,
      payload_issue: row.payload?.issue,
    }
  );
  check(
    `${label}: payload less changed is the route's answer less write_recipients`,
    Bun.deepEquals(withoutChanged(row.payload), withoutAudience(answer.json), true),
    {
      answer: answer.json,
      payload: row.payload,
    }
  );
  if (expect.type === "step.recorded") {
    const read = await stepRecord(key, expect.node);
    // The steps read states the run's plan in force (plan_document); the write reads no plan, so the
    // event carries null there, and the record is compared without that field.
    const { plan_document: published, ...payload } = withoutChanged(row.payload);
    const { plan_document: _planInForce, ...record } = read ?? {};
    check(
      `${label}: payload less changed and plan_document is the steps read's record`,
      read !== undefined && Bun.deepEquals(payload, record, true),
      { payload: row.payload, read }
    );
    check(
      `${label}: payload's plan_document is null`,
      published === null,
      `plan_document ${JSON.stringify(published)}`
    );
  }
  check(
    `${label}: payload id is the node's id`,
    row.payload?.id === expect.node,
    `${row.payload?.id} want ${expect.node}`
  );
  if (expect.changed) {
    check(
      `${label}: changed names the fields the write set`,
      Bun.deepEquals(row.payload?.changed, expect.changed),
      `changed ${JSON.stringify(row.payload?.changed)} want ${JSON.stringify(expect.changed)}`
    );
  }
  check(
    `${label}: the row notifies nobody and is the daemon's`,
    row.notify === false && row.actor?.id === daemon().id,
    { actor: row.actor, notify: row.notify }
  );
  const copies = await framesOf(row.id, 1);
  await sleep(300);
  const all = frames().filter((frame) => frame.event.id === row.id);
  const subjects = all.map((frame) => frame.subject);
  check(
    `${label}: published once, on ${recordSubject(key, expect.type)}, and on no other subject`,
    Bun.deepEquals(subjects, [recordSubject(key, expect.type)]),
    subjects
  );
  const event = copies[0]?.event ?? {};
  check(
    `${label}: the published event carries issue_key, project, seq 0, quiet and the stored payload`,
    event.issue_key === key &&
      event.project === options.project &&
      (event.seq ?? 0) === 0 &&
      event.quiet === true &&
      Bun.deepEquals(event.payload, row.payload, true),
    {
      issue_key: event.issue_key,
      project: event.project,
      quiet: event.quiet,
      seq: event.seq,
    }
  );
}
