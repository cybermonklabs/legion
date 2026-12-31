import assert from "node:assert/strict";
import { appendFileSync, existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { readObject } from "./codex-recovery-io.ts";

const ISSUE = "TEST-1";
const REPO = "example/recovery-staging-sandbox";
const TITLE = "[staging-run codex-recovery-integration 00000000-0000-4000-8000-000000000001]";
const BRANCH = "legion/TEST-1";
const ISSUE_PATH = `/api/v1/issues/${ISSUE}`;
const REPO_PATH = `repos/${REPO}`;
const PULL_PATH = `${REPO_PATH}/pulls/7`;
const SUFFIX = `heads/${encodeURIComponent(BRANCH)}`;

const work = process.env.CODEX_INTEGRATION_WORK;
const scenario = process.env.CODEX_INTEGRATION_SCENARIO;
assert(typeof work === "string" && work.startsWith("/") && ["fast", "dense", "expires", "expires-authorized", "expires-receipt", "fault-failure", "controller-unsupported"].includes(scenario ?? ""));
const trace = join(work, "calls.jsonl");
const stoppedFile = join(work, "stopped");
const pullClosed = join(work, "pull-closed");
const branchDeleted = join(work, "branch-deleted");

function note(value: object): void {
  appendFileSync(trace, `${JSON.stringify(value)}\n`, { mode: 0o600 });
}

function issue(stopped: boolean) {
  return { key: ISSUE, title: TITLE, project: "TEST", repo: REPO, status: stopped ? "backlog" : "todo", last_seq: stopped ? 202 : 201, labels: ["legion"] };
}

function event(seq: number) {
  if (seq === 1) return { seq, issue_key: ISSUE, type: "issue.created", payload: { status: "triage", title: TITLE, repo: REPO, project: "TEST" } };
  if (seq === 2 || seq === 202) return { seq, issue_key: ISSUE, type: "issue.updated", payload: { status: seq === 2 ? "todo" : "backlog", changed: ["status"] } };
  return { seq, issue_key: ISSUE, type: "comment.created", payload: {} };
}

async function dispatch(args: string[]): Promise<void> {
  assert.equal(process.env.DISPATCH_URL, "https://dispatch.staging.example.invalid");
  assert.equal(process.env.AGENT_SECRETS_URL, "https://broker.staging.example.invalid");
  assert.equal(process.env.STAGING_RUN_SCRATCH_TOKEN, undefined);
  if (args.length === 1 && args[0] === "--staging-observe-issue-update-v1") {
    console.log(args[0]);
    return;
  }
  assert.deepEqual(args.slice(0, 2), ["api", "--path"]);
  assert.equal(args.length, 3);
  const stopped = existsSync(stoppedFile);
  if (args[2] === ISSUE_PATH) {
    console.log(JSON.stringify(issue(stopped)));
    return;
  }
  if (args[2] === `${ISSUE_PATH}/steps`) {
    console.log(JSON.stringify({ issue: ISSUE, tasks: [] }));
    return;
  }
  const url = new URL(args[2], "https://dispatch.staging.example.invalid");
  const after = Number(url.searchParams.get("after"));
  assert.equal(args[2], `${ISSUE_PATH}/events?after=${after}&limit=200`);
  assert(after === 0 || after === 200);
  note({ action: "page-start", after, stopped });
  const start = performance.now();
  const delay = stopped ? 0 : scenario === "dense" ? 16_000 : scenario === "expires" && after === 200 ? 8_000 : 0;
  if (delay) await Bun.sleep(delay);
  const count = Math.min(200, issue(stopped).last_seq - after);
  const page = Array.from({ length: count }, (_, index) => event(after + index + 1));
  note({ action: "page-complete", after, stopped, count, elapsedMs: performance.now() - start });
  console.log(JSON.stringify(page));
}

function stop(args: string[]): void {
  note({ action: "stop", args });
  assert.deepEqual(args, ["--issue", ISSUE, "--expected-sequence", "201"]);
  assert(work);
  assert.deepEqual(readObject(join(work, "stop-request.json")), { issue: ISSUE, sequence: 201, kind: "admitted" });
  writeFileSync(stoppedFile, "backlog\n", { flag: "wx", mode: 0o600 });
}

function verifyRefAuthorization(): void {
  assert(work);
  assert.deepEqual(readObject(join(work, "cleanup-stop-authorized-0.json")), issue(true));
}

async function github(args: string[]): Promise<void> {
  assert.deepEqual(args.slice(0, 4), ["api", "--hostname", "github.com", "--method"]);
  const [method, path] = args.slice(4);
  const pull = { number: 7, state: existsSync(pullClosed) ? "closed" : "open", head: { ref: BRANCH, repo: { full_name: REPO } }, base: { repo: { full_name: REPO } } };
  if (method === "GET" && path === `${REPO_PATH}/git/matching-refs/${SUFFIX}`) {
    console.log(JSON.stringify(scenario === "expires-receipt" ? [] : [{ ref: `refs/heads/${BRANCH}` }]));
  } else if (method === "GET" && path === `${REPO_PATH}/pulls?head=${encodeURIComponent(`example:${BRANCH}`)}&state=all&per_page=100`) {
    console.log(JSON.stringify([pull]));
  } else if (method === "GET" && path === PULL_PATH) {
    console.log(JSON.stringify(pull));
  } else if (method === "GET" && path === REPO_PATH) {
    console.log(JSON.stringify({ default_branch: "main" }));
  } else if (method === "GET" && path === `${REPO_PATH}/git/ref/${SUFFIX}`) {
    console.log(JSON.stringify({ ref: `refs/heads/${BRANCH}` }));
  } else if (method === "PATCH" && path === PULL_PATH) {
    const body: unknown = await Bun.stdin.json();
    note({ action: "close-pull", number: 7, body });
    assert.deepEqual(args.slice(6), ["--input", "-"]);
    assert.deepEqual(body, { state: "closed" });
    verifyRefAuthorization();
    writeFileSync(pullClosed, "closed\n", { flag: "wx", mode: 0o600 });
    console.log(JSON.stringify({ ...pull, state: "closed" }));
  } else if (method === "DELETE" && path === `${REPO_PATH}/git/refs/${SUFFIX}`) {
    note({ action: "delete-ref", branch: BRANCH });
    verifyRefAuthorization();
    assert(existsSync(pullClosed));
    writeFileSync(branchDeleted, "deleted\n", { flag: "wx", mode: 0o600 });
  } else {
    throw new Error(`unexpected GitHub fixture command ${method} ${path}`);
  }
}

const [program, ...args] = process.argv.slice(2);
note({ action: "tool", program, command: args[0] });
if (program === "dispatch") await dispatch(args);
else if (program === "stop") stop(args);
else if (program === "gh") await github(args);
else if (program === "authorized") {
  assert.equal(scenario, "expires-authorized");
  assert.deepEqual(args, []);
  await Bun.sleep(8_000);
} else if (program === "fault") {
  assert.deepEqual(args, ["preflight", "agent", "example-release"]);
  if (scenario === "fault-failure") {
    console.log("synthetic fault preflight stdout secret");
    console.error("synthetic fault preflight stderr secret");
    process.exitCode = 9;
  } else {
    console.log(JSON.stringify({ protocol: "codex-recovery-v2", release: "example-release", case: "agent" }));
  }
} else if (program === "controller") {
  assert.equal(scenario, "controller-unsupported");
  assert.deepEqual(args, ["--preflight", "--release", "example-release", "--case", "agent"]);
  console.log(JSON.stringify({ protocol: "unavailable", release: "example-release", case: "agent",
    diagnostic: "synthetic controller preflight stdout secret" }));
  console.error("synthetic controller preflight stderr secret");
} else throw new Error(`unexpected fixture program ${program}`);
