import { beforeAll, describe, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { compareEdit, type RecordedEdit } from "./recorded-edits.js";

const COMPARED = "../../envoy/internal/dispatch/docs/editcompare/testdata/";

function dataOf(name: string): string {
  return readFileSync(new URL(`${COMPARED}${name}`, import.meta.url), "utf8");
}

const OPERATIONS = ["replace", "insert", "delete", "move", "retype", "delete_row", "delete_column"];

const ruled: readonly string[] = JSON.parse(dataOf("ruled.json"));

const recorded: readonly (readonly [string, RecordedEdit])[] = dataOf("answers.jsonl")
  .trimEnd()
  .split("\n")
  .map((line): RecordedEdit => JSON.parse(line))
  .filter(({ ops }) => ops.every(({ op }) => ruled.includes(op) || !OPERATIONS.includes(op)))
  .map((edit) => [`${edit.ops.map(({ op }) => op).join(" ")}: ${edit.name}`, edit]);

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

describe.each(["whole", "named", "parts"] as const)("a recorded edit from %s blocks", (way) => {
  test.each(recorded)("%s", (_, edit) => compareEdit(text, edit, way));
});
