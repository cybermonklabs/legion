import { expect, test } from "bun:test";
import { assertReportDestination } from "../../../skills/owner-proxy/scripts/lib/report-destination.ts";

const issue = { report_to: "dispatch://FIXTURE-7" };
const project = { report_project: "FIXTURE" };
const live = "https://dispatch.example.invalid";
const local = "http://127.0.0.1:34377";

test("default reports need neither a Dispatch origin nor an isolated exercise", () => {
  expect(() => assertReportDestination({}, {})).not.toThrow();
  expect(() => assertReportDestination({}, { DISPATCH_URL: live })).not.toThrow();
});

test("an explicit destination accepts the exact origin issued by the isolated candidate launcher", () => {
  const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response() });
  try {
    const isolated = server.url.origin;
    const env = { DISPATCH_URL: isolated, OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: isolated };
    expect(() => assertReportDestination(issue, env)).not.toThrow();
    expect(() => assertReportDestination(project, env)).not.toThrow();
  } finally {
    server.stop(true);
  }
});

test("live Dispatch issue and project destinations are refused even with a matching origin setting", () => {
  const env = { DISPATCH_URL: live, OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: live };
  expect(() => assertReportDestination({ report_to: "dispatch://FIXTURE-7" }, env)).toThrow(
    /dispatch:\/\/FIXTURE-7.*isolated Dispatch/
  );
  expect(() => assertReportDestination(project, env)).toThrow(
    /dispatch:\/\/FIXTURE.*isolated Dispatch/
  );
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
  expect(() =>
    assertReportDestination(issue, {
      DISPATCH_URL: dispatch,
      OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: isolated,
    })
  ).toThrow(/dispatch:\/\/FIXTURE-7.*isolated Dispatch/);
});
