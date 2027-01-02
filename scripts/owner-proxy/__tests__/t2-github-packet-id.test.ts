import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const repository = "example/managed";
const pull = `https://github.com/${repository}/pull/24`;
const revision = "a".repeat(40);
const base = "b".repeat(40);
const tree = "c".repeat(40);
const arrived = "2026-12-01T00:19:00.000Z";
const cutoff = "2026-12-01T00:18:59.999999Z";

test("a GitHub review packet with an id keeps GitHub guidance and fact fields", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-github-packet-"));
  try {
    const configPath = join(directory, "owner-proxy.yaml");
    const ledger = join(directory, "ledger.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture" },
        ledger,
        report_to: `file:${join(directory, "reports.jsonl")}`,
        model: "fixture-model",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "off",
        },
      })
    );
    const item = {
      kind: "code_owner_reviews",
      item: pull,
      id: pull,
      project: "WIRE",
      repository,
      revision,
      arrived,
    };
    const packetDir = join(directory, "packet");
    await mkdir(packetDir);
    await writeFile(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item,
        facts: { subject: "Review pull request 24", evidence: [] },
        withheld: [],
      })
    );
    const api = `repos/${repository}`;
    const query = new URLSearchParams({ sha: base, until: cutoff, per_page: "1" });
    const replies = {
      [api]: { full_name: repository, default_branch: "main" },
      [`${api}/pulls/24`]: {
        number: 24,
        head: { sha: revision },
        base: { ref: "release/stable", sha: base, repo: { full_name: repository } },
        state: "open",
        merged: false,
      },
      [`${api}/git/ref/heads/release/stable`]: {
        ref: "refs/heads/release/stable",
        object: { type: "commit", sha: base },
      },
      [`${api}/commits?${query}`]: [{ sha: base }],
      [`${api}/git/commits/${base}`]: {
        sha: base,
        tree: { sha: tree },
        committer: { date: cutoff },
      },
      [`${api}/git/trees/${tree}?recursive=1`]: { sha: tree, truncated: false, tree: [] },
    };
    const job = {
      configPath,
      ledger,
      checkout: directory,
      session: "github-packet-fixture",
      started: arrived,
      standalone: false,
      replayGuidance: { guidanceAt: cutoff },
      work: {
        kind: item.kind,
        item: pull,
        project: item.project,
        revision,
        arrived,
        mode: "shadow",
        entry_id: null,
        free_at: null,
        packetDir,
      },
    };
    const { calls, facts, request } = await runInPrivateJudgeWorker<{
      calls: string[];
      facts: Record<string, unknown>;
      request: { item: typeof item };
    }>(
      `import { join } from "node:path";
import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { prepareJudgeInputs } from ${JSON.stringify(new URL("judge-files.ts", modules).href)};
const { directory, job, replies } = workerData;
const calls = [];
Bun.spawn = ({ cmd }) => {
  const route = cmd[7];
  if (cmd.slice(0, 7).join(" ") !== "gh api --hostname github.com --method GET --include" ||
      cmd.length !== 8 || !Object.hasOwn(replies, route)) {
    throw new Error("Unexpected read " + JSON.stringify(cmd));
  }
  calls.push(route);
  return {
    exited: Promise.resolve(0),
    stdout: new Blob(["HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n" + JSON.stringify(replies[route])]).stream(),
    stderr: new Blob().stream(),
  };
};
await prepareJudgeInputs(directory, job, loadConfig(job.configPath), []);
parentPort.postMessage({
  calls,
  facts: await Bun.file(join(directory, "facts.json")).json(),
  request: await Bun.file(join(directory, "decision-request.json")).json(),
});`,
      privateJudgeEnvironment(directory),
      { directory, job, replies }
    );
    expect(calls).toEqual(Object.keys(replies));
    expect(request.item).toEqual(item);
    expect(facts).not.toHaveProperty("revision_arrived");
    expect(facts).not.toHaveProperty("request_seq");
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("a GitHub resume reads the native replacement packet when its saved packet is missing", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-github-resume-"));
  try {
    const ledger = join(directory, "ledger.md");
    const configPath = join(directory, "owner-proxy.yaml");
    const session = crypto.randomUUID();
    const jobDir = join(directory, "state", "legion", "owner-proxy", "judges", session);
    const packetDir = join(directory, "native-packet");
    const binding = { kind: "code_owner_reviews", item: pull, project: "WIRE", revision, arrived };
    const work = { ...binding, mode: "shadow", entry_id: null, free_at: null };
    const facts = {
      item: { ...binding, repository },
      facts: {
        subject: "Review pull request 24",
        evidence: [{ link: pull, text: "Native evidence" }],
      },
      withheld: [],
    };
    await Promise.all([mkdir(jobDir, { recursive: true }), mkdir(packetDir)]);
    await Promise.all([
      writeFile(
        configPath,
        JSON.stringify({
          owner: { email: "owner@example.test", github: "fixture" },
          ledger,
          report_to: `file:${join(directory, "reports.jsonl")}`,
          model: "fixture-model",
          github: { orgs: [repository.split("/")[0]] },
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "shadow",
            deployments: "off",
          },
        })
      ),
      writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
[ "$*" = 'api --path /api/v1/projects' ] || exit 77
printf '%s\\n' '${JSON.stringify([{ key: binding.project, default_repo: repository }])}'
`,
        { mode: 0o700 }
      ),
      writeFile(
        join(jobDir, "job.json"),
        JSON.stringify({
          work,
          session,
          ledger,
          configPath,
          checkout: directory,
          started: arrived,
          standalone: false,
        })
      ),
      writeFile(join(packetDir, "facts.json"), JSON.stringify(facts)),
      writeFile(
        join(packetDir, "argument.json"),
        JSON.stringify({ binding, argument: "", entries: [] })
      ),
      openLedger(ledger).append(
        newEntry({
          ...work,
          type: "judging",
          state: "judging",
          judge_session: session,
          session,
          actor: session,
          started: arrived,
          at: arrived,
        })
      ),
    ]);
    const cli = new URL("../owner-proxy.ts", modules).pathname;
    const child = Bun.spawn(
      [process.execPath, cli, "judge", "--config", configPath, "--work-json", "-"],
      {
        cwd: directory,
        env: privateJudgeEnvironment(directory),
        stdin: new Blob([JSON.stringify({ ...work, reason: "resume", packetDir })]),
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status, `${stdout}\n${stderr}`).toBe(0);
    expect(JSON.parse(stdout)).toMatchObject({ session });
    expect(await Bun.file(join(jobDir, "packet", "facts.json")).json()).toEqual(facts);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
