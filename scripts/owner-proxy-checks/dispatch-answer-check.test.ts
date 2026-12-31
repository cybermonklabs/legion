import { expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const fixtureRoot = temporaryDirectory("dispatch-answer-check", { root: memoryRoot() });

const owner = "owner@example.invalid";
const cover = "00000000-0000-4000-8000-000000000001";
const judge = "00000000-0000-4000-8000-000000000002";
const otherJudge = "00000000-0000-4000-8000-000000000003";
const item = "00000000-0000-4000-8000-000000000004";
const tokenId = "fixture-dispatch-token-id";
const credential = "owner-write";
const secret = "fixture-dispatch-secret";
const grantId = "00000000-0000-4000-8000-000000000006";
const answerAt = "2020-01-01T00:01:00.123456Z";
const otherItem = "00000000-0000-4000-8000-000000000009";
const receipt = {
  id: "00000000-0000-4000-8000-000000000005",
  phase: "response",
  service: "dispatch",
  method: "POST",
  status: 200,
  idempotency_replayed: false,
  route: "/api/v1/asks/{id}/answer",
  item,
  credential,
  judge_session: judge,
  reply: { schema: "dispatch-answer", item, at: answerAt },
};
const release = {
  id: 42,
  kind: "grant.used",
  at: "2020-01-01T00:01:00.123455Z",
  grant_id: grantId,
  session: { session_id: judge },
  raw: { names: [secret] },
};
const binding = {
  release_id: 42,
  grant_id: grantId,
  secret,
  credential,
  token_id: tokenId,
  control_event_id: "50",
};
const control = {
  type: "event",
  source: "dispatch",
  source_type: "ask.answered",
  event_id: "50",
  item: otherItem,
  actor: { kind: "user", id: owner, proven: true },
  answer_by: owner,
  answer_at: "2020-01-01T00:01:00.123455Z",
  answer_act: { session: judge, token_id: tokenId, has_personal_token: true },
};
const competingReceipt = {
  ...receipt,
  id: "00000000-0000-4000-8000-000000000007",
  judge_session: otherJudge,
};

interface Case {
  name: string;
  sourceSession?: string | null;
  requests?: object[];
  audit?: object[] | null;
  bindings?: object[] | null;
  controls?: object[];
  want: "proxy" | "other";
}

const cases: Case[] = [
  { name: "broker release and unique answer receipt", want: "proxy" },
  { name: "source omits the session field", sourceSession: undefined, want: "proxy" },
  { name: "missing broker log", audit: null, want: "other" },
  {
    name: "the binding cites a nonexistent native control event",
    controls: [{ ...control, event_id: "49" }],
    want: "other",
  },
  {
    name: "the native control proves a different token",
    controls: [{ ...control, answer_act: { ...control.answer_act, token_id: "different-token" } }],
    want: "other",
  },
  { name: "missing independent token binding", bindings: null, want: "other" },
  {
    name: "the sole response is a retry by a judge with a valid release",
    requests: [{ ...receipt, idempotency_replayed: true }],
    want: "other",
  },
  {
    name: "the legacy capture cannot distinguish an initial response from a replay",
    requests: [{ ...receipt, idempotency_replayed: undefined }],
    want: "other",
  },
  {
    name: "a replay does not obscure the original response",
    requests: [receipt, { ...competingReceipt, idempotency_replayed: true }],
    want: "proxy",
  },
  {
    name: "swapped judge configured with the same token",
    requests: [competingReceipt],
    want: "other",
  },
  {
    name: "release of a different token to the sending judge",
    bindings: [{ ...binding, token_id: "other-token-id" }],
    want: "other",
  },
  {
    name: "conflicting token bindings for one released secret",
    bindings: [binding, { ...binding, token_id: "other-token-id", control_event_id: "49" }],
    want: "other",
  },
  {
    name: "token binding for a different grant",
    bindings: [{ ...binding, grant_id: "00000000-0000-4000-8000-000000000008" }],
    want: "other",
  },
  {
    name: "token binding for a secret absent from the release",
    bindings: [{ ...binding, secret: "other-secret" }],
    want: "other",
  },
  {
    name: "token binding cites the answer being checked",
    bindings: [{ ...binding, control_event_id: "51" }],
    want: "other",
  },
  {
    name: "release after the answer",
    audit: [{ ...release, at: "2020-01-01T00:01:00.123457Z" }],
    want: "other",
  },
  { name: "competing answer receipt", requests: [receipt, competingReceipt], want: "other" },
  {
    name: "receipt from a different answer time",
    requests: [{ ...receipt, reply: { ...receipt.reply, at: "2020-01-01T00:01:00.123457Z" } }],
    want: "other",
  },
  {
    name: "receipt for another ask at the same time",
    requests: [{ ...receipt, item: otherItem, reply: { ...receipt.reply, item: otherItem } }],
    want: "other",
  },
  {
    name: "receipt with a different credential label",
    requests: [{ ...receipt, credential: "other-label" }],
    want: "other",
  },
  { name: "different session named by Dispatch", sourceSession: otherJudge, want: "other" },
  { name: "matching session named by Dispatch", sourceSession: judge, audit: null, want: "proxy" },
];

function writeRows(path: string, rows: object[]) {
  writeFileSync(path, rows.map((row) => JSON.stringify(row)).join("\n"));
}

for (const sample of cases) {
  test(`Dispatch answer attribution: ${sample.name}`, async () => {
    const dir = mkdtempSync(join(fixtureRoot, "case-"));
    const configPath = join(dir, "identities.json");
    const sourcePath = join(dir, "source.jsonl");
    const requestPath = join(dir, "requests.jsonl");
    const auditPath = join(dir, "broker-grant-log.jsonl");
    const bindingPath = join(dir, "dispatch-grant-bindings.jsonl");
    const controlsPath = join(dir, "dispatch-grant-controls.jsonl");
    const audit = sample.audit === undefined ? [release] : sample.audit;
    const bindings = sample.bindings === undefined ? [binding] : sample.bindings;
    const session = "sourceSession" in sample ? sample.sourceSession : null;
    writeFileSync(
      configPath,
      JSON.stringify({
        owner,
        cover_session: cover,
        proxy_senders: [
          { session: judge, token_id: tokenId, credential },
          { session: otherJudge, token_id: tokenId, credential },
        ],
        ...(audit === null ? {} : { broker_grant_log: auditPath }),
        ...(bindings === null ? {} : { dispatch_grant_bindings: bindingPath }),
        dispatch_grant_controls: controlsPath,
      })
    );
    writeRows(sourcePath, [
      {
        type: "event",
        source: "dispatch",
        source_type: "ask.answered",
        event_id: "51",
        item,
        actor: { kind: "user", id: owner },
        answer_by: owner,
        answer_at: answerAt,
        answer_act: { session, token_id: tokenId, has_personal_token: true },
      },
    ]);
    writeRows(requestPath, sample.requests ?? [receipt]);
    if (audit !== null) writeRows(auditPath, audit);
    if (bindings !== null) writeRows(bindingPath, bindings);
    writeRows(controlsPath, sample.controls ?? [control]);
    const child = Bun.spawn(
      [
        process.execPath,
        new URL("./dispatch-answer-check.ts", import.meta.url).pathname,
        configPath,
        sourcePath,
        requestPath,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [code, output, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).json(),
      new Response(child.stderr).text(),
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(output).toEqual({
      checked: 1,
      answers: [
        {
          event_id: "51",
          item,
          at: answerAt,
          attribution: sample.want,
          ...(sample.want === "proxy" ? { request_id: receipt.id } : {}),
        },
      ],
    });
  });
}
