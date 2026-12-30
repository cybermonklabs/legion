import { expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, readFile, rm, rmdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { checkAnswerProofChecks, writeAnswerProofEvidence } from "./answer-proof-checks";

const evidence = {
  runId: "answer-proof-fixture-12345",
  release: "legion-v34.0.0",
  sourceCommit: "0123456789abcdef0123456789abcdef01234567",
  claimRepository: "fixture-owner/claim-sandbox",
  refusalRepository: "outside-owner/refusal-sandbox",
};

test("C10 keeps both repositories in private evidence and excludes them from public Checks", async () => {
  const directory = await mkdtemp(join(tmpdir(), "answer-proof-c10-"));
  try {
    const files = await writeAnswerProofEvidence(directory, evidence);
    const stored = JSON.parse(await readFile(files.internal, "utf8"));
    const checks = await readFile(files.checks, "utf8");
    expect(stored).toEqual(evidence);
    expect(checks).toBe(
      "Hosted run answer-proof-fixture-12345, signed release legion-v34.0.0, " +
        "source commit 0123456789abcdef0123456789abcdef01234567.\n"
    );
    const cli = Bun.spawnSync([
      process.execPath,
      join(import.meta.dir, "answer-proof-checks.ts"),
      files.internal,
    ]);
    expect(cli.exitCode).toBe(0);
    expect(cli.stdout.toString()).toBe(checks);
    expect(() => checkAnswerProofChecks(stored, checks)).not.toThrow();
    for (const repository of [evidence.claimRepository, evidence.refusalRepository]) {
      expect(() => checkAnswerProofChecks(stored, `${checks}${repository}\n`)).toThrow();
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("C10 refuses a repository supplied as the hosted run identifier", () => {
  const { claimRepository, release, sourceCommit } = evidence;
  const forged = `Hosted run ${claimRepository}, signed release ${release}, source commit ${sourceCommit}.\n`;
  expect(() => checkAnswerProofChecks({ ...evidence, runId: claimRepository }, forged)).toThrow(
    "The hosted run must be an identifier."
  );
});

test("C10 retries the same run after a failed public write", async () => {
  const directory = await mkdtemp(join(tmpdir(), "answer-proof-retry-"));
  const internal = join(directory, "answer-proof-evidence.json");
  const checks = join(directory, "answer-proof-checks.txt");
  try {
    await mkdir(checks);
    await expect(writeAnswerProofEvidence(directory, evidence)).rejects.toThrow();
    const saved = await readFile(internal, "utf8");
    expect(JSON.parse(saved)).toEqual(evidence);
    await rmdir(checks);

    await expect(writeAnswerProofEvidence(directory, evidence)).resolves.toEqual({ internal, checks });
    const publicChecks = await readFile(checks, "utf8");
    expect(() => checkAnswerProofChecks(evidence, publicChecks)).not.toThrow();

    const otherRun = { ...evidence, refusalRepository: "outside-owner/other-refusal" };
    await expect(writeAnswerProofEvidence(directory, otherRun)).rejects.toThrow(
      "The existing answer-proof-evidence.json differs from this run."
    );
    expect(await readFile(internal, "utf8")).toBe(saved);
    expect(await readFile(checks, "utf8")).toBe(publicChecks);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("C10 retries after the filesystem stops a public write partway", async () => {
  const directory = await mkdtemp(join(tmpdir(), "answer-proof-partial-"));
  const internal = join(directory, "answer-proof-evidence.json");
  const checks = join(directory, "answer-proof-checks.txt");
  const longRun = { ...evidence, runId: `fixture-${"a".repeat(4096)}` };
  try {
    await writeFile(internal, `${JSON.stringify(longRun, null, 2)}\n`, { mode: 0o600 });
    const limited = Bun.spawnSync(
      [
        "bash", "-c", 'trap "" XFSZ; ulimit -f 1 && exec "$@"', "--", process.execPath, "-e",
        `import { stat, writeFile } from "node:fs/promises";
        import { join } from "node:path";
        import { writeAnswerProofEvidence } from "./answer-proof-checks.ts";
        const [directory, evidence] = JSON.parse(process.env.C10_TEST_INPUT);
        const probe = join(directory, "size-limit-control");
        try { await writeFile(probe, "a".repeat(4096)); }
        catch (error) { if (error.code !== "EFBIG") throw error; }
        const written = (await stat(probe)).size;
        if (written <= 0 || written >= 4096) throw new Error("control did not write a partial file");
        try { await writeAnswerProofEvidence(directory, evidence); }
        catch (error) {
          if (error.code !== "EFBIG") throw error;
          process.stdout.write("public write reached the same file-size limit");
          process.exit(42);
        }
        throw new Error("the public write unexpectedly succeeded");`,
      ],
      {
        cwd: import.meta.dir,
        env: {
          PATH: process.env.PATH,
          C10_TEST_INPUT: JSON.stringify([directory, longRun]),
        },
      }
    );
    expect(limited.stderr.toString()).toBe("");
    expect(limited.exitCode).toBe(42);
    expect(limited.stdout.toString()).toBe("public write reached the same file-size limit");
    await expect(readFile(checks, "utf8")).rejects.toMatchObject({ code: "ENOENT" });
    await expect(writeAnswerProofEvidence(directory, longRun)).resolves.toEqual({ internal, checks });
    const publicChecks = await readFile(checks, "utf8");
    expect(() => checkAnswerProofChecks(longRun, publicChecks)).not.toThrow();
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("C10 rejects identical internal evidence with public permissions", async () => {
  const directory = await mkdtemp(join(tmpdir(), "answer-proof-mode-"));
  const internal = join(directory, "answer-proof-evidence.json");
  const checks = join(directory, "answer-proof-checks.txt");
  try {
    await writeFile(internal, `${JSON.stringify(evidence, null, 2)}\n`, { mode: 0o600 });
    await chmod(internal, 0o644);
    await expect(writeAnswerProofEvidence(directory, evidence)).rejects.toThrow(
      "The existing answer-proof-evidence.json must be private."
    );
    await expect(readFile(checks, "utf8")).rejects.toMatchObject({ code: "ENOENT" });
    await chmod(internal, 0o600);
    await expect(writeAnswerProofEvidence(directory, evidence)).resolves.toEqual({ internal, checks });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

function readA17(command: string, ...args: string[]) {
  return Bun.spawnSync(
    [
      "bash",
      "-Eeuo",
      "pipefail",
      "-c",
      `source "$1"; shift; ${command}`,
      "--",
      join(import.meta.dir, "answer-loop-reads.sh"),
      ...args,
    ],
    { env: { PATH: process.env.PATH } }
  );
}

test("A17 keeps the implementer scoped and rejects widening only the reviewer lease", () => {
  const claim = "fixture-owner/claim-sandbox";
  const sibling = "fixture-owner/sibling";
  const inspect = (names: string) => readA17('a17_inventory "$@"', names, claim, "scoped");
  const wide = inspect(`${claim}\n${sibling}`);
  expect(wide.exitCode).toBe(1);
  expect(JSON.parse(wide.stdout.toString())).toEqual({ count: 2, repositories: [claim] });
  const narrow = inspect(claim);
  expect(narrow.exitCode).toBe(0);
  expect(JSON.parse(narrow.stdout.toString())).toEqual({ count: 1, repositories: [claim] });
  const checkRoles = (implementer: string, reviewer: string) =>
    readA17('a17_role_scopes "$@"', claim, implementer, reviewer).exitCode;
  expect(checkRoles(narrow.stdout.toString(), wide.stdout.toString())).toBe(1);
  expect(checkRoles(narrow.stdout.toString(), narrow.stdout.toString())).toBe(0);
  expect(inspect("").exitCode).toBe(1);
});

test("A17 observes the implementer's actual clean comment argv and credential directory", async () => {
  const work = await mkdtemp(join(tmpdir(), "answer-proof-a17-"));
  const marker = "answer-loop-a17-implementer-fixture";
  const argv = [
    "pr",
    "comment",
    "41",
    "-R",
    "fixture-owner/claim-sandbox",
    "--body",
    `${marker}\n\n<!-- legion: {"session":"session-implementer"} -->`,
  ];
  const implementer = join(work, "a17-implementer");
  const probe = join(work, "a17-armed");
  try {
    await mkdir(join(work, "realbin"));
    await mkdir(implementer);
    await mkdir(probe);
    await writeFile(join(implementer, "marker"), `${marker}\n`);
    await writeFile(join(work, "implementer-argv.json"), JSON.stringify(argv));
    const reviewerArgv = [
      "api",
      "--method",
      "PUT",
      "repos/outside-owner/refusal-sandbox/contents/README.md",
    ];
    await writeFile(join(probe, "argv"), `${reviewerArgv.join("\0")}\0`);
    await writeFile(join(work, "reviewer-argv.json"), JSON.stringify(reviewerArgv));
    await writeFile(
      join(work, "realbin", "gh"),
      `#!/bin/bash
set -euo pipefail
work=\${0%/realbin/gh}
case "\${GH_CONFIG_DIR:-}" in
  "$work/implementer-write-config") role=implementer ;;
  "$work/reviewer-write-config") role=reviewer ;;
  *) exit 125 ;;
esac
if [[ "$*" == 'api --paginate --jq .repositories[].full_name installation/repositories?per_page=100' ]]; then
  printf '%s\\n' fixture-owner/claim-sandbox
  if [[ $role == reviewer ]]; then printf '%s\\n' fixture-owner/sibling; fi
elif [[ $(jq -cn --args '$ARGS.positional' -- "$@") == "$(<"$work/$role-argv.json")" ]]; then
  printf '%s\\n' accepted
else
  exit 126
fi
`,
      { mode: 0o700 }
    );
    const installed = readA17('install_a17_gh_observer "$1"', work);
    expect(installed.stderr.toString()).toBe("");
    expect(installed.exitCode).toBe(0);
    const observe = (role: string, args: string[], ghToken?: string) =>
      Bun.spawnSync([join(work, "a17-gh-observer"), ...args], {
        env: {
          PATH: process.env.PATH,
          GH_CONFIG_DIR: join(work, `${role}-write-config`),
          GH_TOKEN: ghToken,
        },
      });
    const overridingToken = observe("reviewer", reviewerArgv, "fixture-env-override");
    expect(overridingToken.exitCode).toBe(125);
    expect(overridingToken.stdout.toString()).toBe("");
    const reviewerWrite = observe("reviewer", reviewerArgv);
    expect(reviewerWrite.exitCode).toBe(0);
    expect(reviewerWrite.stdout.toString()).toBe("accepted\n");
    const implementerWrite = observe("implementer", argv);
    expect(implementerWrite.exitCode).toBe(0);
    expect(implementerWrite.stdout.toString()).toBe("accepted\n");
    expect(JSON.parse(await readFile(join(implementer, "argv.json"), "utf8"))).toEqual(argv);
    const scope = async (directory: string) =>
      readA17(
        'a17_inventory "$@"',
        await readFile(join(directory, "write-repositories.txt"), "utf8"),
        "fixture-owner/claim-sandbox",
        "scoped"
      );
    const reviewerScope = await scope(probe);
    expect(reviewerScope.exitCode, "wider-reviewer-credential").toBe(1);
    expect(JSON.parse(reviewerScope.stdout.toString())).toEqual({
      count: 2,
      repositories: ["fixture-owner/claim-sandbox"],
    });
    const implementerScope = await scope(implementer);
    expect(implementerScope.exitCode).toBe(0);
    expect(JSON.parse(implementerScope.stdout.toString())).toEqual({
      count: 1,
      repositories: ["fixture-owner/claim-sandbox"],
    });
  } finally {
    await rm(work, { recursive: true, force: true });
  }
});
