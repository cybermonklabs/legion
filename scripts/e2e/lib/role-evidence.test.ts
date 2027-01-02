import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("role-evidence");
const session = "checker-session";
const title = { type: "title", title: "Fixture checker" };
const header = { type: "session", id: session };
const prompt = { type: "message", message: { role: "user", content: "Check the fixture." } };

function capture(entries: object[]) {
  const work = scratch();
  const source = join(work, "source.jsonl");
  const raw = `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`;
  writeFileSync(source, raw);
  const result = Bun.spawnSync([
    process.execPath,
    join(import.meta.dir, "role-evidence.ts"),
    "turns",
    source,
    session,
    work,
  ]);
  return { work, raw, result };
}

test("captures an exact session with its leading title and delivered prompt", () => {
  const { work, raw, result } = capture([title, header, prompt]);
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(readFileSync(join(work, `${session}.jsonl`), "utf8")).toBe(raw);
  expect(JSON.parse(readFileSync(join(work, `${session}.prompt.json`), "utf8"))).toEqual([prompt]);
});

test("a title does not authorize another session's header", () => {
  const { work, result } = capture([title, { ...header, id: "other-session" }, header, prompt]);
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(`does not identify launch session ${session}`);
  expect(existsSync(join(work, `${session}.jsonl`))).toBe(false);
});

test("capture requires the session header before the first delivered message", () => {
  const { work, result } = capture([title, prompt, header]);
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(`does not identify launch session ${session}`);
  expect(existsSync(join(work, `${session}.jsonl`))).toBe(false);
});

test("capture refuses a journal with no session header", () => {
  const { work, result } = capture([title, prompt]);
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(`does not identify launch session ${session}`);
  expect(existsSync(join(work, `${session}.jsonl`))).toBe(false);
});
