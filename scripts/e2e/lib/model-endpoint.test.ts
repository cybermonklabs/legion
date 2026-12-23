import { afterAll, expect, test } from "bun:test";
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// model_key_preflight against an endpoint shaped like the LiteLLM proxy the proofs' gateway is:
// /v1/models refuses a call with no key and answers one with the key, and the key's metadata is
// at /key/info (LiteLLM mounts its key management routes at the root, not under /v1, so
// /v1/key/info is not found). The preflight must name the key's alias there, which is the run's
// only record of which key the endpoint saw.
const lib = import.meta.dir;
const dir = temporaryDirectory("model-endpoint-test");
const key = "sk-gateway-test";
const server = Bun.serve({
  port: 0,
  hostname: "127.0.0.1",
  fetch(request) {
    const path = new URL(request.url).pathname;
    const keyed = request.headers.get("x-api-key") === key;
    if (path.startsWith("/turn/")) return turnAnswer(path, request);
    if (path === "/v1/models") {
      return keyed
        ? Response.json({ data: [{ id: "claude-opus-5-5" }] })
        : new Response("", { status: 401 });
    }
    if (path === "/key/info") {
      return keyed
        ? Response.json({
            key: "hashed",
            info: { key_alias: "legion-infra" },
            key_alias: "legion-infra",
          })
        : new Response("", { status: 401 });
    }
    return new Response("not found", { status: 404 });
  },
});
afterAll(() => {
  server.stop(true);
}, 200_000);

test("the preflight names the key's alias from a LiteLLM proxy's /key/info", async () => {
  const keyFile = join(dir, "key");
  writeFileSync(keyFile, key, { mode: 0o600 });
  // An async spawn: a synchronous one would block the server above, in this same process.
  const run = Bun.spawn(
    [
      "bash",
      "-c",
      `set -Eeuo pipefail
fail() { echo "FAIL: $*"; exit 1; }
note() { echo "note: $*"; }
source "$1/model-endpoint.sh"
model_key_preflight "$2" "$3" "$4/header" "the key file"`,
      "_",
      lib,
      `http://127.0.0.1:${server.port}`,
      keyFile,
      dir,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
    run.exited,
  ]);
  const output = stdout + stderr;
  expect(exitCode).toBe(0);
  expect(output).toContain("the model key is legion-infra");
});

// responses_turn_preflight against an OpenAI Responses-compatible endpoint, one base for each
// answer, /turn/<answer>/v1: `completed` answers a completed turn; `models-refused` and
// `responses-refused` refuse that call with a body quoting a credential, as an endpoint's refusal
// may quote the key it was sent; `no-assistant` answers a completed result with no assistant
// message. The preflight must keep each body in its evidence and print none of it.
const turnModel = "gpt-test";
const quoted = "sk-quoted-credential-SENTINEL";
const assistantText = "ready-assistant-text-SENTINEL";

function turnAnswer(path: string, request: Request): Response {
  const [answer, call] = path.slice("/turn/".length).split("/v1/");
  const keyed = request.headers.get("authorization") === `Bearer ${key}`;
  if (!keyed || answer === `${call}-refused`) {
    const message = `Incorrect API key provided: ${quoted}`;
    return Response.json({ error: { message } }, { status: 401 });
  }
  if (call === "models") return Response.json({ data: [{ id: turnModel }] });
  const text = { type: "output_text", text: assistantText };
  const output =
    answer === "no-assistant"
      ? [{ type: "reasoning", summary: [{ type: "summary_text", text: quoted }] }]
      : [{ type: "message", role: "assistant", content: [text] }];
  return Response.json({ id: "resp_test", status: "completed", error: null, output });
}

/** responses_turn_preflight against the base of ANSWER, with the header file its caller writes. */
async function turnPreflight(answer: string) {
  const base = `http://127.0.0.1:${server.port}/turn/${answer}/v1`;
  const header = join(dir, `${answer}.header`);
  const evidence = join(dir, answer);
  writeFileSync(header, `Authorization: Bearer ${key}\n`, { mode: 0o600 });
  // An async spawn: a synchronous one would block the server above, in this same process.
  const run = Bun.spawn(
    [
      "bash",
      "-c",
      `set -Eeuo pipefail
fail() { echo "FAIL: $*"; exit 1; }
note() { echo "note: $*"; }
source "$1/model-endpoint.sh"
responses_turn_preflight "$2" "$3" "$4" "$5"`,
      "_",
      lib,
      base,
      header,
      turnModel,
      evidence,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
    run.exited,
  ]);
  return { output: stdout + stderr, exitCode, base, header, evidence };
}

const refusedCalls = [
  ["models", "GET"],
  ["responses", "POST"],
] as const;
for (const [call, method] of refusedCalls) {
  test(`a refusal of ${call} quoting a credential fails, printing none of it`, async () => {
    const run = await turnPreflight(`${call}-refused`);
    const body = join(run.evidence, `${call}.body`);
    expect(run.exitCode).toBe(1);
    expect(run.output).toContain(`${method} ${run.base}/${call} answered 401`);
    expect(run.output).toContain(body);
    expect(run.output).not.toContain(quoted);
    expect(run.output).not.toContain("Incorrect API key");
    expect(readFileSync(join(run.evidence, `${call}.status`), "utf8")).toBe("401\n");
    expect(readFileSync(body, "utf8")).toContain(quoted);
    expect(statSync(body).mode & 0o777).toBe(0o600);
    expect(existsSync(run.header)).toBe(false);
  });
}

test("a completed turn passes, and its note quotes no assistant text", async () => {
  const run = await turnPreflight("completed");
  expect(run.exitCode).toBe(0);
  expect(run.output).toContain(`gives the key a turn of ${turnModel}`);
  expect(run.output).toContain("completed");
  expect(run.output).not.toContain(assistantText);
  expect(readFileSync(join(run.evidence, "responses.status"), "utf8")).toBe("200\n");
  expect(readFileSync(join(run.evidence, "responses.body"), "utf8")).toContain(assistantText);
  expect(existsSync(run.header)).toBe(false);
});

test("a completed result with no assistant output fails, printing none of its body", async () => {
  const run = await turnPreflight("no-assistant");
  const body = join(run.evidence, "responses.body");
  expect(run.exitCode).toBe(1);
  expect(run.output).toContain(`POST ${run.base}/responses answered 200`);
  expect(run.output).toContain(body);
  expect(run.output).not.toContain(quoted);
  expect(statSync(body).mode & 0o777).toBe(0o600);
  expect(existsSync(run.header)).toBe(false);
});
