import type { ProxyConfig } from "./config.ts";

function loopbackOrigin(input: string | undefined): string | undefined {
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

export function isolatedReportOrigin(
  env: Readonly<Record<string, string | undefined>> = process.env
): string | undefined {
  const dispatch = loopbackOrigin(env.DISPATCH_URL);
  if (dispatch === loopbackOrigin(env.OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN)) return dispatch;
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
