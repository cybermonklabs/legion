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

export const reportRepository = "example-org/report-proof";
export const runnerApiToken = "verification-results-fixture-api-only";
const installationId = 8642;
const issuerHost = new URL(GITHUB_ACTIONS_ISSUER).hostname;
const workflow = ".github/workflows/ci.yaml";

const seedRun = z.object({
  eventName: z.enum(["pull_request", "merge_group", "schedule", "push"]),
  ref: z.string(),
  sha: z.string(),
  headSha: z.string(),
  runId: z.number().int().positive(),
  runAttempt: z.number().int().positive(),
  checkRunId: z.number().int().positive(),
  checkRunName: z.string(),
});

async function serve(work: string, ordinaryGitHub: string): Promise<void> {
  const key = join(work, "report-issuer-key.pem");
  const ca = join(work, "report-issuer-ca.pem");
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
      `subjectAltName=DNS:${issuerHost}`,
    ],
    { stdio: "ignore" }
  );
  const github = startFakeGitHubActions({
    issuer: GITHUB_ACTIONS_ISSUER,
    installations: { [reportRepository]: installationId },
    runnerApiToken,
    repositoryIdentities: true,
  });
  github.setDefaultBranch(reportRepository, "main");
  const tls = createTLS(
    { key: readFileSync(key), cert: readFileSync(ca) },
    async (request, response) => {
      const endpoint = request.url;
      if (
        request.method !== "GET" ||
        (endpoint !== "/.well-known/openid-configuration" && endpoint !== "/keys")
      ) {
        response.writeHead(404).end();
        return;
      }
      const source = await fetch(`${github.url}${endpoint}`);
      const body = await source.json();
      response.writeHead(source.status, { "Content-Type": "application/json" });
      response.end(
        JSON.stringify(
          endpoint === "/keys" ? body : { ...body, jwks_uri: `${GITHUB_ACTIONS_ISSUER}/keys` }
        )
      );
    }
  );
  const tlsReady = Promise.withResolvers<void>();
  tls.once("error", tlsReady.reject);
  tls.listen(0, "127.0.0.1", tlsReady.resolve);
  await tlsReady.promise;
  const tlsAddress = tls.address();
  if (!tlsAddress || typeof tlsAddress === "string") throw new Error("issuer did not bind TCP");
  const port = tlsAddress.port;

  // Only the proof's Dispatch process connects through this proxy and trusts its ephemeral CA.
  const proxy = createServer((_request, response) => response.writeHead(403).end());
  proxy.on("connect", (request, client, initial) => {
    if (request.url !== `${issuerHost}:443`) {
      client.end("HTTP/1.1 403 Forbidden\r\n\r\n");
      return;
    }
    const upstream = connect(port, "127.0.0.1", () => {
      client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (initial.length > 0) upstream.write(initial);
      client.pipe(upstream).pipe(client);
    });
    upstream.on("error", () => client.destroy());
    client.on("error", () => upstream.destroy());
    client.on("close", () => upstream.destroy());
  });
  const proxyReady = Promise.withResolvers<void>();
  proxy.once("error", proxyReady.reject);
  proxy.listen(0, "127.0.0.1", proxyReady.resolve);
  await proxyReady.promise;
  const proxyAddress = proxy.address();
  if (!proxyAddress || typeof proxyAddress === "string")
    throw new Error("issuer proxy did not bind TCP");

  const front = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "PUT" && url.pathname === "/__proof/run") {
        const run = seedRun.parse(await request.json());
        github.setFile(
          reportRepository,
          run.sha,
          workflow,
          "jobs:\n  target-tests: {}\n  targets: {}\n  selection-report: {}\n  lint: {}\n"
        );
        return Response.json(
          github.addRun({
            ...run,
            repository: reportRepository,
            workflow,
            baseRef: run.eventName === "pull_request" ? "main" : "",
          })
        );
      }
      const routesToActions =
        url.pathname.startsWith(`/repos/${reportRepository}`) ||
        url.pathname.startsWith(`/app/installations/${installationId}/`);
      return fetch(
        new Request(
          `${routesToActions ? github.url : ordinaryGitHub}${url.pathname}${url.search}`,
          request
        )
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
