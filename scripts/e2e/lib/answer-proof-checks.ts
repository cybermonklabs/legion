import { constants } from "node:fs";
import { link, mkdtemp, open, readFile, rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";

export interface HostedAnswerEvidence {
  runId: string;
  release: string;
  sourceCommit: string;
  claimRepository: string;
  refusalRepository: string;
}

const metadataAtom = /^[A-Za-z0-9][A-Za-z0-9._-]*$/u;
const commitId = /^[a-f0-9]{40}$/u;

function answerProofChecks({ runId, release, sourceCommit }: HostedAnswerEvidence): string {
  if (typeof runId !== "string" || !metadataAtom.test(runId)) {
    throw new Error("The hosted run must be an identifier.");
  }
  if (typeof release !== "string" || !metadataAtom.test(release)) {
    throw new Error("The signed release must be a release tag.");
  }
  if (typeof sourceCommit !== "string" || !commitId.test(sourceCommit)) {
    throw new Error("The source commit must be a full commit ID.");
  }
  return `Hosted run ${runId}, signed release ${release}, source commit ${sourceCommit}.\n`;
}

export function checkAnswerProofChecks(evidence: HostedAnswerEvidence, checks: string): void {
  if (checks !== answerProofChecks(evidence)) {
    throw new Error("Public Checks must contain only the hosted run, signed release and source commit.");
  }
}

async function hasEvidenceFile(path: string, content: string, mode: number): Promise<boolean> {
  const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK).catch(
    (error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return undefined;
      throw error;
    }
  );
  if (!file) return false;
  try {
    const info = await file.stat();
    if (!info.isFile()) {
      throw new Error(`The existing ${basename(path)} must be a regular file.`);
    }
    if (mode === 0o600 && (info.mode & 0o077) !== 0) {
      throw new Error(`The existing ${basename(path)} must be private.`);
    }
    if ((await file.readFile("utf8")) !== content) {
      throw new Error(`The existing ${basename(path)} differs from this run.`);
    }
    return true;
  } finally {
    await file.close();
  }
}

async function writeEvidenceFile(path: string, content: string, mode: number): Promise<void> {
  if (await hasEvidenceFile(path, content, mode)) return;
  const temporary = await mkdtemp(join(dirname(path), ".answer-proof-"));
  try {
    const staged = join(temporary, basename(path));
    const file = await open(staged, "wx", mode);
    try {
      await file.writeFile(content);
      await file.sync();
    } finally {
      await file.close();
    }
    try {
      await link(staged, path);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST" || !(await hasEvidenceFile(path, content, mode))) {
        throw error;
      }
    }
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
}

export async function writeAnswerProofEvidence(directory: string, evidence: HostedAnswerEvidence) {
  const checks = answerProofChecks(evidence);
  const { runId, release, sourceCommit, claimRepository, refusalRepository } = evidence;
  const internal = { runId, release, sourceCommit, claimRepository, refusalRepository };
  const files = {
    internal: join(directory, "answer-proof-evidence.json"),
    checks: join(directory, "answer-proof-checks.txt"),
  };
  await writeEvidenceFile(files.internal, `${JSON.stringify(internal, null, 2)}\n`, 0o600);
  await writeEvidenceFile(files.checks, checks, 0o644);
  return files;
}

if (import.meta.main) {
  const [evidencePath] = process.argv.slice(2);
  if (!evidencePath || process.argv.length !== 3) {
    throw new Error("Use bun scripts/e2e/lib/answer-proof-checks.ts with one internal evidence file.");
  }
  const evidence = JSON.parse(await readFile(evidencePath, "utf8")) as HostedAnswerEvidence;
  process.stdout.write(answerProofChecks(evidence));
}
