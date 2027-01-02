import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { effectiveMode, type Principles, type ProxyConfig } from "./config.ts";
import { dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
import {
  artifactSlugPath,
  readArtifactBySlug,
  readDispatchRows,
} from "./dispatch-item-evidence.ts";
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
const linkedSpec =
  /(?:^|[\s(<])(dispatch:\/\/(?:[A-Z][A-Z0-9]*(?:-\d+)?\/artifact\/[a-zA-Z0-9._-]+|[A-Z][A-Z0-9]*-\d+\/spec)(?:@v[1-9]\d*)?)(?:#[a-zA-Z0-9_-]+)?(?=$|[\s)>])/g;

const projectArtifactRef = /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/([a-zA-Z0-9._-]+)$/;

function linkedSpecRefs(text: string) {
  return [...new Set(Array.from(text.matchAll(linkedSpec), ([, ref]) => ref))];
}
type TrackGuidanceRead = <T>(read: string, run: () => Promise<T>) => Promise<T>;

export class JudgeInstructionsChanged extends Error {}

async function documentPrinciples(source: string, cut?: string, track?: TrackGuidanceRead) {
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
    return track ? track(`principles ${source} ${path}`, run) : run();
  };
  const root = `/api/v2/issues/${issue}`;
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
    ? `/api/v2/artifacts/${id}`
    : artifactSlugPath(project, issue, identity ?? "");
  const loadArtifact = async () => {
    const answer = id
      ? await dispatchGet(metadata, cut)
      : await readArtifactBySlug(project, issue, identity ?? "", dispatchGet, cut);
    const actual = stringField(answer, "id");
    if (
      !artifactId.test(actual) ||
      field(answer, "issue_key") !== issue ||
      field(answer, "project") !== project ||
      (id !== undefined && actual !== id)
    )
      return invalid(metadata);
    return actual;
  };
  const artifact = await (track
    ? track(`principles ${source} ${metadata}`, loadArtifact)
    : loadArtifact());
  const detail = `/api/v2/artifacts/${artifact}`;
  const path = pinned ? `${detail}/versions/${pinned}` : `${detail}?include=text,blocks`;
  return read(path, (answer) => {
    const text = stringField(answer, "markdown");
    const number = field(answer, pinned ? "number" : "version");
    const version =
      !pinned && number === undefined && field(answer, "latest_version") === null ? null : number;
    if (
      !text.trim() ||
      (!pinned && (field(answer, "id") !== artifact || field(answer, "kind") !== "doc")) ||
      (version !== null &&
        (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1)) ||
      (pinned && version !== Number(pinned))
    )
      return invalid(path);
    return { source, artifact, version, text };
  });
}

export async function principlesApprovalReason(
  config: ProxyConfig,
  work: JudgeWork,
  artifacts: readonly string[],
  cut?: string
) {
  if (!artifacts.length) return undefined;
  const documents = new Set(
    [config.principles, ...Object.values(config.projects).map(({ principles }) => principles)]
      .map((principles) => principles?.document)
      .filter((source): source is string => source !== undefined)
  );
  const track: TrackGuidanceRead = (name, run) => withJudgeRead(config, work, name, run);
  const hold = (source: string) =>
    `Approval of ${source} stays with the owner under changes-these-skills.`;
  const linkedProjects = new Set<string>();
  for (const source of documents) {
    const document = await documentPrinciples(source, cut, track);
    if (artifacts.includes(document.artifact)) return hold(source);
    for (const ref of linkedSpecRefs(document.text)) {
      const [, project, key] = projectArtifactRef.exec(ref) ?? [];
      if (project && key)
        linkedProjects.add(
          `dispatch://${project}/artifact/${artifactId.test(key) ? key.toLowerCase() : key}`
        );
    }
  }
  if (!linkedProjects.size) return undefined;
  for (const artifact of artifacts) {
    if (!artifactId.test(artifact))
      throw new UnreadableDispatchFact("The approval request has an unreadable artifact ID");
    const path = `/api/v2/artifacts/${artifact}`;
    const match = await track(`principles approval source ${path}`, async () => {
      const answer = await dispatchGet(path, cut);
      const project = stringField(answer, "project");
      const issue = field(answer, "issue_key");
      const kind = stringField(answer, "kind");
      if (
        stringField(answer, "id") !== artifact ||
        !project ||
        (issue !== null && typeof issue !== "string") ||
        !kind
      )
        throw new UnreadableDispatchFact(
          `Dispatch returned no matching approval document at ${path}`
        );
      if (issue !== null || kind !== "doc") return undefined;
      const prefix = `dispatch://${project}/artifact/`;
      const names = [artifact, stringField(answer, "slug"), stringField(answer, "name")];
      return names.some((name) => linkedProjects.has(prefix + name))
        ? `${prefix}${artifact}`
        : undefined;
    });
    if (match) return hold(match);
  }
  return undefined;
}

async function principleText(
  value: Principles,
  config: ProxyConfig,
  cut?: string,
  track?: TrackGuidanceRead
) {
  if (value.text !== undefined)
    return { source: `${config.path}#principles.text`, text: value.text };
  if (value.document !== undefined) return documentPrinciples(value.document, cut, track);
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
  return { source, text: track ? await track(source, read) : await read() };
}

export interface JudgeGuidanceReceipt {
  no_configured_specs?: true;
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
    const rows = await readDispatchRows("/api/v2/projects", "key", dispatchGet);
    const matches = rows.filter((row) => row.key === project);
    if (matches.length !== 1)
      throw new UnreadableDispatchFact(
        `Dispatch returned no matching repository mapping for ${project}`
      );
    const repo = field(matches[0], "default_repository");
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
  replayGuidance?: JudgeReplayGuidance,
  finalRead = false
) {
  const { issueSpec } = scope ?? {};
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const guidanceAt = replayGuidance?.guidanceAt ?? asOf ?? new Date().toISOString();
  const track: TrackGuidanceRead = (read, run) =>
    work ? withJudgeRead(config, work, finalRead ? `Final ${read}` : read, run) : run();
  const { documents, missing, specArtifacts } = await readJudgeSpecGuidance(config, project, {
    guidanceAt,
    work,
    finalRead,
    replayPins: replayGuidance?.replayPins,
    includeBlocks: issueSpec !== undefined,
  });
  const candidate = documents.length ? undefined : scope?.repository;
  const repository =
    typeof candidate === "function"
      ? await (finalRead ? track(`repository mapping for ${project}`, candidate) : candidate())
      : candidate;
  const architecture = repository
    ? await track(`ARCHITECTURE.md in ${repository.repo}`, () =>
        readRepositoryArchitecture(
          finalRead && !replayGuidance ? { ...repository, cutoff: guidanceAt } : repository
        )
      )
    : [];
  const principles =
    documents.length === 0 && override
      ? await principleText(override, config, asOf, track)
      : undefined;
  const linkedRefs = principles && "artifact" in principles ? linkedSpecRefs(principles.text) : [];
  const linked =
    linkedRefs.length &&
    principles &&
    "artifact" in principles &&
    typeof principles.artifact === "string"
      ? await readJudgeSpecGuidance(config, project, {
          guidanceAt,
          work,
          finalRead,
          linked: { refs: linkedRefs, fromArtifact: principles.artifact },
        })
      : undefined;
  const linkedTexts = [...(linked?.documents ?? []), ...(linked?.drafts ?? [])];
  const receipt: JudgeGuidanceReceipt = {
    ...(!config.specs[project]?.length ? { no_configured_specs: true } : {}),
    ...(missing.length ? { missing_approved_specs: missing } : {}),
    ...(repository && documents.length === 0 && architecture.length === 0
      ? { missing_architecture: repository.repo }
      : {}),
  };
  const instructions = {
    skill: await track("owner-proxy skill", () =>
      Bun.file(join(import.meta.dir, "../../SKILL.md")).text()
    ),
    mandatory_holds: await track("owner-proxy mandatory holds", () =>
      Bun.file(join(import.meta.dir, "../../references/never-decide.md")).text()
    ),
    guidance: documents.map(({ ref, artifact, version, markdown }) => ({
      ref,
      artifact,
      version,
      markdown,
    })),
    spec_artifacts: [...new Set([...specArtifacts, ...(linked?.specArtifacts ?? [])])],
    instructions: local?.instructions ?? config.instructions,
    missing_approved_specs: missing,
    ...receipt,
    ...(architecture.length ? { architecture } : {}),
    principles,
    ...(linkedTexts.length
      ? {
          linked_principles: linkedTexts.map(
            ({ ref, artifact, version, markdown, approvedAt }) => ({
              ref,
              artifact,
              version,
              source: `dispatch://${ref.split("/")[2]}/artifact/${artifact}@v${version}`,
              markdown,
              approval: approvedAt === null ? "draft" : "approved",
              approved_at: approvedAt,
            })
          ),
        }
      : {}),
    ...(issueSpec && documents.length
      ? { issue_spec_review: issueSpecReview(issueSpec, documents) }
      : {}),
    always_ask: config.always_ask,
  };
  const revision = createHash("sha256")
    .update(
      JSON.stringify({
        format: 2,
        instructions: {
          ...instructions,
          ...(override?.text !== undefined && instructions.principles
            ? { principles: { text: override.text } }
            : {}),
        },
        learned_sources: [...documents, ...(linked?.documents ?? [])].map(
          ({ learnedSources }) => learnedSources
        ),
      })
    )
    .digest("hex");
  return { revision, receipt, instructions };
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
  authority: { seal: InstructionSeal; readCurrent: ReadDecisionRevisions },
  replay?: { asOf?: string; guidance: JudgeReplayGuidance }
) {
  const mode = effectiveMode(config, records, work.kind, work.project);
  if (mode === "off") return mode;
  if (!judged || !materialized) return "shadow";
  const { seal, readCurrent } = authority;
  if (seal.instructions_revision !== judged || (seal.guidance_revision ?? judged) !== materialized)
    throw new JudgeInstructionsChanged("The saved seal does not match the instructions read");
  const { revision } = await readJudgeInstructions(
    config,
    work.project,
    records,
    replay?.asOf,
    scope,
    work,
    replay?.guidance,
    true
  );
  if (!(await instructionSealMatches(seal, revision, readCurrent)))
    throw new JudgeInstructionsChanged("The instructions changed after the first judgement");
  return work.mode === "shadow" ? "shadow" : mode;
}
