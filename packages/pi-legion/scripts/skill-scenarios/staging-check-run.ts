#!/usr/bin/env bun
import { randomBytes } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { z } from "zod";
import { commitId, issueKey } from "./record-identity";
import { collect, saveCapture } from "./staging-check-collect";
import { evidenceFiles } from "./staging-check-files";
import { writeDocuments, writeRepositoryFixture } from "./staging-check-fixture";
import { manual, observe, requireIssue, steps } from "./staging-check-observe";
import {
  cases,
  type Fixture,
  failureCheck,
  probe,
  repoName,
  State,
  target,
  unrelated,
} from "./staging-check-state";

const root = resolve(import.meta.dir, "../../../..");
const runner = join(root, "scripts/e2e/staging-run.ts");

function cmd(argv: string[], cwd = root) {
  const result = Bun.spawnSync(argv[0] === "gh" ? ["timeout", "120", ...argv] : argv, {
    cwd,
    stdin: "ignore",
    env: {
      ...process.env,
      GH_HOST: "github.com",
      GH_PROMPT_DISABLED: "1",
      GIT_TERMINAL_PROMPT: "0",
    },
  });
  if (result.exitCode !== 0) {
    process.stderr.write(result.stderr);
    throw new Error(`${argv[0]} ${argv[1]} exited ${result.exitCode}`);
  }
  return result.stdout.toString().trim();
}

function operate(runDir: string, command: string, ...args: string[]) {
  return cmd(["bun", runner, command, "--run-dir", runDir, ...args]);
}

type Destination = {
  mode: "staging" | "single-node";
  origin: string;
  repo: string;
};

export function destinations(env: NodeJS.ProcessEnv = process.env): Destination {
  const mode = env.STAGING_RUN_TARGET ?? "staging";
  if (mode !== "staging" && mode !== "single-node") {
    throw new Error("expected-a-real-github-test-target");
  }
  const origin = new URL(env.STAGING_RUN_DISPATCH_URL ?? "");
  const local = mode === "single-node";
  if (
    origin.origin !== origin.href.slice(0, -1) ||
    (local
      ? origin.protocol !== "http:" || !["127.0.0.1", "[::1]"].includes(origin.hostname)
      : origin.protocol !== "https:" || !origin.hostname.split(".").includes("staging"))
  ) {
    throw new Error(`explicit-${mode}-dispatch-origin-required`);
  }
  const repo = repoName.parse(env.STAGING_RUN_REPOSITORY);
  const words = repo.split("/")[1]?.split("-") ?? [];
  if (!local && (!words.includes("staging") || words.at(-1) !== "sandbox")) {
    throw new Error("explicit-staging-sandbox-repository-required");
  }
  return { mode, origin: origin.origin, repo };
}

function validatePrivateRepo(repo: string) {
  const answer = z
    .object({ full_name: repoName, private: z.literal(true), default_branch: z.literal("main") })
    .parse(JSON.parse(cmd(["gh", "api", `repos/${repo}`])));
  if (answer.full_name !== repo) throw new Error("staging-repository-identity-changed");
}

function save(dir: string, value: State) {
  writeFileSync(
    join(dir, "staging-check.json"),
    `${JSON.stringify(State.parse(value), null, 2)}\n`,
    { mode: 0o600 }
  );
}

function prepare(kind: Fixture, dir: string, { mode, origin, repo }: Destination) {
  const build = commitId.parse(process.env.STAGING_RUN_BUILD_COMMIT);
  const carrier = commitId.parse(process.env.STAGING_RUN_CARRIER_COMMIT);
  cmd(["git", "merge-base", "--is-ancestor", carrier, build]);
  if (mode === "staging") {
    cmd(["git", "merge-base", "--is-ancestor", build, "origin/main"]);
  } else if (cmd(["git", "rev-parse", "HEAD"]) !== build || cmd(["git", "status", "--porcelain"])) {
    throw new Error("single-node-fixture-needs-the-clean-pinned-build-checkout");
  }
  validatePrivateRepo(repo);
  const docs = mkdtempSync(join(dirname(dir), ".judge-"));
  const tree = join(dir, "checkout");
  const trigger = `judge-${randomBytes(6).toString("hex")}`;
  let branch: string | undefined;
  let pushed: string | undefined;
  let createdIssue = false;
  let pull: number | undefined;
  let tracked = false;
  try {
    writeDocuments(docs, kind);
    const { issue } = z
      .object({ issue: issueKey })
      .parse(
        JSON.parse(
          operate(
            dir,
            "create",
            "--case",
            kind,
            "--spec-file",
            join(docs, "spec.md"),
            "--plan-file",
            join(docs, "plan.md"),
            "--verification-file",
            join(docs, "verification.md")
          )
        )
      );
    createdIssue = true;
    branch = `legion/${issue}`;
    const git = (...args: string[]) => cmd(["git", ...args], tree);
    cmd(["gh", "repo", "clone", repo, tree, "--", "--no-tags", "--filter=blob:none"]);
    git("config", "user.name", "Staging fixture driver");
    git("config", "user.email", "staging-fixture@example.invalid");
    const base = kind === "merge" ? "origin/main^1" : "origin/main";
    git("switch", "--create", branch, base);
    const paths = writeRepositoryFixture(tree, kind, trigger);
    git("add", "--", ...paths);
    git("commit", "-m", `test: seed ${issue} fixture`);
    const sha = commitId.parse(git("rev-parse", "HEAD"));
    const ref = `refs/heads/${branch}`;
    // Create-only: never replace a branch an earlier run or another user opened.
    git("push", `--force-with-lease=${ref}:`, "origin", `HEAD:${ref}`);
    pushed = sha;
    operate(dir, "track-branch", "--name", branch);
    tracked = true;
    const url = new URL(
      cmd([
        "gh",
        "pr",
        "create",
        "--repo",
        repo,
        "--head",
        branch,
        "--base",
        "main",
        "--title",
        `${issue}: add the staging fixture`,
        "--body",
        `Test fixture for ${issue}.`,
      ])
    );
    const match = /^\/([\w.-]+\/[\w.-]+)\/pull\/([1-9][0-9]*)$/.exec(url.pathname);
    if (url.origin !== "https://github.com" || match?.[1] !== repo)
      throw new Error("unexpected-fixture-pull-request-url");
    pull = Number(match[2]);
    operate(dir, "track-pr", "--number", String(pull));
    save(dir, { kind, origin, repo, issue, base: "main", trigger, pull, build, carrier });
    operate(dir, "start");
    console.log(JSON.stringify({ issue, pull, head: sha, build }));
  } catch (error) {
    // A failed branch registration still needs a rollback. After registration the shared
    // runner owns cleanup and can discover a pull request even if its registration failed.
    // The rollback lease names only the commit just pushed by this call.
    try {
      if (!tracked && pushed && branch) {
        const ref = `refs/heads/${branch}`;
        cmd(["git", "push", `--force-with-lease=${ref}:${pushed}`, "origin", `:${ref}`], tree);
      }
    } finally {
      if (createdIssue) operate(dir, "cleanup", "--abort");
    }
    throw error;
  } finally {
    // Only this call's mkdtemp directory; it contains generated fixture documents and no keys.
    rmSync(docs, { recursive: true, force: true });
  }
}

async function triggerCase(dir: string, state: State) {
  if (state.before) throw new Error("fixture-already-triggered");
  const { issue, pull, repo, kind, trigger } = state;
  const tree = join(dir, "checkout");
  const git = (...args: string[]) => cmd(["git", ...args], tree);
  const branch = `legion/${issue}`;
  const manualCase = kind === "ordinary" || kind === "merge";
  const activeRole = manualCase ? "merger" : "reviewer";
  operate(dir, "watch", "--until-role", activeRole);
  operate(dir, "capture", "--label", "before");
  const pr = z
    .object({
      state: z.literal("OPEN"),
      headRefName: z.literal(branch),
      baseRefName: z.literal(state.base),
      headRefOid: commitId,
    })
    .parse(
      JSON.parse(
        cmd([
          "gh",
          "pr",
          "view",
          String(pull),
          "--repo",
          repo,
          "--json",
          "state,headRefName,baseRefName,headRefOid",
        ])
      )
    );
  const before = pr.headRefOid;
  const source = await evidenceFiles(dir);
  const evidence = (file: string) => source(join("snapshots", "before", file));
  await requireIssue(evidence, issue, repo);
  if (
    !(await steps(evidence)).some(
      (step) =>
        step.issue === issue &&
        step.role === activeRole &&
        !step.ended_at &&
        step.start_commit === before
    )
  ) {
    throw new Error(`fixture-${activeRole}-is-not-open-at-the-observed-head`);
  }
  if (manualCase) {
    const check = await manual(evidence, issue);
    if (
      !check.pass_stands.subjects?.some(
        (subject) =>
          subject.answer === "yes" &&
          subject.basis.commit === before &&
          (subject.basis.repo ?? repo) === repo &&
          subject.basis.pull_request === pull &&
          subject.results?.length
      )
    )
      throw new Error("earlier-pass-does-not-stand-at-the-captured-head");
  }
  if (kind === "outside" || kind === "regression") {
    cmd([
      "gh",
      "label",
      "create",
      trigger,
      "--repo",
      repo,
      "--color",
      "f09a10",
      "--description",
      `Owned by ${issue}`,
    ]);
    save(dir, { ...state, before });
    cmd(["gh", "pr", "edit", String(pull), "--repo", repo, "--add-label", trigger]);
    console.log(JSON.stringify({ issue, pull, before, trigger }));
    return;
  }
  git("fetch", "origin", branch, "main");
  if (git("rev-parse", `origin/${branch}`) !== before)
    throw new Error("pull-request-head-moved-after-capture");
  git("switch", "--detach", before);
  if (kind === "ordinary") {
    writeFileSync(
      join(tree, unrelated),
      "This different sentence is still outside the check's inputs.\n"
    );
    git("add", "--", unrelated);
    git("commit", "-m", "docs: change only the note outside the probe inputs");
  } else {
    git("merge", "--no-ff", "origin/main", "-m", "chore: merge main without a task edit");
  }
  const after = commitId.parse(git("rev-parse", "HEAD"));
  const parents = git("show", "-s", "--format=%P", after).split(" ");
  if (
    after === before ||
    parents[0] !== before ||
    (kind === "ordinary" &&
      (parents.length !== 1 || git("diff", "--name-only", before, after) !== unrelated)) ||
    (kind === "merge" && (parents.length !== 2 || parents[1] !== git("rev-parse", "origin/main")))
  )
    throw new Error("fixture-produced-the-wrong-commit-kind");
  if (git("diff", "--name-only", before, after, "--", probe, target))
    throw new Error("fixture-changed-the-check-inputs");
  const ref = `refs/heads/${branch}`;
  git("push", `--force-with-lease=${ref}:${before}`, "origin", `HEAD:${ref}`);
  save(dir, { ...state, before, after });
  console.log(JSON.stringify({ issue, pull, before, after }));
}

function clean(dir: string, state: State, abort: boolean) {
  const errors: string[] = [];
  try {
    operate(dir, "cleanup", ...(abort ? ["--abort"] : []));
  } catch (error) {
    errors.push(String(error));
  }
  if ((state.kind === "outside" || state.kind === "regression") && state.before) {
    try {
      const { description } = z
        .object({ description: z.string() })
        .parse(JSON.parse(cmd(["gh", "api", `repos/${state.repo}/labels/${state.trigger}`])));
      if (description !== `Owned by ${state.issue}`)
        throw new Error("refusing-to-delete-an-unowned-fixture-label");
      cmd(["gh", "label", "delete", state.trigger, "--repo", state.repo, "--yes"]);
    } catch (error) {
      errors.push(String(error));
    }
  }
  if (errors.length) throw new Error(`fixture-cleanup: ${errors.join("; ")}`);
}

if (import.meta.main) {
  try {
    const [action, location, option, second, ...rest] = Bun.argv.slice(2);
    const usage =
      "usage: staging-check-run.ts prepare DIR outside|regression|ordinary|merge | trigger DIR | capture DIR [FAILED_RUN [PASSING_RUN]] | verify DIR [FAILED_RUN [PASSING_RUN]] | cleanup DIR [--abort]";
    if (
      !location ||
      rest.length ||
      (action !== "verify" && action !== "capture" && second) ||
      !["prepare", "trigger", "capture", "verify", "cleanup"].includes(action ?? "")
    )
      throw new Error(usage);
    const dir = resolve(location);
    const target = destinations();
    const { origin, repo } = target;
    if (action === "prepare") prepare(z.enum(cases).parse(option), dir, target);
    else {
      if (
        action === "cleanup" &&
        option === "--abort" &&
        !(await Bun.file(join(dir, "staging-check.json")).exists())
      ) {
        operate(dir, "cleanup", "--abort");
        process.exit(0);
      }
      const state = State.parse(JSON.parse(readFileSync(join(dir, "staging-check.json"), "utf8")));
      if (state.origin !== origin || state.repo !== repo)
        throw new Error("refusing-to-change-a-run-from-another-destination");
      if (action === "trigger" && !option) {
        try {
          await triggerCase(dir, state);
        } catch (error) {
          const updated = State.parse(
            JSON.parse(readFileSync(join(dir, "staging-check.json"), "utf8"))
          );
          clean(dir, updated, true);
          throw error;
        }
      } else if (action === "capture" && state.before) {
        if (
          ((state.kind === "ordinary" || state.kind === "merge") && option) ||
          (state.kind === "outside" && second) ||
          (state.kind === "regression" && option && !second)
        )
          throw new Error(usage);
        if (state.kind === "ordinary") {
          if (!state.after) throw new Error("ordinary-head-not-pushed");
          operate(
            dir,
            "watch",
            "--until-role",
            "tester",
            "--completed",
            "--after-capture",
            "before",
            "--commit",
            state.after
          );
        } else if (state.kind === "outside" || state.kind === "regression") {
          operate(
            dir,
            "watch",
            "--until-role",
            "implementer",
            "--completed",
            "--after-capture",
            "before",
            "--fix-check",
            failureCheck,
            ...(state.kind === "outside" ? ["--commit", state.before] : [])
          );
        }
        // A pending workflow must not consume the immutable "after" capture label.
        // The older two-step CI workflow supplies its run IDs to verify instead.
        const capture =
          option || state.kind === "ordinary" || state.kind === "merge"
            ? collect(dir, state, cmd, option, second)
            : undefined;
        operate(dir, "capture", "--label", "after");
        if (capture) saveCapture(dir, capture);
      } else if (action === "verify") {
        let verified = false;
        try {
          saveCapture(dir, collect(dir, state, cmd, option, second));
          await observe(await evidenceFiles(dir), state);
          verified = true;
        } finally {
          clean(dir, state, !verified);
        }
        console.log(`Observed ${state.kind} for ${state.issue} on the staging routes.`);
      } else if (action === "cleanup" && (!option || option === "--abort"))
        clean(dir, state, option === "--abort");
      else throw new Error(usage);
    }
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
