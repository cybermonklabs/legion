import { afterEach, expect, test } from "bun:test";
import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";

const exporter = join(import.meta.dir, "delivery-record.ts");
const scratch = temporaryDirectories("delivery-record");
const servers: Server<undefined>[] = [];
const children: ChildProcess[] = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
  for (const child of children.splice(0)) child.kill("SIGKILL");
});

const PERSON = "ada@example.com";
const MAIN = "ACME-1";
const CHILD = "ACME-2";
const OTHER = "ACME-9";

type Event = {
  id: number;
  seq: number;
  type: string;
  issue_key: string;
  created_at: string;
  payload: object;
};

function eventsOf(key: string, first: number, count: number): Event[] {
  return Array.from({ length: count }, (_, at) => ({
    id: first + at,
    seq: at + 1,
    type: at === 0 ? "issue.created" : "issue.updated",
    issue_key: key,
    created_at: `2027-01-02T07:00:${String(at % 60).padStart(2, "0")}Z`,
    payload: { key },
  }));
}

function stubDispatch(commit: string) {
  const events: Record<string, Event[]> = {
    [MAIN]: eventsOf(MAIN, 100, 450),
    [CHILD]: eventsOf(CHILD, 1000, 3),
  };
  const log = [...(events[MAIN] ?? []), ...(events[CHILD] ?? []), ...eventsOf(OTHER, 2000, 2)].sort(
    (a, b) => a.id - b.id
  );
  const reads: string[] = [];
  const workflow = (key: string) => ({
    status: "in_progress",
    attempts: [
      {
        id: `${key}-a1`,
        task_key: `${key}/plan-md#build@1`,
        launches: [{ number: 1, session: `ses-${key}`, ended_at: null }],
        report: key === MAIN ? { commit } : null,
      },
    ],
    pull_requests: [],
  });
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      reads.push(`${url.pathname}${url.search}`);
      if (request.headers.get("X-Dispatch-User") !== PERSON)
        return Response.json({ code: "NO_IDENTITY" }, { status: 401 });
      const issue = url.pathname.match(/^\/api\/v2\/issues\/([A-Z]+-[0-9]+)(\/workflow)?$/);
      if (issue?.[1] && events[issue[1]]) {
        return Response.json(
          issue[2] ? workflow(issue[1]) : { key: issue[1], project: "ACME", status: "in_progress" }
        );
      }
      const issueEvents = url.pathname.match(/^\/api\/v1\/issues\/([A-Z]+-[0-9]+)\/events$/);
      if (issueEvents?.[1]) {
        const after = Number(url.searchParams.get("after"));
        const limit = Number(url.searchParams.get("limit"));
        return Response.json(
          (events[issueEvents[1]] ?? []).filter((e) => e.seq > after).slice(0, limit)
        );
      }
      if (url.pathname === "/api/v2/events") {
        const after = Number(url.searchParams.get("after"));
        const limit = Number(url.searchParams.get("limit"));
        return Response.json({ items: log.filter((e) => e.id > after).slice(0, limit) });
      }
      if (url.pathname === "/api/v2/agents/states") {
        return Response.json({
          items: url.searchParams
            .getAll("id")
            .map((id) => ({ session_id: id, state: id === `ses-${MAIN}` ? "live" : "gone" })),
        });
      }
      return Response.json({ code: "NOT_FOUND" }, { status: 404 });
    },
  });
  servers.push(server);
  return { url: `http://${server.hostname}:${server.port}/`, reads };
}

async function run(...args: string[]): Promise<{ status: number; stderr: string }> {
  const child = Bun.spawn([process.execPath, exporter, ...args], {
    env: { PATH: runningBunFirst(), HOME: process.env.HOME ?? "/tmp" },
    stdout: "ignore",
    stderr: "pipe",
  });
  const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  return { status, stderr };
}

function gitRepository(dir: string): { commit: string; parent: string } {
  const git = (...args: string[]) => {
    const answer = spawnSync("git", ["-C", dir, ...args], {
      encoding: "utf8",
      env: {
        PATH: process.env.PATH ?? "",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
      },
    });
    expect(answer.status).toBe(0);
    return `${answer.stdout}`.trim();
  };
  git("init", "-q", "-b", "main");
  git("config", "user.email", "rig@example.com");
  git("config", "user.name", "rig");
  writeFileSync(join(dir, "a.go"), "package a\n");
  git("add", "a.go");
  git("commit", "-q", "-m", "first");
  const parent = git("rev-parse", "HEAD");
  writeFileSync(join(dir, "a_test.go"), "package a\n");
  git("add", "a_test.go");
  git("commit", "-q", "-m", "second");
  return { commit: git("rev-parse", "HEAD"), parent };
}

test("the record holds every page of each issue, the log of its issues alone, each move's snapshot and the marked processes", async () => {
  const dir = scratch();
  const repo = scratch();
  const { commit, parent } = gitRepository(repo);
  const dispatch = stubDispatch(commit);
  const headers = join(dir, "headers");
  writeFileSync(headers, `X-Dispatch-User: ${PERSON}\n`);
  const mark = join(dir, "run");
  const pane = spawn("bash", ["-c", "sleep 30; :", "pane", "--session-id", "ses-pane"], {
    env: {
      PATH: process.env.PATH ?? "",
      LEGION_E2E_RUN: mark,
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: MAIN,
    },
    stdio: "ignore",
  });
  children.push(pane);
  const omp = join(dir, "omp");
  writeFileSync(omp, "#!/bin/sh\necho omp/1.2.3-rig\n", { mode: 0o755 });
  const ompPane = spawn("bash", ["-c", 'exec -a "$0" sleep 30', omp], {
    env: { PATH: process.env.PATH ?? "", LEGION_E2E_RUN: mark, DISPATCH_SESSION_ID: "ses-omp" },
    stdio: "ignore",
  });
  children.push(ompPane);
  const unmarked = spawn("bash", ["-c", "sleep 30; :"], {
    env: { PATH: process.env.PATH ?? "", LEGION_E2E_RUN: `${mark}-other`, LEGION_ROLE: "tester" },
    stdio: "ignore",
  });
  children.push(unmarked);
  const state = join(dir, "state");
  expect(
    (
      await run(
        "init",
        "--state",
        state,
        "--dispatch",
        dispatch.url,
        "--header-file",
        headers,
        "--scenario",
        "local-cases",
        "--main",
        "main",
        "--person",
        PERSON,
        "--run-mark",
        mark,
        "--git",
        repo,
        "--omp",
        omp,
        "--suffix",
        "w1"
      )
    ).stderr
  ).toBe("");
  expect((await run("issue", "--state", state, "--name", "main", "--key", MAIN)).status).toBe(0);
  const moved = await run(
    "move",
    "--state",
    state,
    "--move",
    JSON.stringify({ name: "hold", status: 200, request: { to: "dispatch" } })
  );
  expect(moved.stderr).toBe("");
  expect((await run("issue", "--state", state, "--name", "child", "--key", CHILD)).status).toBe(0);
  expect(
    (
      await run(
        "move",
        "--state",
        state,
        "--move",
        JSON.stringify({ name: "approve", person: "approve", issue: "child" })
      )
    ).status
  ).toBe(0);
  const out = join(dir, "record.json");
  const recorded = await run("record", "--state", state, "--out", out);
  expect(recorded.stderr).toBe("");
  expect(recorded.status).toBe(0);
  const record = JSON.parse(readFileSync(out, "utf8"));

  expect(Object.keys(record.issues).sort()).toEqual(["child", "main"]);
  expect(record.issues.main.events.map((e: Event) => e.seq)).toEqual(
    Array.from({ length: 450 }, (_, at) => at + 1)
  );
  expect(record.events).toEqual(record.issues.main.events);
  expect(record.workflow).toEqual(record.issues.main.workflow);
  expect(record.issues.child.project).toBe("ACME");
  expect(new Set(record.log.map((e: Event) => e.issue_key))).toEqual(new Set([MAIN, CHILD]));
  expect(record.log).toHaveLength(453);
  expect(record.moves.map((m: { name: string; move: number }) => [m.name, m.move])).toEqual([
    ["hold", 0],
    ["approve", 1],
  ]);
  expect(Object.keys(record.moves[0].workflows)).toEqual(["main"]);
  expect(Object.keys(record.moves[1].workflows).sort()).toEqual(["child", "main"]);
  expect(record.moves[1].live).toEqual([`ses-${MAIN}`]);
  expect(record.origin).toBe(new URL(dispatch.url).origin);
  expect(record.expect).toEqual({ person: PERSON, origin: record.origin });
  expect(typeof record.pods.error).toBe("string");
  expect(typeof record.daemon.error).toBe("string");
  expect(typeof record.store.error).toBe("string");
  expect(record.suffix).toBe("w1");
  expect(record.git.commits[commit]).toMatchObject({
    issue: MAIN,
    parents: [parent],
    changed: [{ status: "A", path: "a_test.go" }],
  });
  expect(record.release.selected.omp).toBe("1.2.3-rig");
  expect(record.processes.map((p: { at: string }) => p.at)).toEqual(["hold", "approve", "end"]);
  for (const read of record.processes) {
    expect(read.items.map((item: { pid: number }) => item.pid)).not.toContain(unmarked.pid);
    expect(
      read.items.every(
        (item: { issue: string; args: string }) => item.issue === MAIN || item.args.startsWith(omp)
      )
    ).toBe(true);
    expect(read.items).toContainEqual(
      expect.objectContaining({
        pid: pane.pid,
        role: "implementer",
        issue: MAIN,
        session: "ses-pane",
        omp_version: null,
      })
    );
    expect(read.items).toContainEqual(
      expect.objectContaining({
        pid: ompPane.pid,
        role: "",
        issue: "",
        session: "ses-omp",
        omp_version: "1.2.3-rig",
      })
    );
    for (const item of read.items) expect(item.start).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/);
  }
}, 60_000);

test("a move of a name already kept, and a record whose main issue was never named, are refused", async () => {
  const dir = scratch();
  const headers = join(dir, "headers");
  writeFileSync(headers, `X-Dispatch-User: ${PERSON}\n`);
  const state = join(dir, "state");
  const dispatch = stubDispatch("0".repeat(40));
  expect(
    (
      await run(
        "init",
        "--state",
        state,
        "--dispatch",
        dispatch.url,
        "--header-file",
        headers,
        "--scenario",
        "local-cases",
        "--main",
        "main",
        "--person",
        PERSON
      )
    ).status
  ).toBe(0);
  const refused = await run("record", "--state", state, "--out", join(dir, "record.json"));
  expect(refused.status).toBe(2);
  expect(refused.stderr).toContain("the main issue main was never named");
  expect((await run("issue", "--state", state, "--name", "main", "--key", MAIN)).status).toBe(0);
  expect((await run("move", "--state", state, "--move", '{"name":"hold"}')).status).toBe(0);
  const again = await run("move", "--state", state, "--move", '{"name":"hold"}');
  expect(again.status).toBe(2);
  expect(again.stderr).toContain("a move named hold is already kept");
  expect((await run("move", "--state", state, "--move", '{"name":"Hold"}')).status).toBe(2);
}, 60_000);
