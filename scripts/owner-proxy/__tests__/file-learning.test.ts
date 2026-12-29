import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { updatePrinciplesFile } from "../../../skills/owner-proxy/scripts/lib/learning-file.ts";

const prior = "- Measure before replacing a running service.";
const learned = "- Measure the error budget before replacing a running service.";
const original = `# Principles\n\n${prior}\n\n## Scope\n\nRecovery work.\n`;

test("reverting a learned replacement restores just the reviewed line", async () => {
  const dir = await mkdtemp(join(tmpdir(), "outside-checkout-principles-"));
  try {
    const file = join(dir, "principles.md");
    await writeFile(file, original);
    await updatePrinciplesFile(file, learned, prior);
    const changed = await readFile(file, "utf8");
    expect(changed).toBe(original.replace(prior, learned));
    await writeFile(file, changed.replace("Recovery work.", "Recovery and restart work."));
    await updatePrinciplesFile(file, learned, prior, true);
    await updatePrinciplesFile(file, learned, prior, true);
    expect(await readFile(file, "utf8")).toBe(
      original.replace("Recovery work.", "Recovery and restart work.")
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("a repeated add leaves one physical line and its revert restores the original file", async () => {
  const dir = await mkdtemp(join(tmpdir(), "outside-checkout-add-"));
  try {
    const file = join(dir, "principles.md");
    await writeFile(file, original);
    await updatePrinciplesFile(file, learned);
    await updatePrinciplesFile(file, learned);
    expect(await readFile(file, "utf8")).toBe(original.replace(prior, `${prior}\n${learned}`));
    await updatePrinciplesFile(file, learned, undefined, true);
    expect(await readFile(file, "utf8")).toBe(original);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
