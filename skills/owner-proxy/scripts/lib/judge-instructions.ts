import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import type { Principles, ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import {
  requireDispatchReadAnswer,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import type { JudgeWork } from "./judge-work.ts";
import { timestampMicros } from "./timestamp.ts";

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
            throw new UnreadableJudgeFact(`The required principles file is missing at ${source}`);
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
        throw new UnreadableJudgeFact(`The required principles document was not found at ${name}`);
      }
      text = requireDispatchReadAnswer(
        name,
        result.code === 0
          ? { status: 200, body: result.stdout }
          : dispatchApiAnswer(result.code, result.stdout, result.stderr)
      );
    }
    if (typeof text !== "string" || !text.trim())
      throw new UnreadableJudgeFact(`The required principles are unreadable at ${name}`);
    return text;
  };
  return { source, text: work ? await withJudgeRead(config, work, name, read) : await read() };
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  records: ProxyEntry[],
  asOf?: string,
  work?: JudgeWork
): Promise<void> {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const cut = timestampMicros(asOf);
  const atCut = (entry: ProxyEntry) => {
    if (!asOf) return true;
    const time = timestampMicros(entry.at);
    return time !== undefined && cut !== undefined && time <= cut;
  };
  const retired = new Set(
    records
      .filter((entry) => entry.type === "principle_retired" && atCut(entry))
      .map((entry) => entry.principle_id)
  );
  const learned = records.filter(
    (entry) =>
      entry.type === "principle_line" &&
      (entry.project === undefined || entry.project === project) &&
      atCut(entry) &&
      !retired.has(entry.id)
  );
  const instructions = {
    skill: await Bun.file(join(import.meta.dir, "../../SKILL.md")).text(),
    mandatory_holds: await Bun.file(
      join(import.meta.dir, "../../references/never-decide.md")
    ).text(),
    instructions: local?.instructions ?? config.instructions,
    principles: override ? await principleText(override, config, asOf, work) : undefined,
    always_ask: config.always_ask,
    learned,
  };
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
}
