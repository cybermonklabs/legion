import { expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { assertReportDestination } from "../../../skills/owner-proxy/scripts/lib/report-destination.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const issue = { report_to: "dispatch://FIXTURE-7" };
const project = { report_to: "dispatch://FIXTURE" };
const live = "https://dispatch.example.invalid";
const local = "http://127.0.0.1:34377";

test("default reports need neither a Dispatch origin nor an isolated exercise", () => {
  expect(() => assertReportDestination({}, {})).not.toThrow();
  expect(() => assertReportDestination({}, { DISPATCH_URL: live })).not.toThrow();
});

test("an explicit destination accepts the exact origin issued by the isolated candidate launcher", () => {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-report-launch-"));
  const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response() });
  try {
    const env = attestDispatchFixture(directory, server.url.origin);
    expect(() => assertReportDestination(issue, env)).not.toThrow();
    expect(() => assertReportDestination(project, env)).not.toThrow();
  } finally {
    server.stop(true);
    rmSync(directory, { recursive: true });
  }
});

test("changing both origin variables cannot retarget an isolated fixture's writes", () => {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-report-attestation-"));
  const serve = () => Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response() });
  const started = serve();
  const unrelated = serve();
  try {
    const env = attestDispatchFixture(directory, started.url.origin);
    expect(() => assertReportDestination(issue, env)).not.toThrow();
    expect(() =>
      assertReportDestination(issue, {
        ...env,
        DISPATCH_URL: unrelated.url.origin,
        OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: unrelated.url.origin,
      })
    ).toThrow(/dispatch:\/\/FIXTURE-7.*isolated Dispatch/);
  } finally {
    started.stop(true);
    unrelated.stop(true);
    rmSync(directory, { recursive: true });
  }
});

test("live Dispatch issue and project destinations are refused even with a matching origin setting", () => {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-report-live-"));
  try {
    const env = attestDispatchFixture(directory, live);
    expect(() => assertReportDestination(issue, env)).toThrow(
      /dispatch:\/\/FIXTURE-7.*isolated Dispatch/
    );
    expect(() => assertReportDestination(project, env)).toThrow(
      /dispatch:\/\/FIXTURE.*isolated Dispatch/
    );
  } finally {
    rmSync(directory, { recursive: true });
  }
});

test.each([
  ["unset Dispatch origin", undefined, local],
  ["unset isolated origin", local, undefined],
  ["another loopback service", "http://127.0.0.1:34378", local],
  ["malformed origin", "127.0.0.1:34377", local],
  ["abbreviated Dispatch loopback", "http://127.1:34377", local],
  ["integer Dispatch loopback", "http://2130706433:34377", local],
  ["abbreviated isolated loopback", local, "http://127.1:34377"],
  ["integer isolated loopback", local, "http://2130706433:34377"],
  ["a URL with credentials", "http://fixture@127.0.0.1:34377", local],
  ["a URL carrying a path", `${local}/forward`, local],
  ["a URL carrying a query", `${local}?forward=true`, local],
] as const)("an explicit Dispatch destination rejects %s", (_name, dispatch, isolated) => {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-report-refusal-"));
  try {
    const attestation = isolated ? attestDispatchFixture(directory, isolated) : {};
    expect(() =>
      assertReportDestination(issue, { ...attestation, DISPATCH_URL: dispatch })
    ).toThrow(/dispatch:\/\/FIXTURE-7.*isolated Dispatch/);
  } finally {
    rmSync(directory, { recursive: true });
  }
});

test("a launcher receipt with public permissions cannot admit a write", () => {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-report-public-receipt-"));
  try {
    const path = join(directory, "dispatch-origin");
    writeFileSync(path, `${local}\n`, { mode: 0o644 });
    chmodSync(path, 0o644);
    expect(() =>
      assertReportDestination(issue, {
        DISPATCH_URL: local,
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: path,
      })
    ).toThrow();
  } finally {
    rmSync(directory, { recursive: true });
  }
});
