import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const packetModule = new URL(
  "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/packets.ts",
  import.meta.url
).pathname;
const reportIssue = "dispatch://FIXTURE-9";
const reportPath = "/api/v1/issues/FIXTURE-9/comments";
const item = "https://github.com/example/service/pull/23";
const stateSession = "00000000-0000-0000-0000-000000000001";
const head = "a".repeat(40);
const base = "b".repeat(40);
const started = "2026-12-31T00:10:00.000Z";

const sink = `
import { appendFileSync, readFileSync } from "node:fs";
const [command, ...args] = Bun.argv.slice(2);
const option = (name) => args[args.indexOf(name) + 1];
const filePath = process.env.PACKET_EPISODE_CALLS;
const path = ${JSON.stringify(reportPath)};
const typed = command === "api" && option("--path") === path;
const method = typed && args.includes("--method") ? option("--method") : typed ? "GET" : "POST";
if (!typed && !(command === "comment" && option("--ref") === ${JSON.stringify(reportIssue)}))
  throw Error("Unexpected isolated Dispatch command: " + [command, ...args].join(" "));
if (method === "GET") {
  console.log("[]");
} else {
  const key = typed ? option("--idempotency-key") : null;
  if (typed && (!key || !args.includes("--keyed-outcome"))) throw Error("Report has no keyed outcome");
  const stdin = await Bun.stdin.text();
  const body = typed ? JSON.parse(stdin).body : stdin;
  const prior = readFileSync(filePath, "utf8").trim().split("\\n").filter(Boolean).map(JSON.parse);
  const replay = key && prior.find((row) => row.key === key);
  if (replay && replay.body !== body) throw Error("The notice changed body under its existing key");
  const id = replay?.id ?? "receipt-" + (prior.length + 1);
  appendFileSync(filePath, JSON.stringify({ key, body, id, replay: !!replay }) + "\\n");
  if (!prior.length) {
    console.error("Created before the receipt was lost");
    process.exitCode = 1;
  } else {
    const receipt = { id, body };
    console.log(JSON.stringify(typed ? { status: replay ? "replayed" : "created", receipt } : receipt));
  }
}
`;

const packet = `
import { join } from "node:path";
import { rm } from "node:fs/promises";
import { prepareReviewPackets } from ${JSON.stringify(packetModule)};
const root = process.env.PACKET_EPISODE_DIR;
const phase = Number(process.env.PACKET_EPISODE_PHASE);
const clock = Date.parse(${JSON.stringify(started)}) + phase * 300_000;
const WallClock = Date;
globalThis.Date = class extends WallClock {
  constructor(value = clock) { super(value); }
  static now() { return clock; }
};
const item = ${JSON.stringify(item)};
const head = ${JSON.stringify(head)};
const base = ${JSON.stringify(base)};
const work = { kind: "code_owner_reviews", item, entry_id: "fixture", reason: "new", revision: head,
  arrived: ${JSON.stringify(started)}, free_at: null, project: "FIXTURE", mode: "shadow" };
const config = { path: join(root, "config.json"), ledger: join(root, "ledger.md"),
  owner: { github: "owner", email: "owner@example.test" }, github: { orgs: ["example"], teams: [] },
  report_to: ${JSON.stringify(reportIssue)} };
let bindings = 0;
const read = async (_config, _repo, path) => {
  const route = new URL(path, "https://api.github.com").pathname;
  if (route === "/repos/example/service/pulls/23") {
    if (++bindings === 2 && phase !== 4) return new Response(null, { status: 503 });
    return Response.json({ number: 23, html_url: item, state: "open", head: { sha: head }, base: { sha: base },
      user: { login: "writer" }, changed_files: 0, additions: 0, deletions: 0 });
  }
  if (route === "/repos/example/service/compare/" + base + "..." + head)
    return Response.json({ base_commit: { sha: base }, files: [] });
  if (route.startsWith("/repos/example/service/contents/")) return new Response(null, { status: 404 });
  if (["/repos/example/service/issues/23/comments", "/repos/example/service/pulls/23/reviews", "/repos/example/service/pulls/23/comments"].includes(route))
    return Response.json([]);
  throw Error("Unexpected GitHub fixture request " + path);
};
try {
  const dir = await prepareReviewPackets(work, config, { read });
  await rm(dir, { recursive: true });
  if (phase !== 4) throw Error("A failed final binding returned a packet");
} catch (error) {
  if (phase === 4 || !String(error).includes("HTTP 503")) throw error;
}
`;

interface Create {
  key: string;
  body: string;
  id: string;
  replay: boolean;
}

test("a failed packet read retries its original notice until receipt and reports a later episode", async () => {
  const directory = mkdtempSync(join(tmpdir(), "owner-proxy-packet-episodes-"));
  const requests = join(directory, "posted.jsonl");
  const countPosts = () => readFileSync(requests, "utf8").trim().split("\n").filter(Boolean).length;
  try {
    writeFileSync(requests, "");
    writeFileSync(join(directory, "sink.ts"), sink);
    writeFileSync(join(directory, "packet.ts"), packet);
    writeFileSync(
      join(directory, "dispatch"),
      '#!/bin/sh\nexec "$PACKET_EPISODE_BUN" "$PACKET_EPISODE_DIR/sink.ts" "$@"\n',
      { mode: 0o700 }
    );
    const env = {
      ...process.env,
      ...attestDispatchFixture(directory, "http://127.0.0.1:32685"),
      PATH: `${directory}:${process.env.PATH}`,
      XDG_STATE_HOME: join(directory, "state"),
      OMP_SESSION_ID: stateSession,
      PACKET_EPISODE_DIR: directory,
      PACKET_EPISODE_CALLS: requests,
      PACKET_EPISODE_BUN: process.execPath,
    };
    for (const [phase, count] of [
      [1, 1],
      [2, 2],
      [3, 2],
      [4, 2],
      [5, 3],
    ]) {
      const result = Bun.spawnSync([process.execPath, join(directory, "packet.ts")], {
        env: { ...env, PACKET_EPISODE_PHASE: String(phase) },
        timeout: 30_000,
      });
      expect(result.exitCode, result.stderr.toString()).toBe(0);
      expect(countPosts(), `POST count after packet attempt ${phase}`).toBe(count);
    }
    const posts: Create[] = readFileSync(requests, "utf8")
      .trim()
      .split("\n")
      .map((row) => JSON.parse(row));
    expect(posts[0].key).toEqual(expect.any(String));
    expect(posts[1]).toMatchObject({
      key: posts[0].key,
      body: posts[0].body,
      id: posts[0].id,
      replay: true,
    });
    expect(posts[2].key).not.toBe(posts[0].key);
    expect(posts[2].id).not.toBe(posts[0].id);
    const reports = (await openLedger(join(directory, "ledger.md")).readDays()).filter(
      (row) => row.type === "report"
    );
    expect(reports.map((row) => row.owner_receipt).filter(Boolean)).toEqual([
      posts[0].id,
      posts[2].id,
    ]);
  } finally {
    rmSync(directory, { recursive: true });
  }
});
