import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { effectiveMode, type Principles, type ProxyConfig } from "./config.ts";
import { dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import {
  type InstructionSeal,
  instructionSealMatches,
  type ReadDecisionRevisions,
} from "./instruction-seal.ts";
import { field, stringField } from "./json.ts";
import { type JudgeArchitectureSource, readRepositoryArchitecture } from "./judge-architecture.ts";
import { issueSpecReview } from "./judge-issue-spec-links.ts";
import { withJudgeRead } from "./judge-read-failures.ts";
import { type JudgeReplayGuidance, readJudgeSpecGuidance } from "./judge-spec-guidance.ts";
import type { JudgeWork } from "./judge-work.ts";

const artifactId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const documentRef =
  /^dispatch:\/\/([A-Z][A-Z0-9]*)(-\d+)?(?:\/(?:artifact\/([^/@?#]+)|spec))?(?:@v([1-9]\d*))?$/;

async function documentPrinciples(
  source: string,
  config: ProxyConfig,
  cut?: string,
  work?: JudgeWork
) {
  const [, project, issueNumber, reference, pinned] = documentRef.exec(source) ?? [];
  const issue = issueNumber ? project + issueNumber : null;
  if (!project || (!reference && !issue))
    throw new UnreadableDispatchFact(
      `The principles document reference is unreadable at ${source}`
    );
  const invalid = (path: string): never => {
    throw new UnreadableDispatchFact(
      `Dispatch returned no matching principles at ${path} for ${source}`
    );
  };
  const read = <T>(path: string, decode: (answer: unknown) => T) => {
    const run = async () => decode(await dispatchGet(path, cut));
    return work ? withJudgeRead(config, work, `principles ${source} ${path}`, run) : run();
  };
  const root = issue ? `/api/v1/issues/${issue}` : `/api/v1/projects/${project}`;
  const identity = reference && decodeURIComponent(reference);
  const id = identity
    ? artifactId.test(identity)
      ? identity.toLowerCase()
      : undefined
    : await read(root, (answer) => {
        const primary = stringField(answer, "primary_artifact_id");
        return field(answer, "key") === issue && artifactId.test(primary) ? primary : invalid(root);
      });
  const metadata = id
    ? `/api/v1/artifacts/${id}`
    : `${root}/artifacts/${encodeURIComponent(identity ?? "")}`;
  const artifact = await read(metadata, (answer) => {
    const actual = stringField(answer, "id");
    if (
      !artifactId.test(actual) ||
      field(answer, "issue_key") !== issue ||
      field(answer, "project") !== project ||
      (id
        ? actual !== id
        : field(answer, "slug") !== identity && field(answer, "name") !== identity)
    )
      return invalid(metadata);
    return actual;
  });
  const path = `/api/v1/artifacts/${artifact}/${pinned ? `versions/${pinned}` : "text"}`;
  return read(path, (answer) => {
    const text = stringField(answer, "markdown");
    const version = field(answer, pinned ? "number" : "version");
    if (
      !text.trim() ||
      (version !== null &&
        (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1)) ||
      (pinned && version !== Number(pinned))
    )
      return invalid(path);
    return { source, artifact, version, text };
  });
}

async function principleText(
  value: Principles,
  config: ProxyConfig,
  cut?: string,
  work?: JudgeWork
) {
  if (value.text !== undefined)
    return { source: `${config.path}#principles.text`, text: value.text };
  if (value.document !== undefined) return documentPrinciples(value.document, config, cut, work);
  const source = resolve(dirname(config.path), value.path);
  const read = async () => {
    const text = await Bun.file(source)
      .text()
      .catch((error: NodeJS.ErrnoException) => {
        if (error.code === "ENOENT")
          throw new UnreadableDispatchFact(`The required principles file is missing at ${source}`);
        throw error;
      });
    if (!text.trim())
      throw new UnreadableDispatchFact(`The required principles are unreadable at ${source}`);
    return text;
  };
  return { source, text: work ? await withJudgeRead(config, work, source, read) : await read() };
}

export interface JudgeGuidanceReceipt {
  missing_approved_specs?: string[];
  missing_architecture?: string;
}

export interface InstructionScope {
  repository?: JudgeArchitectureSource | (() => Promise<JudgeArchitectureSource | undefined>);
  issueSpec?: { link: string; text: string };
}

export async function readProjectRepository(
  config: ProxyConfig,
  project: string,
  work?: JudgeWork
): Promise<string | undefined> {
  const read = async () => {
    const rows = await dispatchGet("/api/v1/projects");
    const matches = Array.isArray(rows) ? rows.filter((row) => field(row, "key") === project) : [];
    if (matches.length !== 1)
      throw new UnreadableDispatchFact(
        `Dispatch returned no matching repository mapping for ${project}`
      );
    const repo = field(matches[0], "default_repo");
    if (repo == null) return undefined;
    if (typeof repo !== "string" || !repo.trim())
      throw new UnreadableDispatchFact(
        `Dispatch returned no readable repository mapping for ${project}`
      );
    return repo;
  };
  return work ? withJudgeRead(config, work, `repository mapping for ${project}`, read) : read();
}

export async function readJudgeInstructions(
  config: ProxyConfig,
  project: string,
  _records: readonly ProxyEntry[],
  asOf?: string,
  scope?: InstructionScope,
  work?: JudgeWork,
  replayGuidance?: JudgeReplayGuidance
) {
  const { issueSpec } = scope ?? {};
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const { documents, missing } = await readJudgeSpecGuidance(config, project, {
    guidanceAt: replayGuidance?.guidanceAt ?? asOf ?? new Date().toISOString(),
    work,
    replayPins: replayGuidance?.replayPins,
    includeBlocks: issueSpec !== undefined,
  });
  const candidate = documents.length ? undefined : scope?.repository;
  const repository = typeof candidate === "function" ? await candidate() : candidate;
  const readArchitecture = () =>
    repository ? readRepositoryArchitecture(repository) : Promise.resolve([]);
  const architecture =
    documents.length || !repository
      ? []
      : work
        ? await withJudgeRead(
            config,
            work,
            `ARCHITECTURE.md in ${repository.repo}`,
            readArchitecture
          )
        : await readArchitecture();
  const receipt: JudgeGuidanceReceipt = {
    ...(missing.length ? { missing_approved_specs: missing } : {}),
    ...(repository && documents.length === 0 && architecture.length === 0
      ? { missing_architecture: repository.repo }
      : {}),
  };
  const instructions = {
    skill: await Bun.file(join(import.meta.dir, "../../SKILL.md")).text(),
    mandatory_holds: await Bun.file(
      join(import.meta.dir, "../../references/never-decide.md")
    ).text(),
    instructions: local?.instructions ?? config.instructions,
    guidance: documents.map(({ ref, artifact, version, markdown }) => ({
      ref,
      artifact,
      version,
      markdown,
    })),
    missing_approved_specs: missing,
    ...receipt,
    ...(architecture.length ? { architecture } : {}),
    principles:
      documents.length === 0 && override
        ? await principleText(override, config, asOf, work)
        : undefined,
    always_ask: config.always_ask,
  };
  const revision = createHash("sha256")
    .update(
      JSON.stringify({
        format: 2,
        instructions,
        config: [config.path, config.changed_at],
        learned_sources: documents.map(({ learnedSources }) => learnedSources),
      })
    )
    .digest("hex");
  return {
    revision,
    receipt,
    instructions: {
      ...instructions,
      ...(issueSpec && documents.length
        ? { issue_spec_review: issueSpecReview(issueSpec, documents) }
        : {}),
    },
  };
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  records: readonly ProxyEntry[],
  asOf?: string,
  work?: JudgeWork,
  replayGuidance?: JudgeReplayGuidance,
  scope?: InstructionScope
) {
  const { instructions, revision, receipt } = await readJudgeInstructions(
    config,
    project,
    records,
    asOf,
    scope,
    work,
    replayGuidance
  );
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
  return { ...receipt, guidanceRevision: revision };
}

export async function finalJudgeMode(
  config: ProxyConfig,
  work: JudgeWork,
  records: readonly ProxyEntry[],
  judged: string | undefined,
  materialized: string | undefined,
  scope: InstructionScope | undefined,
  authority: { seal: InstructionSeal; readCurrent: ReadDecisionRevisions }
) {
  const mode = effectiveMode(config, records, work.kind, work.project);
  if (mode !== "decide") return mode;
  if (
    work.mode === "shadow" ||
    !judged ||
    authority.seal.instructions_revision !== judged ||
    (authority.seal.guidance_revision ?? judged) !== materialized
  )
    return "shadow";
  try {
    const { revision } = await readJudgeInstructions(
      config,
      work.project,
      records,
      undefined,
      scope,
      work
    );
    return (await instructionSealMatches(authority.seal, revision, authority.readCurrent))
      ? "decide"
      : "shadow";
  } catch {
    return "shadow";
  }
}
