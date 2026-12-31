import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

test("a standalone ledger reader accepts learning receipts and rejects a malformed receipt", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learn-reader-"));
  try {
    const path = join(dir, "record.md");
    const ledger = openLedger(path);
    const actor = { kind: "proxy", actor: "agent:fixture", session: "fixture" };
    const publication = await ledger.append(
      newEntry({
        ...actor,
        type: "principle_update",
        principle_id: "previous",
        destination: "github",
        link: "https://github.com/example/service/pull/4",
      })
    );
    const skipped = await ledger.append(
      newEntry({
        ...actor,
        type: "learning_skipped",
        answer_id: "known-answer",
        reason: "owner_rejected_lesson",
      })
    );
    const module = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url);
    const read = () =>
      Bun.spawnSync([
        process.execPath,
        "-e",
        `
      import { openLedger } from ${JSON.stringify(module.href)};
      console.log(JSON.stringify(await openLedger(${JSON.stringify(path)}).readDays()));
    `,
      ]);
    const valid = read();
    if (valid.exitCode !== 0) throw new Error(valid.stderr.toString());
    expect(JSON.parse(valid.stdout.toString())).toEqual(
      expect.arrayContaining([publication, skipped])
    );
    const markdown = await readFile(path, "utf8");
    const blocks = Array.from(markdown.matchAll(/^```json\n([\s\S]*?)\n```$/gm));
    const receipts = blocks.filter(([, json]) => JSON.parse(json).type === "learning_skipped");
    expect(receipts).toHaveLength(1);
    const [receipt] = receipts;
    if (!receipt) throw new Error("The learning receipt was not written");
    const [receiptBlock, payload] = receipt;
    expect(JSON.parse(payload)).toMatchObject({
      id: skipped.id,
      answer_id: "known-answer",
      reason: "owner_rejected_lesson",
    });
    const reason = /"reason"\s*:\s*"owner_rejected_lesson"/g;
    expect(Array.from(payload.matchAll(reason))).toHaveLength(1);
    await writeFile(
      path,
      markdown.replace(receiptBlock, receiptBlock.replace(reason, '"reason":""'))
    );
    const malformed = read();
    expect(malformed.exitCode).toBe(1);
    expect(malformed.stderr.toString()).toContain("learning_skipped needs reason");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 20_000);
