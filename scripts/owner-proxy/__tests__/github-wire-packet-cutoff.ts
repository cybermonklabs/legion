import { expect, spyOn } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runReportPath } from "../../../skills/owner-proxy/scripts/lib/run-report-file.ts";
import { recordGitHubFault, recordGitHubRead } from "./github-wire-fixture.ts";

export interface GitHubPacketCutoffTransport {
  url: string;
  respond: (visit: (url: string) => void) => Promise<Response>;
}

export async function checkGitHubPacketCutoff(options: {
  config: ProxyConfig;
  work: WorkItem;
  prepare: (config: ProxyConfig, read: GitHubRead) => Promise<string>;
  response: GitHubRead;
  target: string;
  previousPage?: string;
  occurrence?: number;
  transport?: GitHubPacketCutoffTransport;
}) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-wire-cutoff-"));
  const config = {
    ...options.config,
    path: join(directory, "proxy.yaml"),
    ledger: join(directory, "ledger.md"),
  };
  const ledger = openLedger(config.ledger);
  const packets: string[] = [];
  const paths: string[] = [];
  const wirePaths: string[] = [];
  let attempts = 0;
  let elapsed = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
  const previousSession = process.env.OMP_SESSION_ID;
  process.env.OMP_SESSION_ID = "00000000-0000-0000-0000-000000000001";
  const { transport } = options;
  const crossDeadline = (path: string) => {
    recordGitHubFault(path, "cutoff");
    elapsed = 200_001;
  };
  const read = recordGitHubRead(async (...args) => {
    const path = args[2];
    paths.push(path);
    const target = path === options.target;
    const inject = target && ++attempts === (options.occurrence ?? 1);
    if (target && transport) {
      return transport.respond((url) => {
        wirePaths.push(url);
        if (inject && url === transport.url) {
          crossDeadline(url);
          throw new DOMException("The fixture read reached its deadline", "TimeoutError");
        }
      });
    }
    const response = await options.response(...args);
    if (inject) crossDeadline(path);
    return response;
  });
  const prepare = async () => {
    const packet = await options.prepare(config, read);
    packets.push(packet);
    return packet;
  };
  try {
    const reportFile = Bun.file(runReportPath());
    const start = (await reportFile.text().catch(() => "")).length;
    await expect(prepare()).rejects.toThrow(/packet read deadline/i);
    expect(paths.at(-1)).toBe(options.target);
    if (transport) expect(wirePaths.at(-1)).toBe(transport.url);
    const reports = await ledger.readDays();
    expect(reports).toContainEqual(
      expect.objectContaining({
        failure_type: "source_unreadable",
        failure_item: options.work.item,
      })
    );
    const notices = (await reportFile.text())
      .slice(start)
      .trim()
      .split("\n")
      .map((row) => JSON.parse(row));
    expect(notices).toContainEqual(
      expect.objectContaining({
        type: "report",
        failure: expect.objectContaining({
          item: options.work.item,
          message: expect.stringContaining(options.target),
        }),
      })
    );
    elapsed = 0;
    paths.length = 0;
    wirePaths.length = 0;
    const packet = await prepare();
    expect(paths).toContain(options.target);
    if (transport) expect(wirePaths).toContain(transport.url);
    if (options.previousPage) {
      if (options.work.kind === "deployments") {
        expect(paths.indexOf(options.previousPage)).toBeGreaterThan(paths.indexOf(options.target));
      } else {
        expect(paths).not.toContain(options.previousPage);
      }
    }
    const { item } = await Bun.file(join(packet, "facts.json")).json();
    expect(item).toMatchObject({ revision: options.work.revision });
  } finally {
    clock.mockRestore();
    if (previousSession === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = previousSession;
    await Promise.all(
      [...packets, directory].map((path) => rm(path, { recursive: true, force: true }))
    );
  }
}
