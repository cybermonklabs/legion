import { describe, expect, test } from "bun:test";
import { bundleImports, hostImportFailures, recordedHosts } from "./host-imports";

const UPSTREAM = "upstream Oh My Pi (can1357/oh-my-pi v19.8.2)";

/** The failures of a bundle whose code is `code`, against the recorded hosts. */
function failures(code: string): string[] {
  return hostImportFailures(bundleImports(code), recordedHosts);
}

/** The names each static import of `code` binds, by module, in the order they appear. */
function bound(code: string): [string, string[]][] {
  return [...bundleImports(code).bound].map(([module, names]) => [module, [...names]]);
}

describe("host-imports.ts", () => {
  test("fails a static import of names upstream does not serve, naming the host", () => {
    expect(failures('import { Box, Spacer, Text } from "@oh-my-pi/pi-tui";\nnew Box();')).toEqual([
      `${UPSTREAM}: @oh-my-pi/pi-tui does not export Box`,
      `${UPSTREAM}: @oh-my-pi/pi-tui does not export Spacer`,
      `${UPSTREAM}: @oh-my-pi/pi-tui does not export Text`,
    ]);
  });

  test("fails a re-export of a name a host does not serve", () => {
    expect(failures('export { Box as Card } from "@oh-my-pi/pi-tui";')).toEqual([
      `${UPSTREAM}: @oh-my-pi/pi-tui does not export Box`,
    ]);
  });

  test("passes the imports every host serves, checking an aliased import by its exported name", () => {
    const code = [
      'import { logger as hostLogger, sanitizeText } from "@oh-my-pi/pi-utils";',
      'import * as host from "@oh-my-pi/pi-coding-agent";',
      'import { copyToClipboard } from "@oh-my-pi/pi-coding-agent";',
      'void import("@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler");',
      'void import("@oh-my-pi/pi-tui").then(() => import("@oh-my-pi/pi-tui/text/width"));',
    ].join("\n");
    expect(bound(code)).toEqual([
      ["@oh-my-pi/pi-utils", ["logger", "sanitizeText"]],
      ["@oh-my-pi/pi-coding-agent", ["copyToClipboard"]],
    ]);
    expect([...bundleImports(code).piTuiSubpaths]).toEqual(["@oh-my-pi/pi-tui/text/width"]);
    expect(failures(code)).toEqual([]);
  });

  // Upstream resolves a dynamic pi-tui subpath while it loads the extension.
  test("fails a dynamic import of a pi-tui subpath upstream's record lacks, naming the host", () => {
    const code = [
      'import { logger } from "@oh-my-pi/pi-utils";',
      'export async function card() { return await import("@oh-my-pi/pi-tui/components/box"); }',
    ].join("\n");
    expect(failures(code)).toEqual([
      `${UPSTREAM}: no record of @oh-my-pi/pi-tui/components/box, and the host refuses to load an extension whose import() names a pi-tui subpath it does not serve; add it to scripts/host-exports-probe.ts and record the host again`,
    ]);
  });

  test("fails an import of a module a host has no record of", () => {
    expect(failures('import { Ellipsis } from "@oh-my-pi/pi-natives";')).toEqual(
      recordedHosts.map(
        ({ host, source }) =>
          `${host} (${source}): no record of @oh-my-pi/pi-natives; add it to scripts/host-exports-probe.ts and record the host again`
      )
    );
  });

  test("holds a namespace import, a bare import and an export * to their module alone", () => {
    const code = [
      'import * as tui from "@oh-my-pi/pi-tui";',
      'import "@oh-my-pi/pi-ai";',
      'export * from "@oh-my-pi/pi-utils";',
    ].join("\n");
    expect(bound(code)).toEqual([
      ["@oh-my-pi/pi-tui", []],
      ["@oh-my-pi/pi-ai", []],
      ["@oh-my-pi/pi-utils", []],
    ]);
    expect(failures(code)).toEqual([]);
    expect(failures('import * as natives from "@oh-my-pi/pi-natives";')).toHaveLength(
      recordedHosts.length
    );
  });

  test("fails a bundle with no static import from @oh-my-pi/*, since it then checked nothing", () => {
    expect(
      failures(
        'import { connect } from "@nats-io/transport-node";\nconst text = "@oh-my-pi/pi-tui";'
      )
    ).toEqual(["the bundle has no static import from @oh-my-pi/*, so there was nothing to check"]);
  });

  test("fails against a record with no host, since it then compared nothing", () => {
    const imports = bundleImports('import { Box } from "@oh-my-pi/pi-tui";');
    expect(hostImportFailures(imports, [])).toEqual([
      "scripts/host-exports.json records no host, so there was nothing to check against",
    ]);
  });

  test("holds the record to upstream Oh My Pi, which no CI binary loads", () => {
    expect(recordedHosts.map(({ host, source }) => `${host} (${source})`)).toEqual([UPSTREAM]);
  });
});
