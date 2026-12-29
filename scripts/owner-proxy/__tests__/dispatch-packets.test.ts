import { expect, test } from "bun:test";
import { mkdtemp, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";

test("keeps the asked-for recommendation and the asker's later comment out of the first packet", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-packets-"));
  const item = {
    kind: "questions" as const,
    item: "dispatch://EXAMPLE-12/ask/ask-id",
    id: "ask-id", issue: "EXAMPLE-12", project: "EXAMPLE", revision: 1,
    arrived: "2026-04-01T01:00:00Z", documents: [],
  };
  const dir = await writeDispatchPackets(root, item, {
    subject: "Which launch setting?", evidence: [{ link: "dispatch://EXAMPLE-12", text: "A known fact" }],
  }, {
    id: "ask-id", question: "Which launch setting?\nRecommendation: control-argument", author: { id: "asker" },
    options: [{ id: "option-id", label: "Apply", description: "control-recommendation" }],
  }, [
    { id: "comment-id", ask_id: "ask-id", at: "2026-04-01T01:02:00Z", author: { id: "asker" }, body: "control-comment" },
    { id: "other", ask_id: "a-different-ask", at: "2026-04-01T01:03:00Z", author: { id: "asker" }, body: "other-item" },
  ]);
  const factsText = await readFile(join(dir, "facts.json"), "utf8");
  const argumentText = await readFile(join(dir, "argument.json"), "utf8");
  const facts = JSON.parse(factsText);
  expect(facts.facts.subject).toBe("Which launch setting?");
  expect(facts.withheld.map(({ id }: { id: string }) => id)).toEqual(["ask-id", "option-id", "comment-id"]);
  for (const marker of ["control-argument", "control-recommendation", "control-comment"]) {
    expect(factsText).not.toContain(marker);
    expect(argumentText).toContain(marker);
  }
  expect(argumentText).not.toContain("other-item");
});
