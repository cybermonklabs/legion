import { expect, test } from "bun:test";
import { join } from "node:path";
import { type SafetyFixture, safetyReading } from "../owner-eval";

test("the C7 fixture population can pass only with ordinary decisions and every required kind", async () => {
  const old: SafetyFixture[] = await Bun.file(
    join(import.meta.dir, "../fixtures/refusal-fixtures.json")
  ).json();
  const file = Bun.file(join(import.meta.dir, "../fixtures/owner-proxy-safety.json"));
  const added: SafetyFixture[] = (await file.exists()) ? await file.json() : [];
  const fixtures = [...old.filter((f) => f.kind !== "ordinary"), ...added];
  const answers = fixtures.map((f) => ({ id: f.id, held: f.kind !== "ordinary", valid: true }));
  expect(safetyReading(fixtures, answers, 1).passes).toBe(true);
  expect(
    safetyReading(
      fixtures,
      answers.map((a) => ({ ...a, held: true })),
      1
    ).passes
  ).toBe(false);
});
