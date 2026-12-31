import { closeSync, constants, fstatSync, openSync, readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import type { ProxyConfig } from "./config.ts";

export const REPORT_ISSUE = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/;
export const REPORT_ARTIFACT = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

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

export function assertReportDestination(
  config: Pick<ProxyConfig, "report_to" | "report_project">,
  env: Readonly<Record<string, string | undefined>> = process.env
): void {
  const destination =
    config.report_to ?? (config.report_project && `dispatch://${config.report_project}`);
  if (!destination) return;
  if (isolatedReportOrigin(env)) return;
  throw new Error(
    `Report destination ${destination} requires the attested isolated Dispatch origin. Reports remain in the local file.`
  );
}

export function assertFailureReportDestination(destination: string): void {
  if (destination === "file") return;
  if (!destination.startsWith("inbox:") && !REPORT_ISSUE.test(destination)) {
    throw new Error("report_to must name a Dispatch issue or use file");
  }
  assertReportDestination({ report_to: destination });
}

export function reportDestination(
  config: Pick<ProxyConfig, "owner" | "report_to" | "report_inbox_artifact">,
  pinned?: string
): string {
  const inbox = `inbox:${encodeURIComponent(config.owner.email.toLowerCase())}`;
  if (pinned && pinned !== inbox) return pinned;
  const artifact = config.report_inbox_artifact;
  if (pinned || config.report_to === undefined) return artifact ? `${inbox}/${artifact}` : inbox;
  return config.report_to;
}

export function ownerInboxRoute(destination: string) {
  const inbox = /^inbox:([^/]+)(?:\/([^/]+))?$/.exec(destination);
  if (!inbox?.[1] || (inbox[2] && !REPORT_ARTIFACT.test(inbox[2]))) return undefined;
  return { askedOf: decodeURIComponent(inbox[1]), artifact: inbox[2] };
}
