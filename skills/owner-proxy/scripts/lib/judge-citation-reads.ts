import { lstatSync, readFileSync } from "node:fs";
import { rename, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { type CommandResult, captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { dispatchReadBody } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";
import { githubRepositoryFromOrigin } from "./judge-architecture.ts";
import { gitObject } from "./judge-architecture-source.ts";
import { resolveInstructionDecisions } from "./judge-instruction-decisions.ts";
import type { InstructionScope } from "./judge-instructions.ts";
import { UnreadableJudgeFact, withJudgeRead } from "./judge-read-failures.ts";
import { evidenceList } from "./judge-reader-tools.ts";
import type { Evidence } from "./judge-stages.ts";
import type { JudgeWork } from "./judge-work.ts";
import { timestampMicros } from "./timestamp.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

function readGitMetadata(path: string): string | undefined {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

function checkoutConfig(path: string): string | undefined {
  const stat = (name: string) => lstatSync(name, { throwIfNoEntry: false });
  if (!stat(path)) return;
  for (let directory = resolve(path); ; directory = dirname(directory)) {
    const marker = join(directory, ".git");
    const metadata = stat(marker);
    if (metadata) {
      let gitDir = marker;
      if (!metadata.isDirectory()) {
        const pointer = readGitMetadata(marker)?.trim();
        if (!pointer?.startsWith("gitdir: ")) return;
        gitDir = resolve(directory, pointer.slice("gitdir: ".length));
      }
      const common = readGitMetadata(join(gitDir, "commondir"))?.trim();
      return readGitMetadata(join(common ? resolve(gitDir, common) : gitDir, "config"));
    }
    if (stat(join(directory, "HEAD")) && stat(join(directory, "objects")))
      return readGitMetadata(join(directory, "config"));
    if (dirname(directory) === directory) return;
  }
}

export interface DecisionMainRevision {
  revision: string | null;
  cutoff: string;
  repository?: string;
  missing?: string;
}

function gitReadFailure(command: string, result: CommandResult): Error {
  const reason = result.timedOut
    ? "timed out"
    : result.stderr.trim() || `exited with status ${result.code}`;
  return new Error(`Git architecture read (${command}): ${reason}`);
}

async function mainAt(
  checkout: string,
  cutoff: string,
  repository: string
): Promise<Pick<DecisionMainRevision, "revision" | "missing">> {
  const config = checkoutConfig(checkout);
  if (config === undefined) return { revision: null, missing: "No local checkout" };
  const options = {
    timeoutMs: 10_000,
    env: { ...process.env, GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
  };
  const origin = await captureCommand(
    ["git", "config", "--file", "-", "--no-includes", "--null", "--get-all", "remote.origin.url"],
    { ...options, cwd: "/", env: { ...options.env, LC_ALL: "C" }, stdin: config }
  );
  const noOrigin = origin.code === 1 && origin.stdout === "" && origin.stderr === "";
  if (origin.timedOut || (origin.code !== 0 && !noOrigin)) {
    throw gitReadFailure("config remote.origin.url", origin);
  }
  const [originUrl = ""] = origin.stdout.split("\0", 1);
  if (githubRepositoryFromOrigin(originUrl) !== repository)
    return { revision: null, missing: "The checkout does not name the item's repository" };
  const git = (...args: string[]) => captureCommand(["git", "-C", checkout, ...args], options);
  for (const ref of ["refs/remotes/origin/main", "refs/heads/main"]) {
    const result = await git(
      "log",
      "-1",
      "--first-parent",
      "--no-show-signature",
      "--format=%H",
      `--before=${cutoff}`,
      ref,
      "--"
    );
    if (result.timedOut) throw gitReadFailure(`log ${ref}`, result);
    if (result.code === 0) {
      const revision = result.stdout.trim();
      if (!revision)
        return { revision: null, missing: `No commit on ${ref} at the evidence cutoff` };
      if (gitObject.test(revision)) return { revision };
      throw new Error(`Git architecture read (log ${ref}) returned an invalid revision`);
    }
    const exists = await git("show-ref", "--exists", ref);
    if (!exists.timedOut && exists.code === 2) continue;
    if (exists.timedOut || exists.code !== 0) throw gitReadFailure(`show-ref ${ref}`, exists);
    throw gitReadFailure(`log ${ref}`, result);
  }
  return { revision: null, missing: "No local or remote main ref" };
}

export async function sealDecisionMainRevision(
  directory: string,
  checkout: string,
  cutoff: string,
  newJudgement: boolean,
  config: ProxyConfig,
  work: JudgeWork,
  source: InstructionScope["repository"]
): Promise<DecisionMainRevision> {
  const path = join(directory, "decision-main-revision.json");
  const packet = Bun.file(path);
  if (await packet.exists()) {
    const saved: unknown = await packet.json();
    if (saved === null || (typeof saved === "string" && gitObject.test(saved)))
      return { revision: saved, cutoff };
    const savedRevision = field(saved, "revision");
    const savedCutoff = stringField(saved, "cutoff");
    if (
      Number.isFinite(Date.parse(savedCutoff)) &&
      (savedRevision === null ||
        (typeof savedRevision === "string" && gitObject.test(savedRevision)))
    )
      return {
        revision: savedRevision,
        cutoff: savedCutoff,
        repository: stringField(saved, "repository") || undefined,
      };
    throw new Error("The sealed decision architecture revision is unreadable");
  }
  const repository = (typeof source === "function" ? await source() : source)?.repo.toLowerCase();
  if (repository && !/^[a-z\d][a-z\d-]*\/(?!\.{1,2}$)[a-z\d_.-]+$/.test(repository))
    throw new UnreadableJudgeFact("The item has no readable architecture repository");
  const result =
    newJudgement && repository
      ? await withJudgeRead(
          config,
          work,
          "Git main revision for decision architecture",
          () => mainAt(checkout, cutoff, repository),
          undefined,
          (error) => !(error instanceof WakeDeadlineExceeded)
        )
      : {
          revision: null,
          missing: newJudgement
            ? "The item has no resolved repository"
            : "No main revision was sealed by the first judgement",
        };
  const seal = { ...result, repository, cutoff };
  const pending = `${path}.pending`;
  await writeFile(pending, JSON.stringify(seal), { mode: 0o600 });
  await rename(pending, path);
  return seal;
}

export async function setDecisionReadTime(
  directory: string,
  replayCut?: string,
  main?: DecisionMainRevision
): Promise<void> {
  const path = join(directory, "decision-request.json");
  const request = asObject(await Bun.file(path).json());
  if (!request) throw new Error("The decision support request is unreadable");
  await writeFile(
    path,
    JSON.stringify({
      ...request,
      as_of: replayCut ?? new Date().toISOString(),
      main_revision: main?.revision,
      architecture_repository: main?.repository,
      architecture_cutoff: main?.cutoff,
    }),
    {
      mode: 0o600,
    }
  );
}

export function latestDecisionRead(reads: string) {
  const entry = reads
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown)
    .findLast((line) => field(line, "name") === "dispatch_decision_support");
  const value = field(entry, "value");
  if (!value) return;
  const records = field(value, "records");
  return {
    session: stringField(value, "session"),
    asOf: stringField(value, "as_of"),
    records: records === undefined ? [] : evidenceList(records),
  };
}

export function instructionDecisionRead(config: ProxyConfig, work: JudgeWork, asOf?: string) {
  return {
    ownerEmail: config.owner.email,
    asOf,
    async readDispatch(path: string, cut?: string) {
      const { pathname, searchParams } = new URL(path, "http://localhost");
      const explicit = searchParams.getAll("as_of");
      const expected = cut ?? asOf;
      if (
        (cut !== undefined &&
          asOf !== undefined &&
          timestampMicros(cut) !== timestampMicros(asOf)) ||
        (expected !== undefined && timestampMicros(expected) === undefined) ||
        explicit.length > 1 ||
        (explicit.length === 1 &&
          (timestampMicros(explicit[0]) === undefined ||
            (expected !== undefined && timestampMicros(explicit[0]) !== timestampMicros(expected))))
      )
        throw new UnreadableJudgeFact(`The cited decision read has a different cutoff at ${path}`);
      const target =
        expected !== undefined && explicit.length === 0
          ? `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(expected)}`
          : path;
      return withJudgeRead(
        config,
        work,
        path,
        async () => {
          const result = await captureCommand(["dispatch", "api", "--path", target], {
            timeoutMs: 30_000,
          });
          const body = dispatchReadBody(target, result);
          if (
            pathname.startsWith("/api/v2/comments/") &&
            (expected !== undefined || explicit.length > 0) &&
            result.stderr.match(/^Left out at \S+: /gm)?.length !== 1
          )
            throw new UnreadableJudgeFact(`Dispatch returned multiple cutoff receipts for ${path}`);
          return body;
        },
        () => new Date(),
        (error) => !(error instanceof WakeDeadlineExceeded)
      );
    },
  };
}

export async function resolveVerdictCitations(
  evidence: readonly Evidence[],
  receipt: ReturnType<typeof latestDecisionRead>,
  config: ProxyConfig,
  work: JudgeWork
) {
  if (
    !receipt?.records.some(
      ({ kind, link }) => kind !== "principle" && evidence.some((point) => point.link === link)
    )
  )
    return [];
  if (!receipt.asOf) throw new UnreadableJudgeFact("The cited decision has no reader cutoff");
  return resolveInstructionDecisions(
    evidence,
    receipt.records,
    instructionDecisionRead(config, work, receipt.asOf)
  );
}
