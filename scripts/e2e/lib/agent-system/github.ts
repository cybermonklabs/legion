import { generateKeyPairSync } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { Kube } from "./api";
import { answers, freePort, type Processes, run } from "./processes";
import { keep, type Settings } from "./services";

const program = join(import.meta.dir, "../github-standin.ts");
const authorities = "/etc/ssl/certs/ca-certificates.crt";

/** The names of GitHub that the stand-in answers for. */
export const githubNames = [
  "github.com",
  "api.github.com",
  "uploads.github.com",
  "codeload.github.com",
];

export type Github = {
  url: string;
  log: string;
  repository: string;
  trust: string;
  /** What lies over the image's files, so that every program of a pod trusts the stand-in. */
  over: Record<string, string>;
  podEnv: Record<string, string>;
  dispatchEnv: Settings;
  listenerEnv: Settings;
  config: Kube;
  secret: Record<string, string>;
};

export const trustBundle = (files: string[]): string =>
  files.map((file) => readFileSync(file, "utf8")).join("\n");

export async function startGithub(
  processes: Processes,
  of: {
    directory: string;
    repository: string;
    listener: string;
    webhookSecret: string;
    authorities?: string[];
  }
): Promise<Github> {
  const own = join(of.directory, "github");
  mkdirSync(own, { recursive: true, mode: 0o700 });
  const file = (name: string) => join(own, name);
  const authority = ["--ca-cert", file("ca.pem"), "--ca-key", file("ca.key")];
  const own443 = ["--out-cert", file("tls.pem"), "--out-key", file("tls.key")];
  await run([process.execPath, program, "certificate", ...authority, ...own443]);
  const bundle = keep(
    file("authorities.pem"),
    trustBundle([authorities, file("ca.pem"), ...(of.authorities ?? [])])
  );
  const port = await freePort();
  const url = `http://127.0.0.1:${port}`;
  const words = {
    repository: of.repository,
    dir: own,
    "tls-port": "443",
    "tls-cert": file("tls.pem"),
    "tls-key": file("tls.key"),
    "http-port": `${port}`,
    log: file("requests.jsonl"),
    webhook: `${of.listener}/webhook/github`,
    "webhook-secret-file": keep(file("webhook-secret"), of.webhookSecret),
  };
  await processes.start("github", {
    argv: [
      process.execPath,
      program,
      "serve",
      ...Object.entries(words).flatMap(([name, value]) => [`--${name}`, value]),
    ],
    healthy: answers(`${url}/__standin/state`),
  });
  const { privateKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
  const key = privateKey.export({ type: "pkcs1", format: "pem" }) as string;
  const app = (id: string) => ({ app_id: id, private_key_command: "cat /etc/legion/app.pem" });
  return {
    url,
    log: words.log,
    repository: file("repository.git"),
    trust: bundle,
    over: { [authorities]: bundle },
    podEnv: { NODE_EXTRA_CA_CERTS: authorities },
    dispatchEnv: {
      DISPATCH_GITHUB_API_BASE: url,
      DISPATCH_APP_CLIENT_ID: "1001",
      DISPATCH_APP_PEM_B64: Buffer.from(key).toString("base64"),
    },
    listenerEnv: {
      ENVOY_WEBHOOKS: "github",
      ENVOY_VERDICT_APP_ID: "1002",
      ENVOY_GITHUB_CI_COPIES: "on",
      ENVOY_GITHUB_REPOSITORY_CACHE: "on",
    },
    config: { github_apps: { implement: app("1001"), review: app("1002") } },
    secret: { "app.pem": key },
  };
}
