import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { activePrincipleLines } from "./active-principles.ts";
import { captureCommand, dispatchApiAnswer, getOk } from "./commands.ts";
import type { Principles, ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";

const hash = (text: string) => createHash("sha256").update(text).digest("hex");

async function documentPrinciples(source: string, cut?: string) {
  const ref =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/(?:artifact\/([^/@?#]+)|spec))?(?:@v([1-9]\d*))?$/u.exec(
      source
    );
  const owner = ref?.[1];
  const slug = ref?.[2];
  const pinned = ref?.[3];
  if (!owner || (!slug && !owner.includes("-"))) {
    throw new Error(`Invalid Dispatch principles document reference: ${source}`);
  }
  const get = (path: string) =>
    getOk(
      async (target) => {
        const result = await captureCommand(["dispatch", "api", "--path", target], {
          timeoutMs: 45_000,
        });
        return dispatchApiAnswer(result.code, result.stdout, result.stderr);
      },
      cut ? `${path}?as_of=${encodeURIComponent(cut)}` : path
    );
  const scope = owner.includes("-") ? "issues" : "projects";
  const root = `/api/v1/${scope}/${owner}`;
  const artifact = slug
    ? stringField(
        await get(`${root}/artifacts/${encodeURIComponent(decodeURIComponent(slug))}`),
        "id"
      )
    : stringField(await get(root), "primary_artifact_id");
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

export async function readJudgeInstructions(
  config: ProxyConfig,
  project: string,
  records: readonly ProxyEntry[],
  asOf?: string
) {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const cut = asOf === undefined ? Infinity : Date.parse(asOf);
  if (Number.isNaN(cut)) throw new Error("The instructions need a valid evidence cut");
  const learned = activePrincipleLines(records, cut).filter(
    (entry) => entry.project === undefined || entry.project === project
  );
  const instructions = {
    skill: await Bun.file(join(import.meta.dir, "../../SKILL.md")).text(),
    mandatory_holds: await Bun.file(
      join(import.meta.dir, "../../references/never-decide.md")
    ).text(),
    instructions: local?.instructions ?? config.instructions,
    principles: override
      ? await principleText(override, config, local?.principles ? `projects.${project}.` : "", asOf)
      : undefined,
    always_ask: config.always_ask,
    learned,
  };
  const revision = hash(
    JSON.stringify({
      instructions,
      source: `${config.path}#${local?.instructions === undefined ? "" : `projects.${project}.`}instructions`,
      version: config.changed_at,
    })
  );
  return { instructions, revision };
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  records: readonly ProxyEntry[],
  asOf?: string
): Promise<string> {
  const { instructions, revision } = await readJudgeInstructions(config, project, records, asOf);
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
  return revision;
}
