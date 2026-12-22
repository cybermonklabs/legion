// run.sh's core mode: one record per step or plan write that sets a field, published on the record
// family alone, in no issue's event list, with the issue's sequence, its fenced writes and alice's
// unread dot unmoved.
import { frames, streamCounts } from "../driver/bus";
import { iso } from "../driver/clock";
import { type Answer, asDaemon, daemon, type Json, must, req, signIn } from "../driver/http";
import { options } from "../driver/options";
import {
  issueEvents,
  lastSeq,
  listed,
  logAfter,
  logHead,
  markRead,
  withoutChanged,
} from "../driver/reads";
import { recordTypes } from "../driver/records";
import { check, note } from "../driver/report";
import { sessions } from "../driver/state";
import {
  agentOf,
  type Expect,
  identity,
  makeProject,
  newIssue,
  recordWrite,
  retro,
} from "../driver/writes";

export async function core(): Promise<void> {
  sessions.alice = await signIn("alice");
  sessions.bob = await signIn("bob");
  await makeProject("Dispatch record events");
  const key = await newIssue("A run of steps");
  const mark = await lastSeq(key);
  await markRead(key, mark);
  const before = await listed(key);
  note(
    `${key}: alice read through ${mark}; listing last_seq ${before?.last_seq} updated_at ${before?.updated_at}`
  );

  const planPath = (id: string) => `/api/v1/issues/${key}/plans/${id}`;
  const stepPath = (id: string, version = 1, suffix = "") =>
    `/api/v${version}/issues/${key}/steps/${id}${suffix}`;
  const planId = crypto.randomUUID();
  const artifact = crypto.randomUUID();
  const planV1 = {
    artifact_id: artifact,
    generation: 1,
    source: "owner",
    tasks: [{ id: "default", needs: [], steps: ["planner", "implementer", "tester", "reviewer"] }],
    version: 1,
  };
  const planV2 = {
    ...planV1,
    tasks: [
      {
        id: "default",
        needs: [],
        steps: ["planner", "implementer", "tester", "reviewer", "acceptance:owner"],
      },
    ],
    version: 2,
  };
  await recordWrite("plan make", key, planPath(planId), planV1, {
    event: true,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite("plan sent again", key, planPath(planId), planV1, {
    event: false,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite("plan version 2", key, planPath(planId), planV2, {
    changed: ["source", "artifact_id", "version", "tasks"],
    event: true,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite(
    "plan version 1 again (below the held version)",
    key,
    planPath(planId),
    planV1,
    { event: false, node: planId, type: "plan.recorded" }
  );

  const run = Object.fromEntries(
    ["a", "b", "c", "d", "e", "f"].map((name) => [name, crypto.randomUUID()])
  );
  const step = (
    label: string,
    id: string,
    body: Json,
    expect: Partial<Expect> & { event: boolean },
    path = stepPath(id)
  ) => recordWrite(label, key, path, body, { node: id, type: "step.recorded", ...expect });
  await step(
    "run a planner start",
    run.a,
    { ...identity(1, "planner", "planning"), agent: agentOf(key, "planner"), started_at: iso() },
    { event: true }
  );
  await step(
    "run a planner end passed",
    run.a,
    { ...identity(1, "planner", "planning"), ended_at: iso(), model: "m", result: "passed" },
    { changed: ["model", "result", "ended_at"], event: true }
  );
  await step(
    "run b implementer start",
    run.b,
    {
      ...identity(2, "implementer", "implementation"),
      agent: agentOf(key, "implementer"),
      started_at: iso(),
    },
    { event: true }
  );
  await step(
    "run b implementer end passed",
    run.b,
    {
      ...identity(2, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "passed",
    },
    { event: true }
  );
  await step(
    "run c tester start",
    run.c,
    { ...identity(3, "tester", "testing"), agent: agentOf(key, "tester"), started_at: iso() },
    { event: true }
  );
  const failed = {
    ...identity(3, "tester", "testing"),
    ended_at: iso(),
    model: "m",
    result: "failed",
    returned_to: 2,
  };
  await step("run c tester end failed, back to step 2", run.c, failed, {
    changed: ["model", "result", "ended_at", "returned_to"],
    event: true,
  });
  await step("run c tester end sent again", run.c, failed, { event: false });
  await step(
    "run d implementer rerun start",
    run.d,
    {
      ...identity(2, "implementer", "implementation"),
      agent: agentOf(key, "implementer"),
      started_at: iso(),
    },
    { event: true }
  );
  await step(
    "run d implementer rerun end passed",
    run.d,
    {
      ...identity(2, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "passed",
    },
    { event: true }
  );
  await step(
    "run e tester rerun start",
    run.e,
    { ...identity(3, "tester", "testing"), agent: agentOf(key, "tester"), started_at: iso() },
    { event: true }
  );
  await step(
    "run e tester rerun end passed (v2)",
    run.e,
    { ...identity(3, "tester", "testing"), ended_at: iso(), model: "m", result: "passed" },
    { event: true },
    stepPath(run.e, 2)
  );
  const commits = { end_commit: "b".repeat(40), start_commit: "a".repeat(40) };
  await step(
    "run e commit set (v2)",
    run.e,
    commits,
    { changed: ["start_commit", "end_commit"], event: true },
    stepPath(run.e, 2, "/commit-set")
  );
  await step(
    "run e commit set sent again",
    run.e,
    commits,
    { event: false },
    stepPath(run.e, 2, "/commit-set")
  );
  await step(
    "run e experiment",
    run.e,
    { experiment: "exp-one", variant: "control" },
    { changed: ["experiment", "variant"], event: true },
    stepPath(run.e, 1, "/experiment")
  );
  await step(
    "run f retro start",
    run.f,
    { ...retro, agent: agentOf(key, "retro"), started_at: iso() },
    { event: true }
  );
  await step(
    "run f retro rating",
    run.f,
    { rating: 4, rating_reason: "fine" },
    { changed: ["rating", "rating_reason"], event: true },
    stepPath(run.f, 1, "/rating")
  );
  {
    const cursor = await logHead();
    const answer = await req(
      "PUT",
      stepPath(crypto.randomUUID()),
      { cookie: sessions.alice },
      { ...identity(4, "reviewer", "review"), agent: "x", started_at: iso() }
    );
    const rows = (await logAfter(cursor)).filter((event) => recordTypes.includes(event.type));
    check(
      "a person's step write is refused 403 STEP_WRITER and appends nothing",
      answer.status === 403 && answer.text.includes("STEP_WRITER") && rows.length === 0,
      `${answer.status} ${answer.text.slice(0, 120)}; log +${rows.length}`
    );
  }

  // The issue's own event lists hold no record; the whole log holds each one, owned by no issue.
  {
    const v1 = (await issueEvents(key, 1)).filter((event) => recordTypes.includes(event.type));
    const v2 = (await issueEvents(key, 2)).filter((event) => recordTypes.includes(event.type));
    const log = (await logAfter(0)).filter((event) => recordTypes.includes(event.type));
    check(
      "GET /api/v1 and /api/v2 issues/{key}/events list no record",
      v1.length === 0 && v2.length === 0,
      { v1: v1.length, v2: v2.length }
    );
    check(
      "GET /api/v1/events/log lists every record, each with issue_key null",
      log.length === 16 && log.every((event) => event.issue_key == null),
      {
        records: log.length,
        with_issue_key: log.filter((event) => event.issue_key != null).length,
      }
    );
  }

  // The issue as alice reads it is as it was before the record writes.
  {
    const after = await listed(key);
    check(
      "after the record writes, last_seq and updated_at are unchanged and alice's dot stays off",
      after?.last_seq === before?.last_seq &&
        after?.updated_at === before?.updated_at &&
        (after?.last_seq ?? 0) <= mark,
      {
        after: { last_seq: after?.last_seq, updated_at: after?.updated_at },
        before: { last_seq: before?.last_seq, updated_at: before?.updated_at },
        mark,
      }
    );
    check(
      "the listing serves no unread_seq",
      after !== undefined && !("unread_seq" in after),
      Object.keys(after ?? {}).filter((name) => name.includes("unread"))
    );
  }

  // The timeline as the record family alone states it equals the steps read.
  {
    const steps = await must("GET", `/api/v1/issues/${key}/steps`, { cookie: sessions.alice });
    const fromApi = new Map<string, Json>();
    for (const task of steps.tasks ?? [])
      for (const runRecord of task.steps ?? []) fromApi.set(runRecord.id, runRecord);
    const fromBus = new Map<string, Json>();
    for (const frame of frames()
      .filter(
        (frame) =>
          frame.event.type === "step.recorded" &&
          frame.subject.startsWith(`notifications.dispatch.record.${options.project}.${key}.`)
      )
      .sort((left, right) => left.event.id - right.event.id)) {
      fromBus.set(frame.event.payload.id, withoutChanged(frame.event.payload));
    }
    const differences: string[] = [];
    for (const [id, runRecord] of fromApi) {
      const published = fromBus.get(id);
      if (!published) {
        differences.push(`${id} absent from the record family`);
        continue;
      }
      for (const field of [
        "task",
        "step",
        "kind",
        "role",
        "started_at",
        "ended_at",
        "result",
        "returned_to",
        "attempt",
        "generation",
        "agent",
        "model",
        "rating",
        "experiment",
        "variant",
        "start_commit",
        "end_commit",
      ]) {
        if (!Bun.deepEquals(published[field], runRecord[field])) differences.push(`${id} ${field}`);
      }
    }
    check(
      "each run's boundaries, result, return and attempt, read from the record family alone, equal the steps read",
      fromApi.size === 6 && fromBus.size === 6 && differences.length === 0,
      {
        api: fromApi.size,
        bus: fromBus.size,
        differences,
      }
    );
  }

  // A fenced write sent at the sequence read before a record write is not refused.
  const surfaces: { label: string; send: (sequence: number) => Promise<Answer> }[] = [
    {
      label: "PATCH /api/v1/issues/{key} (title)",
      send: (sequence) =>
        req(
          "PATCH",
          `/api/v1/issues/${key}`,
          { cookie: sessions.alice },
          { expected_sequence: sequence, title: `A run of steps, fenced at ${sequence}` }
        ),
    },
    {
      label: "POST /api/v1/issues/{key}/status-change",
      send: (sequence) =>
        req(
          "POST",
          `/api/v1/issues/${key}/status-change`,
          { cookie: sessions.alice },
          { expected_sequence: sequence, status: "todo" }
        ),
    },
    {
      label: "POST /api/v2/issues/{key}/status-writes",
      send: (sequence) =>
        asDaemon("POST", `/api/v2/issues/${key}/status-writes`, {
          expected_sequence: sequence,
          status: "in_progress",
          write_id: crypto.randomUUID(),
        }),
    },
    {
      label: "PATCH /api/v2/issues/{key} (status)",
      send: (sequence) =>
        req(
          "PATCH",
          `/api/v2/issues/${key}`,
          { cookie: sessions.alice },
          { expected_sequence: sequence, status: "testing" }
        ),
    },
  ];
  for (const surface of surfaces) {
    const sequence = await lastSeq(key);
    const id = crypto.randomUUID();
    const write = await asDaemon("PUT", stepPath(id), {
      ...identity(5, "reviewer", "review"),
      agent: agentOf(key, "reviewer"),
      started_at: iso(),
    });
    const moved = await lastSeq(key);
    const answer = await surface.send(sequence);
    check(
      `${surface.label} at the sequence read before a step write answers 200`,
      write.status === 200 && answer.status === 200,
      `step ${write.status}; last_seq ${sequence} -> ${moved} after the step; fenced write ${answer.status} ${answer.status === 200 ? "" : answer.text.slice(0, 200)}`
    );
  }

  // The other quiet events light the dot as on main: a change of role holders moves last_seq.
  {
    const read = await lastSeq(key);
    await markRead(key, read);
    const holders = await req(
      "PUT",
      `/api/v1/issues/${key}/role-holders`,
      { bearer: options.agentToken },
      { actor: daemon(), holders: [{ role: "implementer", session: "ses_implementer" }] }
    );
    const now = await lastSeq(key);
    check(
      "a change of role holders lights alice's dot, as on main",
      holders.status < 300 && now > read,
      `${holders.status}; last_seq ${read} -> ${now}`
    );
  }

  // What the event store's writer reads: the ENVOY_NOTIFICATIONS stream.
  await streamCounts(key);
}
