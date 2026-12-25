import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import {
  type Cleanup,
  messageStream,
  newestMessage,
  ompRoot,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { settled } from "@legion/test-fixtures/wait";
import { gatewayCredential, modelPath, serveModelGateway } from "../test/model-gateway-standin";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const extension = process.env.LEGION_TEST_PI_ENVOY_EXTENSION ?? join(import.meta.dir, "envoy.ts");
const answer = "This answer came from the actor gateway.";
const prompt = "Reply with one short sentence.";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

async function runSession(mode: "unsigned" | "signed" | "retry") {
  if (!omp) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const { home, workspace, sessions, root } = await ompRoot(omp, "model-gateway-omp-", cleanup);
  const credential = await gatewayCredential(root);
  let served = 0;
  const gateway = serveModelGateway(credential, (attempt) => {
    if (attempt.path !== modelPath) return new Response(null, { status: 404 });
    served += 1;
    if (mode === "retry" && served === 1) {
      return Response.json(
        { type: "error", error: { type: "overloaded_error", message: "retry this attempt" } },
        { status: 503, headers: { "retry-after": "0.01" } }
      );
    }
    return new Response(messageStream([{ type: "text", text: answer }], "msg_actor"), {
      headers: { "content-type": "text/event-stream" },
    });
  });
  cleanup.push(() => gateway.stop());
  await writeStandinProfile(home, gateway.origin);
  const config = join(root, "envoy.json");
  await Bun.write(
    config,
    JSON.stringify({ envoy: { enabled: false }, askNudge: { enabled: false } })
  );
  const ended = Promise.withResolvers<object>();
  const rpc = spawnRpc(
    omp,
    {
      extensions: [extension],
      home,
      workspace,
      sessions,
      env: {
        ...credential.env,
        TMPDIR: root,
        ENVOY_CONFIG_FILE: config,
        DISPATCH_HOST: "off",
        ...(mode === "unsigned"
          ? { NODE_EXTRA_CA_CERTS: credential.env.MODEL_GATEWAY_ACTOR_CA_FILE }
          : { MODEL_GATEWAY_ACTOR_URL: gateway.origin }),
      },
      onFrame: (frame) => {
        if (!("type" in frame)) return;
        if (frame.type === "extension_error") {
          ended.reject(new Error(`omp extension failed: ${JSON.stringify(frame)}`));
        }
        if (frame.type === "agent_end" && !("isTerminal" in frame && frame.isTerminal === false)) {
          ended.resolve(frame);
        }
      },
    },
    cleanup
  );
  rpc.send({ type: "prompt", message: prompt });
  const terminal = await settled(
    "the model turn to end",
    Promise.race([ended.promise, rpc.closed])
  );
  await rpc.end();
  return { terminal, attempts: gateway.attempts };
}

test.skipIf(!omp && !onActions)(
  "without the gateway setting omp's unsigned turn is refused",
  async () => {
    const { terminal, attempts } = await runSession("unsigned");
    expect(attempts).toEqual([
      expect.objectContaining({
        path: modelPath,
        hasProof: false,
        verdict: { refusal: "invalid_proof" },
      }),
    ]);
    expect(terminal).toMatchObject({
      messages: expect.arrayContaining([
        expect.objectContaining({
          role: "assistant",
          stopReason: "error",
          errorMessage: expect.stringContaining("invalid_proof"),
        }),
      ]),
    });
  }
);

for (const mode of ["signed", "retry"] as const) {
  test.skipIf(!omp && !onActions)(
    `omp gets the gateway answer with ${mode === "retry" ? "a freshly signed retry" : "a signed request"}`,
    async () => {
      const { terminal, attempts } = await runSession(mode);
      expect(attempts).toHaveLength(mode === "retry" ? 2 : 1);
      for (const { path, method, body, hasProof, credentials, verdict } of attempts) {
        expect(path).toBe(modelPath);
        expect(method).toBe("POST");
        expect(newestMessage(JSON.parse(body))).toContain(prompt);
        expect(hasProof).toBe(true);
        expect(credentials).toEqual([]);
        expect(verdict).toEqual({ jti: expect.any(String) });
      }
      expect(new Set(attempts.map(({ verdict }) => "jti" in verdict && verdict.jti)).size).toBe(
        attempts.length
      );
      expect(terminal).toMatchObject({
        messages: expect.arrayContaining([
          expect.objectContaining({
            role: "assistant",
            stopReason: "stop",
            content: expect.arrayContaining([
              expect.objectContaining({ type: "text", text: answer }),
            ]),
          }),
        ]),
      });
    }
  );
}
