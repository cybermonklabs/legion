import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { createServer as createTLS } from "node:https";
import { connect } from "node:net";
import { join } from "node:path";
import { z } from "zod";
import {
  GITHUB_ACTIONS_ISSUER,
  startFakeGitHubActions,
} from "../../../packages/envoy-client/test/fake-github-actions";

export const proofRepository = "cybermonklabs/legion";
export const runnerApiToken = "verification-results-fixture-api-only";

// Only this proof's Dispatch process trusts this ephemeral certificate and uses this CONNECT
// transport. The production issuer, audience, expiry and signature verification are unchanged.
async function serve(work: string, ordinaryGitHub: string): Promise<void> {
  const key = join(work, "issuer-key.pem");
  const ca = join(work, "issuer-ca.pem");
  execFileSync(
    "openssl",
    [
      "req",
      "-x509",
      "-newkey",
      "rsa:2048",
      "-nodes",
      "-days",
      "1",
      "-keyout",
      key,
      "-out",
      ca,
      "-subj",
      "/CN=verification-results-proof",
      "-addext",
      "subjectAltName=DNS:token.actions.githubusercontent.com",
    ],
    { stdio: "ignore" }
  );
  const github = startFakeGitHubActions({
    issuer: GITHUB_ACTIONS_ISSUER,
    installations: { [proofRepository]: 8642 },
    runnerApiToken,
    commitListings: true,
  });
  github.setDefaultBranch(proofRepository, "main");
  const tls = createTLS(
    { key: readFileSync(key), cert: readFileSync(ca) },
    async (request, response) => {
      if (
        request.method !== "GET" ||
        !["/.well-known/openid-configuration", "/keys"].includes(request.url ?? "")
      ) {
        response.writeHead(404).end();
        return;
      }
      const answer = await fetch(`${github.url}${request.url}`);
      response.writeHead(answer.status, { "Content-Type": "application/json" });
      response.end(await answer.text());
    }
  );
  const listeningTLS = Promise.withResolvers<void>();
  tls.once("error", listeningTLS.reject);
  tls.listen(0, "127.0.0.1", listeningTLS.resolve);
  await listeningTLS.promise;
  const address = tls.address();
  if (address === null || typeof address === "string") throw new Error("issuer did not bind TCP");
  const proxy = createServer((_request, response) => response.writeHead(403).end());
  proxy.on("connect", (request, client, initial) => {
    if (request.url !== "token.actions.githubusercontent.com:443") {
      client.end("HTTP/1.1 403 Forbidden\r\n\r\n");
      return;
    }
    const upstream = connect(address.port, "127.0.0.1", () => {
      client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (initial.length > 0) upstream.write(initial);
      client.pipe(upstream).pipe(client);
    });
    upstream.on("error", () => client.destroy());
    client.on("error", () => upstream.destroy());
    client.on("close", () => upstream.destroy());
  });
  const listeningProxy = Promise.withResolvers<void>();
  proxy.once("error", listeningProxy.reject);
  proxy.listen(0, "127.0.0.1", listeningProxy.resolve);
  await listeningProxy.promise;
  const proxyAddress = proxy.address();
  if (proxyAddress === null || typeof proxyAddress === "string")
    throw new Error("proxy did not bind TCP");
  const front = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === "/healthz") return new Response("ok");
      if (request.method === "PUT" && url.pathname === "/__proof/pull") {
        const input = z
          .object({ number: z.number(), pull: z.record(z.string(), z.unknown()) })
          .parse(await request.json());
        github.setPull(proofRepository, input.number, input.pull);
        return Response.json({ stored: true });
      }
      if (request.method === "PUT" && url.pathname === "/__proof/run") {
        const input = z
          .object({
            run: z.object({
              repository: z.literal(proofRepository),
              workflow: z.string(),
              jobWorkflowRef: z.string().optional(),
              ref: z.string(),
              sha: z.string(),
              runId: z.number(),
              runAttempt: z.number(),
              checkRunId: z.number(),
              checkRunName: z.string(),
              eventName: z.string(),
              workflowSha: z.string(),
              jobWorkflowSha: z.string(),
              headSha: z.string(),
              baseRef: z.string(),
              headRef: z.string(),
              conclusion: z.string(),
            }),
            files: z.record(z.string(), z.string()),
            parents: z.record(z.string(), z.array(z.string())).default({}),
            compares: z.array(z.tuple([z.string(), z.string(), z.string()])).default([]),
          })
          .parse(await request.json());
        for (const [path, text] of Object.entries(input.files)) {
          github.setFile(proofRepository, input.run.jobWorkflowSha ?? input.run.sha, path, text);
        }
        for (const [sha, parents] of Object.entries(input.parents ?? {}))
          github.setParents(proofRepository, sha, parents);
        for (const [base, head, status] of input.compares ?? [])
          github.setCompare(proofRepository, base, head, status);
        return Response.json(github.addRun(input.run));
      }
      // Existing comparison/delivery cases keep the original fake and its fixture API unchanged.
      const actions =
        url.pathname.startsWith(`/repos/${proofRepository}`) ||
        url.pathname.startsWith("/app/installations/8642/");
      return fetch(
        new Request(`${actions ? github.url : ordinaryGitHub}${url.pathname}${url.search}`, request)
      );
    },
  });
  writeFileSync(
    join(work, "actions-transport.json"),
    JSON.stringify({
      api: `http://127.0.0.1:${front.port}`,
      proxy: `http://127.0.0.1:${proxyAddress.port}`,
      ca,
    })
  );
  console.log("verification results Actions transport ready");
  const stop = async (): Promise<void> => {
    await front.stop(true);
    proxy.closeAllConnections();
    proxy.close();
    tls.closeAllConnections();
    tls.close();
    await github.stop();
    process.exit(0);
  };
  process.once("SIGTERM", () => void stop());
  process.once("SIGINT", () => void stop());
}

if (import.meta.main) {
  const [work, ordinaryGitHub] = process.argv.slice(2);
  if (!work || !ordinaryGitHub)
    throw new Error("usage: verification-results-actions.ts <work> <ordinary-github-url>");
  await serve(work, ordinaryGitHub);
}
