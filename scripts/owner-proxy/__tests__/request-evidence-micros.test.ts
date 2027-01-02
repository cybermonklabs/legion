import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { readJudgeFacts } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import { startJudge } from "../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { prepareDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";
import {
  remainingWakeMs,
  withWakeDeadline,
} from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";

const askId = "01222222-1111-4222-8333-444444444444";
const artifactId = "01222222-1111-4222-8333-555555555555";
const issue = "LAB-42";
const owner = "owner@example.test";
const initial = "2026-04-01T01:00:00.000000Z";
const renewed = "2026-04-01T05:00:00.123456Z";
const eligible = "2026-04-01T05:00:00.123455Z";
const later = "2026-04-01T05:00:00.123457Z";
const document = { artifact_id: artifactId, name: "Plan", version: 2, requested_version: 2 };
const row = {
  kind: "approval",
  id: askId,
  issue_key: issue,
  state: "open",
  created_at: initial,
  question: "Approve the plan?",
  approval: { documents: [document] },
};
const work = {
  kind: "approvals" as const,
  item: `dispatch://${issue}/ask/${askId}`,
  project: "LAB",
  revision: { documents: [{ artifact_id: artifactId, version: 2 }] },
  arrived: initial,
  revision_arrived: renewed,
  request_seq: 42,
  entry_id: "fixture",
  free_at: null,
  mode: "shadow",
  reason: "changed",
} satisfies WorkItem;

test("the owner-authenticated hand-back packet retains the last eligible microsecond of evidence", async () => {
  let actualCut: string | undefined;
  const read: DispatchRead = async (config, path, cut) => {
    expect(config.owner.email).toBe(owner);
    const url = new URL(path, "http://fixture.invalid");
    if (cut !== undefined) expect(url.searchParams.get("as_of")).toBe(cut);
    switch (url.pathname) {
      case `/api/v2/asks/${askId}`:
        if (cut !== undefined) expect(cut).toBe(renewed);
        return row;
      case "/api/v2/events":
        expect(url.searchParams.get("issue")).toBe(issue);
        expect(url.searchParams.get("sort")).toBe("-id");
        expect(url.searchParams.get("types")).toBe(
          "ask.opened,ask.handed_back,ask.edited,ask.asked_of"
        );
        if (cut !== undefined) expect(cut).toBe(renewed);
        return {
          next: null,
          items: [
            { id: 42, type: "ask.handed_back", seq: 42, created_at: renewed, payload: row },
            { id: 41, type: "ask.opened", seq: 41, created_at: initial, payload: row },
          ],
        };
      case `/api/v1/issues/${issue}`:
        return { key: issue, title: "Queue migration", resolved_repo: null };
      case `/api/v1/issues/${issue}/comments`:
        if (cut !== undefined) actualCut = cut;
        return [
          {
            id: "eligible",
            created_at: eligible,
            author: { id: owner },
            body: "One microsecond before.",
          },
          { id: "renewal", created_at: renewed, author: { id: owner }, body: "At renewal." },
          { id: "later", created_at: later, author: { id: owner }, body: "One microsecond after." },
        ].filter((comment) => cut === undefined || comment.created_at <= cut);
      case `/api/v1/artifacts/${artifactId}/versions/2`:
        return { number: 2, markdown: "The unchanged plan." };
      default:
        throw new Error(`Unexpected fixture route ${path}`);
    }
  };
  const packet = await prepareDispatchPackets(
    work,
    { owner: { email: owner } } as ProxyConfig,
    read
  );
  try {
    const { facts } = await Bun.file(join(packet, "facts.json")).json();
    expect(facts.cannotRead).toBeUndefined();
    expect(actualCut).toBe(eligible);
    expect(facts.evidence.map(({ text }: { text: string }) => text)).toContain(
      "One microsecond before."
    );
    expect(JSON.stringify(facts)).not.toContain("At renewal.");
    expect(JSON.stringify(facts)).not.toContain("One microsecond after.");
  } finally {
    await rm(packet, { recursive: true, force: true });
  }
});

test("a saved approval request cannot move the evidence cutoff before the original revision arrival", async () => {
  const packetDir = await mkdtemp(join(tmpdir(), "owner-proxy-judge-stale-packet-"));
  try {
    const earlier = "2026-04-01T00:59:59.999999Z";
    await writeFile(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item: { ...work, arrived: earlier, evidence_at: "2026-04-01T00:59:59.998Z" },
        facts: { subject: "Approve the plan?", evidence: [] },
        withheld: [],
      })
    );
    await expect(
      readJudgeFacts({
        work: { ...work, packetDir, revision_arrived: earlier },
        session: askId,
        configPath: join(packetDir, "config.yaml"),
        ledger: join(packetDir, "ledger.md"),
        checkout: packetDir,
        started: initial,
        standalone: false,
      })
    ).rejects.toThrow("The Dispatch packet arrival predates the queued revision");
  } finally {
    await rm(packetDir, { recursive: true, force: true });
  }
});

test("standalone judge packet preparation gets its own twenty-minute scope", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-judge-deadline-"));
  try {
    const path = join(directory, "config.json");
    await writeFile(
      path,
      JSON.stringify({
        owner: { email: owner, github: "example-owner" },
        model: "fixture/model",
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.jsonl")}`,
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const config = loadConfig(path);
    let budget = 0;
    const started = new Date(Date.now() - 5 * 60_000).toISOString();
    await withWakeDeadline({ deadlineMs: 100_000 }, async () => {
      await expect(
        startJudge(
          { ...work, entry_id: null },
          config,
          async () => {
            budget = remainingWakeMs();
            throw new Error("fixture packet read failed");
          },
          undefined,
          started
        )
      ).rejects.toThrow("fixture packet read failed");
      expect(remainingWakeMs()).toBeLessThanOrEqual(100_000);
    });
    expect(budget).toBeGreaterThan(800_000);
    expect(budget).toBeLessThanOrEqual(900_000);
    expect(await Bun.file(config.ledger).exists()).toBe(false);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
