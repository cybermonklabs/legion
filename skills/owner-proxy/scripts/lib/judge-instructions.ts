import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import type { Principles, ProxyConfig } from "./config.ts";
import { UnreadableDispatchFact } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { type JudgeArchitectureSource, readRepositoryArchitecture } from "./judge-architecture.ts";
import { requireDispatchReadAnswer, withJudgeRead } from "./judge-read-failures.ts";
import { type JudgeReplayGuidance, readJudgeSpecGuidance } from "./judge-spec-guidance.ts";
import type { JudgeWork } from "./judge-work.ts";

async function principleText(
  value: Principles,
  config: ProxyConfig,
  cut?: string,
  work?: JudgeWork
) {
  if (value.text !== undefined)
    return { source: `${config.path}#principles.text`, text: value.text };
  const source =
    value.path !== undefined ? resolve(dirname(config.path), value.path) : value.document;
  const name = value.document !== undefined && cut ? `${source} as of ${cut}` : source;
  const read = async () => {
    let text: unknown;
    if (value.path !== undefined) {
      text = await Bun.file(source)
        .text()
        .catch((error: NodeJS.ErrnoException) => {
          if (error.code === "ENOENT")
            throw new UnreadableDispatchFact(
              `The required principles file is missing at ${source}`
            );
          throw error;
        });
    } else {
      const args = ["dispatch", "doc-read", "--ref", source];
      if (cut) args.push("--as-of", cut);
      const result = await captureCommand(args, { timeoutMs: 45_000 });
      if (
        result.code === 1 &&
        /^document "[^\r\n]*" not found by slug; this (?:issue|project)'s /m.test(result.stdout)
      ) {
        throw new UnreadableDispatchFact(
          `The required principles document was not found at ${name}`
        );
      }
      text = requireDispatchReadAnswer(
        name,
        result.code === 0
          ? { status: 200, body: result.stdout }
          : dispatchApiAnswer(result.code, result.stdout, result.stderr)
      );
    }
    if (typeof text !== "string" || !text.trim())
      throw new UnreadableDispatchFact(`The required principles are unreadable at ${name}`);
    return text;
  };
  return { source, text: work ? await withJudgeRead(config, work, name, read) : await read() };
}

export interface JudgeGuidanceReceipt {
  missing_approved_specs?: string[];
  missing_architecture?: string;
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  _records: ProxyEntry[],
  asOf?: string,
  work?: JudgeWork,
  replayGuidance?: JudgeReplayGuidance,
  repository?: JudgeArchitectureSource
): Promise<JudgeGuidanceReceipt> {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const { documents, missing } = await readJudgeSpecGuidance(config, project, {
    guidanceAt: replayGuidance?.guidanceAt ?? asOf ?? new Date().toISOString(),
    work,
    replayPins: replayGuidance?.replayPins,
  });
  const readArchitecture = () => repository ? readRepositoryArchitecture(repository) : Promise.resolve([]);
  const architecture = documents.length || !repository
    ? []
    : work
      ? await withJudgeRead(config, work, `ARCHITECTURE.md in ${repository.repo}`, readArchitecture)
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
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
  return receipt;
}
