import { beforeAll, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { storedTextFor } from "./dispatch-fixtures";
import type { AnsweredWriteLine } from "./owner-cases-contracts";
import { repositoryParser, startRepositoryParser } from "./repository-parser";
import { planOf } from "./scored-run-fixtures";
import { PARSER_BUILD, rowWithLimit, SCRIPT_RUN } from "./test-limit";

// Every row stores a plan through the tests' parser: this hook opens its build, or waits for it,
// under one PARSER_BUILD allowance, and the file's load only starts it.
startRepositoryParser();
beforeAll(
  ...rowWithLimit(() => {
    repositoryParser();
  }, PARSER_BUILD)
);

const script = path.join(import.meta.dir, "acts-made.ts");
const fresh = temporaryDirectories("acts-made");

describe("acts-made.ts", () => {
  /** infra6215 of the tests' case list, an entry of four planned issues. */
  const issues = ["INFRA-6215", "INFRA-6612", "INFRA-6613", "INFRA-6614"];
  const plan = planOf("implementer reviewer", "On Claude.");
  /** An upload of a plan of ISSUE as the replay keeps one it stored: answered 201, its text. */
  const written = (issue: string): AnsweredWriteLine => ({
    at: "2026-11-27T21:20:00.000Z",
    method: "POST",
    path: `/api/v1/issues/${issue}/artifacts`,
    body: JSON.stringify({ name: "plan.md", content: plan }),
    answered: true,
    status: 201,
    storedText: storedTextFor({ artifact: `art-${issue}`, issue, name: "plan.md" }, plan),
  });
  /** The same upload as the replay keeps one it refused, which stored nothing. */
  const refused = (issue: string): AnsweredWriteLine => ({
    at: "2026-11-27T21:20:00.000Z",
    method: "POST",
    path: `/api/v1/issues/${issue}/artifacts`,
    body: JSON.stringify({ name: "plan.md", content: plan }),
    answered: false,
    status: 403,
    reason: "the planted refusal",
  });
  /** A register_plan line of ISSUE's plan in the daemon stand-in's log, answered STATUS: its
   * document a UUID, as register_plan's request holds one, ending in the issue's number. */
  const registered = (issue: string, status = 200) => ({
    at: "2026-11-27T21:21:00.000Z",
    path: "/legion/v1/plans/register",
    status,
    dispatchWrites: 4,
    body: {
      grantId: "grant",
      issue,
      artifactId: `00000000-0000-4000-8000-${issue.replace(/\D/g, "").padStart(12, "0")}`,
      version: 1,
    },
  });
  /** Each value of LINES, a line of JSON each, then TAIL, a line still being written. */
  const linesOf = (lines: readonly unknown[], tail = "") =>
    `${lines.map((line) => `${JSON.stringify(line)}\n`).join("")}${tail}`;
  /** `acts-made.ts` with ARGS: its exit, what it printed and its stderr. */
  const run = (args: string[]) => {
    const result = spawnWithin({ ...SCRIPT_RUN, part: `acts-made.ts ${args.join(" ")}` }, [
      process.execPath,
      script,
      ...args,
    ]);
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };
  /** `acts-made.ts` of the case KASE in a replay run directory whose write record holds WRITES,
   * with the daemon stand-in's log LOG where one is given: its exit, what it printed and its
   * stderr. */
  const look = (writes: string | undefined, log?: string, kase = "infra6215") => {
    const dir = fresh();
    if (writes !== undefined) writeFileSync(path.join(dir, "dispatch-writes.jsonl"), writes);
    const args = [dir, kase];
    if (log !== undefined) {
      writeFileSync(path.join(dir, "daemon.log"), log);
      args.push(path.join(dir, "daemon.log"));
    }
    return run(args);
  };
  /** look's exit and stderr. */
  const actsMade = (writes: string | undefined, log?: string, kase = "infra6215") => {
    const { code, stderr } = look(writes, log, kase);
    return { code, stderr };
  };
  const exit = (code: number) => ({ code, stderr: "" });

  // Catches: a planning part ended before each planned issue of the entry made its act: at one
  // plan of several, or at an upload the replay refused, which stored nothing; or never, where a
  // line of the record is still being written; or an error, a usage error among them, read as acts
  // not made yet. The control: in acts-made.ts, a failure of the check's own exiting 1, the code of
  // acts not made yet, in place of 2.
  test("acts-made.ts exits 0 only when each planned issue has made its act: 1 with one missing or refused, and 2 on an error", () => {
    const [last = ""] = issues.slice(-1);
    const three = issues.slice(0, 3).map(written);
    expect(actsMade(linesOf(issues.map(written)))).toEqual(exit(0));
    expect(actsMade(linesOf(three))).toEqual(exit(1));
    expect(actsMade(linesOf([...three, refused(last)]))).toEqual(exit(1));
    // A line the replay is still writing is read at the next look, not refused as no JSON.
    const partial = JSON.stringify(written(last)).slice(0, 40);
    expect(actsMade(linesOf(three, partial))).toEqual(exit(1));
    const errors = {
      "no write record": actsMade(undefined),
      "a case the list holds none of": actsMade(linesOf(issues.map(written)), undefined, "infra1"),
      "a line that is no write": actsMade(linesOf([{ planted: true }])),
      "no case named": run([fresh()]),
      "an argument too many": run([fresh(), "infra6215", "daemon.log", "more"]),
    };
    for (const [what, made] of Object.entries(errors))
      expect({ what, code: made.code, said: made.stderr.startsWith("acts-made.ts: ") }).toEqual({
        what,
        code: 2,
        said: true,
      });
  });

  // Catches: the planning part of a label that launches sub-owners ended at the owner's plan
  // writes, before the label's register_plan took the plans its sub-owners start from, or at a
  // register_plan the label refused.
  test("with the stand-in's log, the act is a 2xx register_plan of each planned issue, and a plan write with none is not", () => {
    const writes = linesOf(issues.map(written));
    expect(actsMade(writes, linesOf(issues.map((issue) => registered(issue))))).toEqual(exit(0));
    expect(actsMade(writes, linesOf(issues.slice(0, 3).map((issue) => registered(issue))))).toEqual(
      exit(1)
    );
    expect(
      actsMade(
        writes,
        linesOf([
          ...issues.slice(0, 3).map((issue) => registered(issue)),
          registered(issues[3] ?? "", 409),
        ])
      )
    ).toEqual(exit(1));
  });

  // Catches: a part's end put at the look rather than at the act, so a write or a register_plan
  // the owner made after its last act but before the look that saw it (up to a poll later) is
  // scored, or starts sub-owners, or not, by where the poll fell: the end is each planned issue's
  // first plan write, the latest of them, or with the stand-in's log each one's first 2xx
  // register_plan, the latest, and the write count recorded before that call answered.
  // Controls: replace `writes: end` or `writes: last.dispatchWrites` with
  // `writes: records.length`, or replace `registrations: last.line` with the log's line count.
  test("acts-made.ts prints where the planning part ends: at the last act, not at the look, its acts made or not", () => {
    const [first = "", second = ""] = issues;
    const all = issues.map((issue) => written(issue));
    const partial = JSON.stringify(written(first)).slice(0, 40);
    const printed = (writes: string, log?: string) => {
      const { code, stdout } = look(writes, log);
      return { code, stdout };
    };
    const end = (code: number, writes: number, registrations?: number) => ({
      code,
      stdout: `${JSON.stringify({ writes, registrations })}\n`,
    });
    expect(printed(linesOf(all))).toEqual(end(0, 4));
    // A revision of the first plan after the last act is past the part's end.
    expect(printed(linesOf([...all, written(first)]))).toEqual(end(0, 4));
    // The part ends at the latest first plan write: the second plan's revision before the last
    // issue's first plan is the part's, the first plan's after it is not.
    const [, , third, fourth] = all;
    expect(
      printed(linesOf([all[0], all[1], written(second), third, fourth, written(first)]))
    ).toEqual(end(0, 5));
    // Acts not made: the records as they stand, a line still being written left out.
    expect(printed(linesOf(all.slice(0, 3), partial))).toEqual(end(1, 3));

    const registrations = issues.map((issue) => registered(issue));
    const reregistered = registered(first);
    // Equal timestamps cannot establish order across the two processes.
    const sameInstant = registered(first).at;
    expect(
      printed(
        linesOf([...all, { ...written(first), at: sameInstant }]),
        linesOf([
          { at: "2026-11-27T21:19:00.000Z", path: "/legion/v1/claims/ready", status: 204 },
          ...registrations,
          { ...reregistered, body: { ...reregistered.body, version: 2 }, dispatchWrites: 5 },
        ])
      )
    ).toEqual(end(0, 4, 5));
    expect(printed(linesOf(all.slice(0, 2)), linesOf([registered(first)]))).toEqual(end(1, 2, 1));
    const { dispatchWrites: _, ...unknown } = registered(issues.at(-1) ?? "");
    expect(look(linesOf(all), linesOf([...registrations.slice(0, -1), unknown])).code).toBe(2);
  });

  // Catches: a fault line of the replay's stand-in parsed as a write, so the check fails (exit 2)
  // and rpc_part fails the run naming its own check, not the stand-in's fault the replay stops the
  // run at; or a plan write's line counted among the writes alone, so a fault before it moves the
  // part's end. The controls: in actsMade, `DispatchWritesLine.parse` replaced by
  // `AnsweredWriteLine.parse`, the parse before it (exits 2); and `kept[first.line - 1]?.line ?? 0`
  // replaced by `first.line` (prints 4).
  test("acts-made.ts reads a stand-in's fault line as no write, and counts it among the lines of the write record", () => {
    const fault = {
      at: "2026-11-27T21:20:00.000Z",
      method: "POST",
      path: "/api/v1/issues/INFRA-6215/comments",
      fault: "the planted fault",
    };
    const [first, ...rest] = issues.map((issue) => written(issue));
    expect(look(linesOf([first, fault, ...rest]))).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ writes: 5 })}\n`,
      stderr: "",
    });
    expect(look(linesOf([first, fault]))).toEqual({
      code: 1,
      stdout: `${JSON.stringify({ writes: 2 })}\n`,
      stderr: "",
    });
  });
});
