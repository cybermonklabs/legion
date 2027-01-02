import { closeSync, constants, fstatSync, openSync, readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { asObject } from "./json.ts";

export const dispatchKeyCredentialPath = "/api/v2/me";

export function dispatchKeyCredentialFingerprint(body: unknown, grantAlias?: string): string {
  const identity = asObject(body);
  const { kind, person, session, service } = identity ?? {};
  if (
    (kind !== "user" && kind !== "agent") ||
    (person !== null && typeof person !== "string") ||
    (session !== null && typeof session !== "string") ||
    (service !== null && typeof service !== "string") ||
    (kind === "user" && !person)
  )
    throw new Error("Dispatch did not attest the credential identity");
  return JSON.stringify({ kind, person, session, service, ...(grantAlias && { grantAlias }) });
}

export function requireDispatchKeySession(fingerprint: string, expectedSession: string): void {
  const identity = asObject(JSON.parse(fingerprint));
  if (!expectedSession || identity?.session !== expectedSession)
    throw new Error("Dispatch credential does not attest the saved writer session");
}

export function dispatchOwnSessionEnv(
  source: Readonly<Record<string, string | undefined>> = process.env
): Record<string, string | undefined> {
  const env: Record<string, string | undefined> = { ...source, DISPATCH_TOKEN_BROKER: "1" };
  for (const name of [
    "DISPATCH_PROXY_SOCKET",
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DISPATCH_BROKER_TOKEN_FILE",
    "DISPATCH_BROKER_DPOP_KEY_FILE",
    "DISPATCH_TOKEN_BROKER_READ",
    "DISPATCH_TOKEN_BROKER_AS_OF",
  ])
    delete env[name];
  return env;
}

export function loopbackOrigin(input: string | undefined): string | undefined {
  const url = input ? URL.parse(input) : null;
  if (
    url?.protocol === "http:" &&
    url.hostname === "127.0.0.1" &&
    url.port &&
    (input === url.origin || input === `${url.origin}/`)
  ) {
    return url.origin;
  }
}

export function readPrivateAttestation(
  path: string | undefined,
  maxBytes = 128
): string | undefined {
  if (!path || !isAbsolute(path)) return;
  try {
    const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const stat = fstatSync(fd);
      if (
        !stat.isFile() ||
        stat.uid !== process.getuid?.() ||
        (stat.mode & 0o777) !== 0o600 ||
        stat.nlink !== 1 ||
        stat.size > maxBytes
      )
        return;
      return readFileSync(fd, "utf8").trimEnd();
    } finally {
      closeSync(fd);
    }
  } catch {
    return undefined;
  }
}

export function isolatedReportOrigin(
  env: Readonly<Record<string, string | undefined>> = process.env
): string | undefined {
  const dispatch = loopbackOrigin(env.DISPATCH_URL);
  const attested = readPrivateAttestation(env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION);
  if (dispatch && dispatch === loopbackOrigin(attested)) return dispatch;
}
