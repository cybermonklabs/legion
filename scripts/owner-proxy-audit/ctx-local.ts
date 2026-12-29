import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { flag } from "../../skills/owner-proxy/scripts/kinds/graph-items/args.ts";
import { captureCommand } from "../../skills/owner-proxy/scripts/lib/commands.ts";

const CALLER = "Owner Proxy Test <proxy-test@example.org>";
const GIT_MS = 120_000;
const HEALTH_TRIES = 120;
const HEALTH_WAIT_MS = 250;

const USAGE = "usage: ctx-local.ts (--fixture | --copy <owner/repo>) --ctx <path to ctx>";

function schema(type: string, statuses: string[]): string {
  return [
    `type: ${type}`,
    "fields:",
    "  title: { type: string, required: true }",
    `  status: { type: string, required: true, one_of: [${statuses.join(", ")}] }`,
    "  owner: { type: string }",
    "  waiting_on: { type: array, items: { type: string } }",
    "  tracked_by: { type: array, items: { type: string, format: uri } }",
    "  quotes: { type: array, items: { type: object } }",
    "",
  ].join("\n");
}

function record(type: string, title: string, status: string, body: string): string {
  return [
    "---",
    `type: ${type}`,
    `title: ${JSON.stringify(title)}`,
    `status: ${status}`,
    "owner: Ada Lovelace",
    "waiting_on:",
    "  - Ada Lovelace",
    "tracked_by:",
    '  - "https://dispatch.example/issues/ACME-1"',
    "quotes:",
    `  - quote: ${JSON.stringify(body)}`,
    '    source: "https://dispatch.example/issues/ACME-1"',
    "    tier: 1",
    "---",
    "",
    body,
    "",
  ].join("\n");
}

export const FIXTURE_FILES: Record<string, string> = {
  "ctx.toml": 'version = 1\nid = "owner-proxy-fixture"\n',
  "rules.md": "# Rules\n\nA record names its source. ACME is the only project of this tree.\n",
  "schemas/question.yaml": schema("question", ["open", "answered"]),
  "schemas/decision.yaml": schema("decision", ["open", "decided"]),
  "schemas/commitment.yaml": schema("commitment", ["open", "completed"]),
  "questions/review.md": record(
    "question",
    "Does Ada Lovelace review acme/graph#1?",
    "open",
    "Grace Hopper asked for the review of acme/graph#1."
  ),
  "decisions/renewal.md": record(
    "decision",
    "Does ACME renew the contract?",
    "open",
    "Grace Hopper asked whether ACME renews."
  ),
  "commitments/report.md": record(
    "commitment",
    "Ada Lovelace sends the report",
    "open",
    "Ada Lovelace said she sends the report."
  ),
};

export async function seedTree(tree: string): Promise<void> {
  for (const [path, text] of Object.entries(FIXTURE_FILES)) {
    const file = join(tree, path);
    await mkdir(join(file, ".."), { recursive: true });
    await writeFile(file, text, "utf8");
  }
}

async function git(args: string[], cwd: string): Promise<void> {
  const answer = await captureCommand(["git", ...args], { cwd, timeoutMs: GIT_MS });
  if (answer.code !== 0) {
    throw new Error(`git ${args.join(" ")} in ${cwd} failed: ${answer.stderr.trim()}`);
  }
}

async function freePort(): Promise<number> {
  const server = Bun.serve({ port: 0, fetch: () => new Response("") });
  const port = Number(server.port);
  await server.stop(true);
  return port;
}
async function makeRoot(copy: string | undefined): Promise<string> {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-ctx-"));
  const remote = join(root, "remote.git");
  const tree = join(root, "tree");
  if (copy === undefined) {
    await git(["init", "--bare", "--initial-branch=main", remote], root);
    await git(["clone", remote, tree], root);
    await seedTree(tree);
    await git(["add", "."], tree);
    await git(
      [
        "-c",
        "user.name=Owner Proxy Test",
        "-c",
        "user.email=proxy-test@example.org",
        "commit",
        "-m",
        "the fixture tree",
      ],
      tree
    );
    await git(["push", "origin", "HEAD:main"], tree);
    return root;
  }
  const cloned = await captureCommand(["gh", "repo", "clone", copy, remote, "--", "--mirror"], {
    cwd: root,
    timeoutMs: GIT_MS,
  });
  if (cloned.code !== 0) throw new Error(`gh repo clone ${copy} failed: ${cloned.stderr.trim()}`);
  await git(["clone", remote, tree], root);
  return root;
}
async function healthy(server: string): Promise<boolean> {
  for (let tries = 0; tries < HEALTH_TRIES; tries += 1) {
    try {
      const answer = await fetch(`${server}/healthz`);
      if (answer.ok) return true;
    } catch {
      await Bun.sleep(HEALTH_WAIT_MS);
      continue;
    }
    await Bun.sleep(HEALTH_WAIT_MS);
  }
  return false;
}

export async function run(argv: string[]): Promise<number> {
  const copy = flag(argv, "--copy");
  const bin = flag(argv, "--ctx");
  if (bin === undefined || (copy === undefined && !argv.includes("--fixture"))) {
    process.stderr.write(`${USAGE}\n`);
    return 2;
  }
  const root = copy === undefined ? await makeRoot(undefined) : await makeRoot(copy);
  const port = await freePort();
  const server = `http://127.0.0.1:${port}`;
  const child = Bun.spawn(
    [bin, "serve", "--local-listen", `127.0.0.1:${port}`, "--local-caller", CALLER],
    {
      cwd: root,
      env: {
        ...process.env,
        CTX_MEMORY_REMOTE: join(root, "remote.git"),
        CTX_MEMORY: join(root, "tree"),
        CTX_STATE_DIR: join(root, "state"),
        CTX_DATA_DIR: join(root, "data"),
      },
      stdout: "inherit",
      stderr: "inherit",
    }
  );
  const stop = () => {
    child.kill();
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  if (!(await healthy(server))) {
    stop();
    process.stderr.write(`${bin} serve did not answer /healthz at ${server}\n`);
    return 1;
  }
  process.stdout.write(`${JSON.stringify({ server, root, pid: child.pid })}\n`);
  return await child.exited;
}

if (import.meta.main) process.exit(await run(Bun.argv.slice(2)));
