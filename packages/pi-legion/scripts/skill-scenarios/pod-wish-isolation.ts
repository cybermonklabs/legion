import { lstat, readFile } from "node:fs/promises";
import { isIP, Socket } from "node:net";
import { z } from "zod";
import { REPLAY_NAMESPACE } from "./pod-wish-contracts";

export const REPLAY_MODEL_TOKEN = "/run/pod-wish-model/token";
const BOUND_MS = 4_000;
const DeniedPeer = z.strictObject({
  address: z
    .string()
    .refine((value) => isIP(value) !== 0, "a denied peer must name a resolved IP address"),
  port: z.number().int().min(1).max(65535),
});
const DeniedPeers = z.strictObject({
  metadata: DeniedPeer.refine(({ address, port }) => address === "169.254.169.254" && port === 80),
  github: DeniedPeer,
  broker: DeniedPeer,
});
const PEERS = ["metadata", "github", "broker"] as const;
const METADATA_PEERS = [
  { address: "169.254.169.254", port: 8080 },
  { address: "169.254.169.252", port: 987 },
  { address: "169.254.169.252", port: 988 },
] as const;
type Peer = z.infer<typeof DeniedPeer>;

interface NetworkProbe {
  connects(peer: Peer): Promise<boolean>;
  modelAnswers(): Promise<boolean>;
}

export async function assertReplayIsolation(input: unknown, probe: NetworkProbe) {
  const peers = DeniedPeers.parse(input);
  const metadata = [peers.metadata, ...METADATA_PEERS];
  const reachable = await Promise.all([
    Promise.all(metadata.map((peer) => probe.connects(peer))).then((opened) =>
      opened.some(Boolean)
    ),
    probe.connects(peers.github),
    probe.connects(peers.broker),
  ]);
  for (const [index, name] of PEERS.entries())
    if (reachable[index]) throw new Error(`replay reached ${name}`);
  if (!(await probe.modelAnswers())) throw new Error("the replay model relay did not answer");
  return { denied: PEERS, relay: "answered" };
}

function connects(peer: Peer): Promise<boolean> {
  return new Promise((resolve, reject) => {
    const socket = new Socket();
    const finish = (result: boolean) => {
      socket.destroy();
      resolve(result);
    };
    socket.once("connect", () => finish(true));
    socket.once("timeout", () => finish(false));
    socket.once("error", (error: NodeJS.ErrnoException) => {
      if (
        ["EHOSTUNREACH", "ETIMEDOUT", "ENETUNREACH", "EACCES", "EPERM"].includes(error.code ?? "")
      )
        finish(false);
      else {
        socket.destroy();
        reject(
          new Error(
            `the denied-peer probe could not distinguish a network fence from an unavailable peer (${error.code})`
          )
        );
      }
    });
    socket.setTimeout(BOUND_MS);
    socket.connect({ host: peer.address, port: peer.port });
  });
}

async function main([peersFile, relay, model, ...extra]: string[]) {
  if (!peersFile || !relay || !model || extra.length > 0)
    throw new Error("usage: pod-wish-isolation.ts <denied-peers.json> <model-relay-url> <model>");
  if (process.env.SKILL_SCENARIOS_POD_WISH_NAMESPACE !== REPLAY_NAMESPACE)
    throw new Error("a real replay must run in the fenced replay namespace");
  if (process.env.RT_STORE || process.env.AGENT_SECRETS_URL || process.env.LEGION_GH_OWNERS_DIR)
    throw new Error("a real replay must not inherit the shared store or production credentials");
  for (const file of [
    "/var/run/secrets/kubernetes.io/serviceaccount/token",
    "/var/run/legion/agent-secrets-exchange",
  ])
    await lstat(file).then(
      () => {
        throw new Error("a production token is mounted in the replay container");
      },
      (error: NodeJS.ErrnoException) => {
        if (error.code !== "ENOENT") throw error;
      }
    );
  const base = new URL(relay);
  if (
    base.protocol !== "http:" ||
    isIP(base.hostname) !== 4 ||
    base.port !== "4000" ||
    base.username ||
    base.password ||
    base.search ||
    base.hash ||
    base.pathname !== "/"
  )
    throw new Error("the model relay must name its fixed cluster address and port");
  const token = (await readFile(REPLAY_MODEL_TOKEN, "utf8")).trim();
  if (!token || /[\r\n]/.test(token)) throw new Error("the Job has no model-only token");
  const peers: unknown = JSON.parse(await readFile(peersFile, "utf8"));
  const receipt = await assertReplayIsolation(peers, {
    connects,
    async modelAnswers() {
      try {
        const reply = await fetch(new URL("/v1/responses", base), {
          method: "POST",
          headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
          body: JSON.stringify({
            model,
            input: "Say OK.",
            max_output_tokens: 24,
          }),
          redirect: "error",
          signal: AbortSignal.timeout(30_000),
        });
        if (!reply.ok) return false;
        return z
          .object({
            output: z
              .array(z.object({ type: z.string(), role: z.string().optional() }))
              .refine((items) =>
                items.some(({ type, role }) => type === "message" && role === "assistant")
              ),
          })
          .safeParse(await reply.json()).success;
      } catch {
        return false;
      }
    },
  });
  console.log(JSON.stringify({ ...receipt, model }));
}

if (import.meta.main) {
  try {
    await main(Bun.argv.slice(2));
  } catch (failure) {
    console.error(
      `pod-wish-isolation: ${failure instanceof Error ? failure.message : "probe failed"}`
    );
    process.exitCode = 1;
  }
}
