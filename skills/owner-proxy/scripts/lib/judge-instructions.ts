import { writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { captureCommand } from "./commands.ts";
import type { Principles, ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";

async function principleText(value: Principles, path: string, cut?: string) {
  if (value.text !== undefined) return { source: `${path}#principles.text`, text: value.text };
  if (value.path !== undefined) {
    const source = resolve(dirname(path), value.path);
    return { source, text: await Bun.file(source).text() };
  }
  const args = ["dispatch", "doc-read", "--ref", value.document];
  if (cut) args.push("--as-of", cut);
  const result = await captureCommand(args, { timeoutMs: 45_000 });
  if (result.code !== 0) throw new Error(`Could not read ${value.document}`);
  return { source: value.document, text: result.stdout };
}

export async function writeJudgeInstructions(
  directory: string,
  config: ProxyConfig,
  project: string,
  records: ProxyEntry[],
  asOf?: string
): Promise<void> {
  const local = config.projects[project];
  const override = local?.principles ?? config.principles;
  const cut = asOf ? Date.parse(asOf) : Infinity;
  const retired = new Set(
    records
      .filter((entry) => entry.type === "principle_retired" && Date.parse(entry.at) <= cut)
      .map((entry) => entry.principle_id)
  );
  const learned = records.filter(
    (entry) =>
      entry.type === "principle_line" &&
      (entry.project === undefined || entry.project === project) &&
      Date.parse(entry.at) <= cut &&
      !retired.has(entry.id)
  );
  const instructions = {
    skill: await Bun.file(join(import.meta.dir, "../../SKILL.md")).text(),
    mandatory_holds: await Bun.file(
      join(import.meta.dir, "../../references/never-decide.md")
    ).text(),
    instructions: local?.instructions ?? config.instructions,
    principles: override ? await principleText(override, config.path, asOf) : undefined,
    always_ask: config.always_ask,
    learned,
  };
  await writeFile(join(directory, "instructions.json"), JSON.stringify(instructions), {
    mode: 0o600,
  });
}
