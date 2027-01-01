import { expect, test } from "bun:test";
import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { hashVerdict, newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type DispatchLedgerDeps,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { appendVerdict } from "../../../skills/owner-proxy/scripts/lib/record.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";

const older = "2026-01-04";
const newer = "2026-01-05";
const arrived = `${older}T23:59:00.000Z`;
const later = `${newer}T00:01:00.000Z`;
const ask = "dispatch://FIRST-1/ask/843b4aec-2804-42a5-9459-c60603000001";
const pull = "https://github.com/example/service/pull/5";
const deployment = "https://github.com/example/service/actions/runs/40#environment-5";

test.each([
  ["approvals", ask, "mode_hold"],
  ["questions", ask, "principle_line"],
  ["code_owner_reviews", pull, "principle_retired"],
  ["deployments", deployment, "mode_hold"],
] as const)(
  "a %s final verdict waits for a sibling-day authority write",
  async (kind, item, type) => {
    const project = `AUTHORITY${crypto.randomUUID().slice(0, 8).toUpperCase()}`;
    const ref = `dispatch://${project}`;
    const olderName = `owner-proxy-record-${older}.md`;
    const newerName = `owner-proxy-record-${newer}.md`;
    const documents = new DispatchDocuments();
    const names = [olderName, newerName];
    documents.put(project, olderName, `# Owner proxy record ${older}\n\n`);
    documents.put(project, newerName, `# Owner proxy record ${newer}\n\n`);
    const reached = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const deps: DispatchLedgerDeps = {
      get: async (path) =>
        path === `/api/v1/projects/${project}/artifacts?unlinked=true`
          ? { status: 200, body: names.map((name) => ({ kind: "doc", name })) }
          : (documents.answer(path) ?? { status: 404, body: {} }),
      create: documents.artifact,
      async insert(edit) {
        if (edit.slug === slugOf(newerName)) {
          reached.resolve();
          await release.promise;
        }
        return documents.docEdit({ ...edit, project: edit.key });
      },
    };
    const ledger = openLedger(ref, { dispatch: deps });
    const sibling = openLedger(ref, { dispatch: deps });
    const session = "fixture-judge";
    const first = {
      verdict: "hold" as const,
      hold_reason: "The owner should decide.",
      evidence: [],
    };
    const subject = {
      kind,
      item,
      project: "FIRST",
      revision: "a".repeat(40),
      mode: "decide",
      arrived,
      session,
      judge_session: session,
      actor: session,
      instructions_revision: "f".repeat(64),
      verdict_before: first,
      verdict_before_at: arrived,
      verdict_before_hash: hashVerdict(first),
    };
    const sealed = newEntry({ ...subject, type: "verdict_before", at: arrived });
    await ledger.append(sealed);
    const originalPrinciple = newEntry({
      type: "principle_line",
      kind: "proxy",
      at: `${older}T23:58:00.000Z`,
      line: "Review changes before deploying.",
      session,
      actor: session,
    });
    if (type === "principle_retired") await sibling.append(originalPrinciple);
    const records = await ledger.readDays();
    const authority = newEntry({
      type,
      at: `${newer}T00:00:00.000Z`,
      session: "fixture-owner",
      actor: "fixture-owner",
      ...(type === "mode_hold"
        ? { kind, project: "FIRST" }
        : type === "principle_line"
          ? { kind: "proxy", line: "Review changes before deploying." }
          : { kind: "proxy", principle_id: originalPrinciple.id, reason: "owner_rejected" }),
    });
    const holding = sibling.append(authority);
    await Promise.race([reached.promise, holding]);
    const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
    const locks = join(state, "owner-proxy", "ledger-locks");
    await mkdir(locks, { recursive: true });
    const probe = Bun.spawnSync(["flock", "--nonblock", join(locks, `${project}.lock`), "true"]);
    const verdict = newEntry({ ...subject, ...first, type: "verdict", at: later, state: "final" });
    const deciding = appendVerdict(ledger, verdict, records);
    const settled = Promise.allSettled([holding, deciding]);
    try {
      if (probe.exitCode === 0) await Promise.allSettled([deciding]);
    } finally {
      release.resolve();
    }
    expect(await settled).toMatchObject([
      { status: "fulfilled", value: authority },
      {
        status: "rejected",
        reason: expect.objectContaining({
          message: "The owner proxy authority changed before recording the verdict",
        }),
      },
    ]);
    expect(probe.exitCode, probe.stderr.toString()).toBe(1);
    expect(await ledger.readDays(older, older)).toEqual(records);
  }
);
