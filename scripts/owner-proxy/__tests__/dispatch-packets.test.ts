import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { writeDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";
import { prepareDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";

test("keeps the asked-for recommendation and the asker's later comment out of the first packet", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-packets-"));
  const item = {
    kind: "questions" as const,
    item: "dispatch://EXAMPLE-12/ask/ask-id",
    id: "ask-id",
    issue: "EXAMPLE-12",
    project: "EXAMPLE",
    revision: 1,
    arrived: "2026-04-01T01:00:00Z",
    documents: [],
  };
  const dir = await writeDispatchPackets(
    root,
    item,
    {
      subject: "Which launch setting?",
      evidence: [{ link: "dispatch://EXAMPLE-12", text: "A known fact" }],
    },
    {
      id: "ask-id",
      question: "Which launch setting?\nRecommendation: control-argument",
      author: { id: "asker" },
      options: [{ id: "option-id", label: "Apply", description: "control-recommendation" }],
    },
    [
      {
        id: "comment-id",
        ask_id: "ask-id",
        at: "2026-04-01T01:02:00Z",
        author: { id: "asker" },
        body: "control-comment",
      },
      {
        id: "other",
        ask_id: "a-different-ask",
        at: "2026-04-01T01:03:00Z",
        author: { id: "asker" },
        body: "other-item",
      },
    ]
  );
  const factsText = await readFile(join(dir, "facts.json"), "utf8");
  const argumentText = await readFile(join(dir, "argument.json"), "utf8");
  const facts = JSON.parse(factsText);
  expect(facts.facts.subject).toBe("Which launch setting?");
  expect(facts.withheld.map(({ id }: { id: string }) => id)).toEqual([
    "ask-id",
    "option-id",
    "comment-id",
  ]);
  for (const marker of ["control-argument", "control-recommendation", "control-comment"]) {
    expect(factsText).not.toContain(marker);
    expect(argumentText).toContain(marker);
  }
  expect(argumentText).not.toContain("other-item");
});

test("prepares a project-document question from the scoped row and its document comments", async () => {
  const artifact = "843b4aec-2804-42a5-9459-c60603000003";
  const ask = "843b4aec-2804-42a5-9459-c60603000001";
  const item = `dispatch://EXAMPLE/artifact/${artifact}/ask/${ask}`;
  const at = "2026-04-01T01:00:00Z";
  const cutoff = "2026-04-01T00:59:59.999Z";
  const owner = "ada@example.com";
  const documentPath = `/api/v1/artifacts/${artifact}`;
  const commentsPath = `${documentPath}/comments`;
  const paths: string[] = [];
  const verifiedCuts: string[] = [];
  let missingReceipt = false;
  let editDuringRead = false;
  let moved = false;
  const config = { owner: { email: owner } } as ProxyConfig;
  const work = {
    kind: "questions",
    item,
    project: "EXAMPLE",
    mode: "shadow",
    revision: null,
    arrived: at,
    free_at: at,
    entry_id: "found",
    reason: "new",
  } as const;
  const read = async (_config: ProxyConfig, path: string, asOf?: string) => {
    paths.push(path);
    const { pathname, searchParams } = new URL(path, "http://fixture");
    if (searchParams.has("as_of") && asOf === cutoff) {
      verifiedCuts.push(pathname);
      if (missingReceipt) return undefined;
    }
    switch (pathname) {
      case `/api/v1/asks/${ask}`:
        return {
          ask: {
            id: ask,
            artifact_id: artifact,
            issue_key: null,
            kind: "question",
            created_at: at,
            ...(moved && { edited_at: "2026-04-01T01:10:00Z" }),
            question: "Publish the project notes?\nRecommendation: withhold",
            author: { id: "writer" },
          },
        };
      case documentPath:
        return {
          id: artifact,
          project: "EXAMPLE",
          issue_key: null,
          name: "notes.md",
          versions: [{ number: searchParams.has("as_of") ? 2 : 3 }],
        };
      case `${documentPath}/versions/2`:
        expect(searchParams.get("as_of")).toBe(cutoff);
        return { number: 2, markdown: "A fixture markdown fact." };
      case commentsPath:
        if (searchParams.has("as_of")) {
          expect(searchParams.get("as_of")).toBe(cutoff);
          if (editDuringRead) moved = true;
          return [{ id: "early", author: { id: owner }, body: "An earlier owner fact." }];
        }
        return [
          {
            id: "late",
            author: { id: owner },
            at: "2026-04-01T01:01:00Z",
            body: "A later owner comment.",
          },
          {
            id: "late-asker",
            ask_id: ask,
            created_at: "2026-04-01T01:10:00Z",
            author: { id: "writer" },
            body: "A later asker argument.",
          },
        ];
      default:
        throw new Error(`unexpected ${path}`);
    }
  };
  const dir = await prepareDispatchPackets(work, config, read);
  const facts = await readFile(join(dir, "facts.json"), "utf8");
  const argument = await readFile(join(dir, "argument.json"), "utf8");
  expect(paths).toContain(commentsPath);
  expect(paths).toContain(`${documentPath}?as_of=${encodeURIComponent(cutoff)}`);
  expect(paths).toContain(`${commentsPath}?as_of=${encodeURIComponent(cutoff)}`);
  expect(verifiedCuts).toEqual([documentPath, `${documentPath}/versions/2`, commentsPath]);
  expect(JSON.parse(facts).item.evidence_at).toBe(cutoff);
  expect(facts).toContain("A fixture markdown fact.");
  expect(facts).toContain("An earlier owner fact.");
  expect(facts).not.toContain("A later owner comment.");
  expect(facts).not.toContain("A later asker argument.");
  expect(facts).not.toContain("Recommendation: withhold");
  expect(argument).toContain("Recommendation: withhold");
  expect(argument).toContain("A later asker argument.");
  missingReceipt = true;
  const unreadable = await prepareDispatchPackets(work, config, read);
  const denied = JSON.parse(await readFile(join(unreadable, "facts.json"), "utf8"));
  expect(denied.facts.cannotRead).toContain("did not confirm the evidence cutoff");
  expect(denied.facts.evidence).toEqual([]);
  await expect(
    prepareDispatchPackets({ ...work, revision: "2026-04-01T01:01:00Z" }, config, read)
  ).rejects.toThrow("revision moved");
  missingReceipt = false;
  editDuringRead = true;
  const result = await prepareDispatchPackets(work, config, read).catch((error: unknown) => error);
  if (typeof result === "string") await rm(result, { recursive: true, force: true });
  expect(moved).toBe(true);
  expect(result).toMatchObject({ message: expect.stringContaining("revision moved") });
});
