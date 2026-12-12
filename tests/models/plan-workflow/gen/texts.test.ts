import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { MODEL_DIR } from "./faults";
import { writeFiles } from "./plans";
import { expectCommitted } from "./testing";
import { renderTextModules } from "./texts";

const scratch = temporaryDirectories("plan-texts-");

test("every committed per-text module is the output of gen/texts.ts", async () => {
  const out = scratch();
  const written = (await writeFiles(out, renderTextModules())).sort();
  // Any text's module of a kind that a text ever had: a committed module that gen/texts.ts no longer writes fails.
  const perText =
    /^(?:family_data|(?:fast|deep|sim_deep|family_1232|corpus_INFRA_\d+_(?:normal|speed)|fixture_[a-z0-9_]+)_[a-z0-9]+)\.qnt$/;
  const committed = (await readdir(MODEL_DIR)).filter((f) => perText.test(f)).sort();
  expect(committed).toEqual(written);
  await expectCommitted(
    out,
    MODEL_DIR,
    written,
    "bun tests/models/plan-workflow/gen/texts.ts write"
  );
});
