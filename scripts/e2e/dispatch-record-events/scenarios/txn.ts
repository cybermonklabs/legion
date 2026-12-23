// run.sh's txn mode: a trigger that refuses the record's insert fails the step or plan write with
// nothing kept and nothing published, and the same write allowed again leaves one of each.
import { frames } from "../driver/bus";
import { iso, sleep } from "../driver/clock";
import { sql } from "../driver/db";
import { type Answer, asDaemon, signIn } from "../driver/http";
import { logAfter, logHead, stepRecord } from "../driver/reads";
import { check } from "../driver/report";
import { sessions } from "../driver/state";
import { agentOf, identity, makeProject, newIssue } from "../driver/writes";

async function refused(
  type: string,
  write: () => Promise<Answer>
): Promise<{ status: number; rows: number; frames: number }> {
  await sql(
    `create or replace function dispatch_record_events_refuse() returns trigger language plpgsql as $$ begin if new.type = '${type}' then raise exception 'dispatch-record-events refuses ${type}'; end if; return new; end $$; create trigger dispatch_record_events_refuse before insert on events for each row execute function dispatch_record_events_refuse();`
  );
  const cursor = await logHead();
  const framesBefore = frames().length;
  let answer: Answer;
  try {
    answer = await write();
  } finally {
    await sql(
      "drop trigger dispatch_record_events_refuse on events; drop function dispatch_record_events_refuse();"
    );
  }
  await sleep(1500);
  const rows = (await logAfter(cursor)).filter((event) => event.type === type).length;
  const published = frames()
    .slice(framesBefore)
    .filter((frame) => frame.event.type === type).length;
  return { frames: published, rows, status: answer.status };
}

export async function txn(): Promise<void> {
  sessions.alice = await signIn("alice");
  await makeProject("Dispatch record events");
  const key = await newIssue("One transaction");
  const id = crypto.randomUUID();
  const body = {
    ...identity(1, "implementer", "implementation"),
    agent: agentOf(key, "implementer"),
    started_at: iso(),
  };
  const stepRefused = await refused("step.recorded", () =>
    asDaemon("PUT", `/api/v1/issues/${key}/steps/${id}`, body)
  );
  const kept = await stepRecord(key, id);
  check(
    "with the record's insert refused, the step write fails and keeps neither its record nor a row, and publishes nothing",
    stepRefused.status >= 500 &&
      kept === undefined &&
      stepRefused.rows === 0 &&
      stepRefused.frames === 0,
    { ...stepRefused, record: kept ? "kept" : "absent" }
  );
  const cursor = await logHead();
  const again = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${id}`, body);
  const rows = (await logAfter(cursor)).filter((event) => event.type === "step.recorded").length;
  check(
    "the same step write, allowed, leaves its record and one row",
    again.status === 200 && (await stepRecord(key, id)) !== undefined && rows === 1,
    { rows, status: again.status }
  );

  const planId = crypto.randomUUID();
  const plan = {
    generation: 1,
    source: "default",
    tasks: [{ id: "default", needs: [], steps: ["implementer", "tester+reviewer"] }],
  };
  const planRefused = await refused("plan.recorded", () =>
    asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, plan)
  );
  check(
    "with the record's insert refused, the plan write fails and appends no row, and publishes nothing",
    planRefused.status >= 500 && planRefused.rows === 0 && planRefused.frames === 0,
    planRefused
  );
  const planCursor = await logHead();
  const planAgain = await asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, plan);
  const planRow = (await logAfter(planCursor)).find((event) => event.type === "plan.recorded");
  check(
    "the same plan write, allowed, is a first write (changed names issue): the refused write kept no plan",
    planAgain.status === 200 &&
      Array.isArray(planRow?.payload?.changed) &&
      planRow.payload.changed.includes("issue"),
    {
      changed: planRow?.payload?.changed,
      status: planAgain.status,
    }
  );
}
