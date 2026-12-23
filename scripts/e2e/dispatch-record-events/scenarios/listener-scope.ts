// run.sh's scope mode: the writes, and the judgement of what the listener's sessions received.
// Two projects, PA and PB, each with one issue and a plan and a step write on it, written while
// scope.ts beside acc.ts holds two sessions at a real cmd/listener: s1 holds PA alone, s2 both.
import { readFileSync } from "node:fs";

import { iso } from "../driver/clock";
import { type Json, must, req, signIn } from "../driver/http";
import { options } from "../driver/options";
import { logAfter, logHead } from "../driver/reads";
import { recordTypes } from "../driver/records";
import { check } from "../driver/report";
import { loadState, saveState, sessions } from "../driver/state";
import { identity } from "../driver/writes";

export async function scopeWrite(): Promise<void> {
  sessions.alice = await signIn("alice");
  const projects = options.scopeProjects.split(",");
  const state = loadState();
  state.records = {};
  for (const key of projects) {
    const answer = await req(
      "POST",
      "/api/v1/projects",
      { cookie: sessions.alice },
      { key, name: `Scope ${key}` }
    );
    if (answer.status >= 300 && answer.status !== 409)
      throw new Error(`create project ${key}: ${answer.status}`);
    const issue = String(
      (
        await must(
          "POST",
          "/api/v1/issues",
          { cookie: sessions.alice },
          { project: key, spec: "Scoped.\n", title: `Records of ${key}` }
        )
      ).key
    );
    const actor = { id: `legion-daemon:${key}`, kind: "session" };
    const cursor = await logHead();
    const plan = await req(
      "PUT",
      `/api/v1/issues/${issue}/plans/${crypto.randomUUID()}`,
      { bearer: options.agentToken },
      {
        actor,
        generation: 1,
        source: "default",
        tasks: [{ id: "default", needs: [], steps: ["implementer"] }],
      }
    );
    const step = await req(
      "PUT",
      `/api/v1/issues/${issue}/steps/${crypto.randomUUID()}`,
      { bearer: options.agentToken },
      { ...identity(1, "implementer", "implementation"), actor, agent: "a", started_at: iso() }
    );
    const rows = (await logAfter(cursor))
      .filter((event) => recordTypes.includes(event.type))
      .map((event) => event.id);
    check(
      `${issue}: the plan and step writes land and append two records`,
      plan.status === 200 && step.status === 200 && rows.length === 2,
      { plan: plan.status, rows, step: step.status }
    );
    state.records[key] = { ids: rows, issue };
  }
  saveState(state);
}

// scopeJudge reads scope.ts's lines (--scope-out): each session's registration, every frame it
// received and the run's end. s1, which holds PA alone, keeps the topic of PA's records, is refused
// PB's and the family's wildcard, and receives exactly PA's records; s2, which holds both, receives
// every record of both. scope.ts's own probe through the edge makes a count of zero a real count.
export async function scopeJudge(): Promise<void> {
  const state = loadState();
  const lines = readFileSync(options.scopeOut, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Json);
  const end = lines.find((line) => line.kind === "end");
  check(
    "scope.ts saw both sessions' probes through the edge (verdict complete)",
    end?.verdict === "complete",
    end ?? "no end line"
  );
  const probes = lines.filter(
    (line) => line.kind === "frame" && typeof line.probe_for === "string"
  );
  check(
    "both sessions receive their own probe and neither receives the other's",
    probes.some((line) => line.probe_for === "s1") &&
      probes.some((line) => line.probe_for === "s2") &&
      probes.every((line) => line.session === line.probe_for),
    probes.map(({ session, probe_for }) => ({ session, probe_for }))
  );
  const registration = (session: string) =>
    lines
      .filter(
        (line) => line.kind === "registration" && line.session === session && line.status === 200
      )
      .pop();
  const s1 = registration("s1");
  const refusedS1 = lines
    .filter((line) => line.kind === "registration" && line.session === "s1")
    .flatMap((line) => line.refused ?? []);
  check(
    "s1 (PA alone) keeps notifications.dispatch.record.PA.> and is refused record.PB.> and record.>",
    (s1?.kept ?? []).includes("notifications.dispatch.record.PA.>") &&
      !(s1?.kept ?? []).includes("notifications.dispatch.record.PB.>") &&
      refusedS1.includes("notifications.dispatch.record.PB.>") &&
      refusedS1.includes("notifications.dispatch.record.>"),
    { kept: s1?.kept, refused: refusedS1 }
  );
  const s2 = registration("s2");
  const refusedS2 = lines
    .filter((line) => line.kind === "registration" && line.session === "s2")
    .flatMap((line) => line.refused ?? []);
  check(
    "s2 (PA and PB) keeps both project topics and is refused record.>",
    (s2?.kept ?? []).includes("notifications.dispatch.record.PA.>") &&
      (s2?.kept ?? []).includes("notifications.dispatch.record.PB.>") &&
      !(s2?.kept ?? []).includes("notifications.dispatch.record.>") &&
      refusedS2.includes("notifications.dispatch.record.>"),
    { kept: s2?.kept, refused: refusedS2 }
  );
  const records = (session: string) =>
    lines
      .filter(
        (line) =>
          line.kind === "frame" && line.session === session && recordTypes.includes(line.event_type)
      )
      .map((line) => Number(line.envelope?.source_event_id));
  const want = (key: string): number[] => (state.records?.[key]?.ids ?? []).map(Number);
  const sorted = (ids: number[]) => [...ids].sort((left, right) => left - right);
  check(
    "s1 receives PA-1's two records and nothing of PB-1's",
    want("PA").length === 2 && Bun.deepEquals(sorted(records("s1")), sorted(want("PA"))),
    { got: records("s1"), pa: want("PA"), pb: want("PB") }
  );
  check(
    "s2 (PA and PB) receives the records of both",
    want("PB").length === 2 &&
      Bun.deepEquals(sorted(records("s2")), sorted([...want("PA"), ...want("PB")])),
    { got: records("s2"), pa: want("PA"), pb: want("PB") }
  );
}
