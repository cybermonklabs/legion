// The controls of the proof: the plug-in with one thing left out that it has to count. Each has to keep a result wrongly, or the proof that
// found none in the whole plug-in could not have found any.
import { cpSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";

type Edit = [file: string, was: string, is: string];
export const CONTROLS: Record<string, Edit[]> = {
  /** Nothing of the project's modules counts. */
  modules: [
    [
      "project.ts",
      "return { answer: key, unknown: strange ?? unknown };",
      'return { answer: "same", unknown: strange ?? unknown };',
    ],
  ],
  /** What a definition mentions doesn't count: only what ran, what acts when a module loads, and what is loaded late. */
  mentions: [
    [
      "project.ts",
      "=> [path, facts])),",
      "=> [path, { ...facts, functions: facts.functions.map((one) => ({ ...one, mentions: one.mentions.filter((name) => name.startsWith('import(')) })), statements: facts.statements.map((one) => ({ ...one, mentions: one.mentions.filter((name) => name.startsWith('import(')) })) }])),",
    ],
  ],
  /** What was read and is no module doesn't count. */
  data: [
    [
      "bun-test-plugin.ts",
      "  asked(path: string): unknown {\n",
      '  asked(path: string): unknown {\n    if (!isModule(path)) return [{ file: "package.json" }, this.of(join(ROOT, "package.json"))];\n',
    ],
    [
      "bun-test-plugin.ts",
      "          { files: [scratch, made], asked: [counts] },\n",
      "          { files: [scratch, made, ...readdirSync(ROOT).map((name) => join(ROOT, name))], asked: [counts] },\n",
    ],
  ],
};

/** Copies the plug-in to this directory, and leaves out there what the control leaves out; without one it is the whole plug-in. */
export function copyPlugin(to: string, control?: string): string {
  const from = join(import.meta.dir, "..");
  for (const name of readdirSync(from))
    if (/^[a-z-]+\.(?:ts|json)$/.test(name)) cpSync(join(from, name), join(to, name));
  symlinkSync(join(from, "node_modules"), join(to, "node_modules"));
  const edits = control === undefined ? [] : CONTROLS[control];
  if (!edits) throw new Error(`no control ${control}: ${Object.keys(CONTROLS).join(", ")}`);
  for (const [file, was, is] of edits) {
    const text = readFileSync(join(to, file), "utf8");
    if (text.split(was).length !== 2)
      throw new Error(
        `${file} has this text ${text.split(was).length - 1} times and not once: ${was}`
      );
    writeFileSync(
      join(to, file),
      text.replace(was, () => is)
    );
  }
  return join(to, "bun-test-plugin.ts");
}
