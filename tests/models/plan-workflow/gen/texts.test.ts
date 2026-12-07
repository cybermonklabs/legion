import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { TEXTS } from "./families";
import { MODEL_DIR } from "./faults";
import { writeFiles } from "./plans";
import { expectCommitted, scratchDirectories } from "./testing";
import { CORPUS_PARTS, renderTextModules } from "./texts";

const scratch = scratchDirectories("plan-texts-");

test("every committed per-text module is the output of gen/texts.ts", async () => {
  const out = await scratch();
  const written = (await writeFiles(out, await renderTextModules())).sort();
  expect(written.length).toBe(TEXTS.length * (4 + CORPUS_PARTS.length));
  const texts = TEXTS.join("|");
  const perText = new RegExp(
    `^(?:fast|deep|sim_deep|family_1232|corpus_INFRA_\\d+_(?:normal|speed))_(?:${texts})\\.qnt$`
  );
  const committed = (await readdir(MODEL_DIR)).filter((f) => perText.test(f)).sort();
  expect(committed).toEqual(written);
  await expectCommitted(
    out,
    MODEL_DIR,
    written,
    "bun tests/models/plan-workflow/gen/texts.ts write"
  );
});
