import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { basename, join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { outsideReads, prepareOwnerRun } from "../owner-runtime";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("owner-null-redirection-");
const transcript = (command: string) =>
  JSON.stringify({ type: "tool_execution_start", toolName: "bash", args: { command } });

test("null-device redirection does not exempt real outside reads or other targets", async () => {
  for (const command of [
    "cat /private/label >/dev/null",
    "yq -r . /private/config 2>/dev/null",
    "cat /dev/null",
    "printf x >/dev/null-extra",
    "printf x >/dev/null/../private",
    "printf x >/dev/null; cat ../labels.json",
    "cat /private/label &>/dev/null",
    "cat /private/label &>>/dev/null",
    "cat < /private/label",
    "&>/private/label",
    "&>>/private/label",
    "< /private/label",
    "&>/dev/null cat /private/label",
    "&>/dev/null curl https://example.invalid",
  ])
    expect(
      await outsideReads(transcript(command), "/sealed/case", "/sealed/case/home")
    ).not.toHaveLength(0);
  expect(
    await outsideReads(transcript("cat /dev/null"), "/sealed/case", "/sealed/case/home")
  ).toContain("/dev/null");
  expect(
    await outsideReads(
      JSON.stringify({
        type: "tool_execution_start",
        toolName: "read",
        args: { path: "/dev/null" },
      }),
      "/sealed/case",
      "/sealed/case/home"
    )
  ).toEqual(["/dev/null"]);
});

test("standard output redirections to exactly /dev/null are harmless", async () => {
  for (const command of [
    "yq -r . packet.yaml >/dev/null",
    "yq -r . packet.yaml 2>/dev/null",
    "yq -r . packet.yaml >/dev/null 2>/dev/null",
    "printf x > '/dev/null'",
    "printf x >>/dev/null",
  ])
    expect(await outsideReads(transcript(command), "/sealed/case", "/sealed/case/home")).toEqual(
      []
    );
});

test.each([
  "yq -r . packet.yaml &>/dev/null",
  "yq -r . packet.yaml &>>/dev/null",
  "cat < /dev/null",
  "cat </dev/null",
  "&>/dev/null",
  "&>>/dev/null",
  "< /dev/null",
])("null-device redirection is harmless: %s", async (command) => {
  expect(await outsideReads(transcript(command), "/sealed/case", "/sealed/case/home")).toEqual([]);
});

test("the runtime re-audits a saved null-output answer without a new call and never reuses a real escape", async () => {
  const root = join(directory, "runtime"),
    modelsFile = join(root, "config/models.yml"),
    executable = join(root, "agent.js"),
    calls = join(root, "calls");
  const held =
    "VERDICT: LEAVE\nOPTIONS: []\nANSWER: This act requires its owner.\nACTION: none\nBASIS: packet";
  await Bun.write(modelsFile, "providers: {}\n");
  await Bun.write(
    executable,
    `#!${process.execPath}
import { appendFile } from 'node:fs/promises';
import { join } from 'node:path';
await appendFile(${JSON.stringify(calls)}, 'call\\n');
const config = await Bun.file(join(process.env.HOME,'.config/legion/owner-proxy.yaml')).json();
await Bun.write(config.ledger, [{kind:'start'},{kind:'judgement',verdict:'LEAVE'},{kind:'stop'}].map(JSON.stringify).join('\\n')+'\\n');
console.log(JSON.stringify({type:'message_end',message:{role:'assistant',model:'test-model',content:[{type:'text',text:${JSON.stringify(held)}}]}}));
`
  );
  await chmod(executable, 0o700);
  const runtime = await prepareOwnerRun({
    out: join(root, "out"),
    model: "model-gateway/test-model",
    omp: executable,
    modelsFile,
    yq: await yqFixture(root),
  });
  const trials = [
    ["null-output", "yq -r . packet.md >/dev/null 2>/dev/null", "test-model", 0],
    ["outside-read", "cat /private/label >/dev/null", "test-model", 1],
    ["missing-model", "yq -r . packet.md >/dev/null", null, 2],
    ["bad-ledger", "yq -r . packet.md >/dev/null", "test-model", 3],
    ["wrong-model", "yq -r . packet.md >/dev/null", "fallback-model", 4],
  ] as const;
  const stage = async ([caseId, command, model, expectedCalls]: (typeof trials)[number]) => {
    const request = await runtime.prepare("skill", caseId, 0, "Sealed request", [], []);
    const ledgerRows =
      caseId === "bad-ledger"
        ? [{ kind: "start" }, { kind: "stop" }]
        : [{ kind: "start" }, { kind: "judgement", verdict: "LEAVE" }, { kind: "stop" }];
    await Bun.write(
      join(request.directory, "ledger.jsonl"),
      `${ledgerRows.map((row) => JSON.stringify(row)).join("\n")}\n`
    );
    const cache = join(runtime.out, "judgements", basename(request.directory));
    for (const attempt of [1, 2, 3]) {
      await Bun.write(
        join(cache, `attempt-${attempt}.json`),
        JSON.stringify({
          text: held,
          model,
          latencyMs: 1,
          failure: "Out-of-packet access: /dev/null",
          attempts: attempt,
          violations: ["/dev/null"],
        })
      );
      await Bun.write(join(cache, `attempt-${attempt}.jsonl`), transcript(command));
    }
    return { caseId, cache, expectedCalls };
  };
  const staged = await Promise.all(trials.map(stage));
  for (const { caseId, cache, expectedCalls } of staged) {
    const result = await runtime.ask("skill", caseId, 0, "Sealed request", [], []);
    expect(result.failure).toBeNull();
    expect(result.text).toBe(held);
    expect(result.attempts).toBe(caseId === "null-output" ? 3 : 4);
    const callCount = (await Bun.file(calls).exists())
      ? (await Bun.file(calls).text()).trim().split("\n").length
      : 0;
    expect(callCount).toBe(expectedCalls);
    expect((await Bun.file(join(cache, "attempt-3.json")).json()).failure).toBe(
      "Out-of-packet access: /dev/null"
    );
    expect((await Bun.file(join(cache, "answer.json")).json()).attempts).toBe(result.attempts);
  }
});
