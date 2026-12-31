import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { activePrincipleLines } from "./active-principles.ts";
import { captureCommand, dispatchApiAnswer, getOk } from "./commands.ts";
import { effectiveMode, type Principles, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { type RepositoryPrinciplesScope, readRepositoryPrinciples } from "./judge-architecture.ts";
import type { JudgeJob } from "./judge-work.ts";
import { timestampMicros } from "./timestamp.ts";

const hash = (text: string) => createHash("sha256").update(text).digest("hex");
const DOCUMENT_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/u;

async function bundledInstructions(path: string) {
  const source = `skills/owner-proxy/${path}`;
  const text = await Bun.file(join(import.meta.dir, "../..", path)).text();
  return { text, provenance: { source, head: hash(text) } };
}

async function documentPrinciples(source: string, cut?: string) {
  const ref =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/(?:artifact\/([^/@?#]+)|spec))?(?:@v([1-9]\d*))?$/u.exec(
      source
    );
  const owner = ref?.[1];
  const reference = ref?.[2] && decodeURIComponent(ref[2]);
  const pinned = ref?.[3];
  if (!owner || (!reference && !owner.includes("-"))) {
    throw new Error(`Invalid Dispatch principles document reference: ${source}`);
  }
  const request = async (path: string) => {
    const target = cut ? `${path}?as_of=${encodeURIComponent(cut)}` : path;
    const result = await captureCommand(["dispatch", "api", "--path", target], {
      timeoutMs: 45_000,
    });
    return dispatchApiAnswer(result.code, result.stdout, result.stderr);
  };
  const get = (path: string) => getOk(request, path);
  const issue = owner.includes("-");
  const root = `/api/v1/${issue ? "issues" : "projects"}/${owner}`;
  let artifact: string;
  if (!reference) {
    artifact = stringField(await get(root), "primary_artifact_id");
  } else {
    const path = `${root}/artifacts/${encodeURIComponent(reference)}`;
    if (!DOCUMENT_ID.test(reference)) {
      artifact = stringField(await get(path), "id");
    } else {
      const scoped = await request(path);
      if (scoped.status === 200 && field(scoped.body, "slug") === reference) {
        artifact = stringField(scoped.body, "id");
      } else {
        if (![200, 400, 404].includes(scoped.status))
          throw new Error(`${path} answered ${scoped.status}`);
        const identified = await get(`/api/v1/artifacts/${reference}`);
        const ownsDocument = issue
          ? field(identified, "issue_key") === owner
          : field(identified, "project") === owner && field(identified, "issue_key") === null;
        artifact = ownsDocument && field(identified, "id") === reference ? reference : "";
      }
    }
  }
  if (!artifact) throw new Error(`No document ID for ${source}`);
  const route = `/api/v1/artifacts/${encodeURIComponent(artifact)}`;
  const snapshot = await get(pinned ? `${route}/versions/${pinned}` : `${route}/text`);
  const text = field(snapshot, "markdown");
  const version = field(snapshot, pinned ? "number" : "version");
  if (
    typeof text !== "string" ||
    (version !== null &&
      (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1)) ||
    (pinned !== undefined && version !== Number(pinned))
  ) {
    throw new Error(`Could not establish the document revision for ${source}`);
  }
  return { source, artifact, version, head: hash(text), text };
}

async function principleText(value: Principles, config: ProxyConfig, scope: string, cut?: string) {
  if (value.text !== undefined) {
    return {
      source: `${config.path}#${scope}principles.text`,
      version: config.changed_at,
      text: value.text,
    };
  }
  if (value.path !== undefined) {
    const source = resolve(dirname(config.path), value.path);
    const text = await Bun.file(source).text();
    return { source, head: hash(text), text };
  }
  return documentPrinciples(value.document, cut);
}

export async function readProjectRepository(
  config: ProxyConfig,
  project: string,
  read: DispatchRead = readAsDispatchOwner
): Promise<string | null> {
  const rows = await read(config, "/api/v1/projects");
  const matches = Array.isArray(rows) ? rows.filter((row) => field(row, "key") === project) : [];
  if (matches.length !== 1) {
    throw new Error(`Cannot establish the current repository mapping for project ${project}`);
  }
  const repository = field(matches[0], "default_repo");
  if (repository == null) return null;
  if (typeof repository !== "string" || !repository) {
    throw new Error(`Cannot read the current repository mapping for project ${project}`);
  }
  return repository;
}

export async function readJudgeInstructions(
  config: ProxyConfig,
  project: string,
  records: readonly ProxyEntry[],
  asOf?: string,
  scope?: RepositoryPrinciplesScope
) {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const cut = timestampMicros(asOf);
  if (asOf !== undefined && cut === undefined)
    throw new Error("The instructions need a valid evidence cut");
  const visible =
    cut === undefined
      ? records
      : records.filter((entry) => {
          const at = timestampMicros(entry.at);
          return at !== undefined && at <= cut;
        });
  const learned = activePrincipleLines(visible).filter(
    (entry) => entry.project === undefined || entry.project === project
  );
  const skill = await bundledInstructions("SKILL.md");
  const holds = await bundledInstructions("references/never-decide.md");
  const instructions = {
    skill: skill.text,
    mandatory_holds: holds.text,
    instructions: local?.instructions ?? config.instructions,
    principles: override
      ? await principleText(override, config, local?.principles ? `projects.${project}.` : "", asOf)
      : undefined,
    repository_principles: scope ? await readRepositoryPrinciples(scope, asOf) : undefined,
    always_ask: config.always_ask,
    learned,
  };
  const revision = hash(
    JSON.stringify({
      format: 2,
      instructions,
      source: `${config.path}#${local?.instructions === undefined ? "" : `projects.${project}.`}instructions`,
      version: config.changed_at,
      bundled: [skill.provenance, holds.provenance],
    })
  );
  return { instructions, revision };
}

export async function finalJudgeMode(
  config: ProxyConfig,
  work: JudgeJob["work"],
  records: readonly ProxyEntry[],
  judged: string | undefined,
  materialized: string | undefined,
  scope?: RepositoryPrinciplesScope
) {
  const { kind, project, mode: workMode } = work;
  const mode = effectiveMode(config, records, kind, project);
  if (mode !== "decide") return mode;
  if (workMode === "shadow" || !judged || judged !== materialized) return "shadow";
  try {
    const current = await readJudgeInstructions(config, project, records, undefined, scope);
    return current.revision === judged ? "decide" : "shadow";
  } catch {
    return "shadow";
  }
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  records: readonly ProxyEntry[],
  asOf?: string,
  scope?: RepositoryPrinciplesScope
): Promise<string> {
  const { instructions, revision } = await readJudgeInstructions(
    config,
    project,
    records,
    asOf,
    scope
  );
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
  return revision;
}
