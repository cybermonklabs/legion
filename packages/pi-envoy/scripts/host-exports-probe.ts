import { writeFileSync } from "node:fs";
import * as piAi from "@oh-my-pi/pi-ai";
import * as piCodingAgent from "@oh-my-pi/pi-coding-agent";
import * as piTui from "@oh-my-pi/pi-tui";
import * as piUtils from "@oh-my-pi/pi-utils";

const MODULES: Readonly<Record<string, object>> = {
  "@oh-my-pi/pi-ai": piAi,
  "@oh-my-pi/pi-coding-agent": piCodingAgent,
  "@oh-my-pi/pi-tui": piTui,
  "@oh-my-pi/pi-utils": piUtils,
};

export default async function hostExportsProbe(): Promise<void> {
  const out = process.env.HOST_EXPORTS_OUT;
  if (out === undefined || out === "") {
    throw new Error("host-exports-probe: HOST_EXPORTS_OUT names no file to write");
  }
  const subpaths: Record<string, object | undefined> = {
    "@oh-my-pi/pi-tui/text/width": await import("@oh-my-pi/pi-tui/text/width").catch(
      () => undefined
    ),
    "@oh-my-pi/pi-utils/dom": await import("@oh-my-pi/pi-utils/dom").catch(() => undefined),
  };
  const exports = Object.fromEntries(
    Object.entries({ ...MODULES, ...subpaths }).flatMap(([name, module]) =>
      module === undefined ? [] : [[name, Object.keys(module).sort()]]
    )
  );
  writeFileSync(out, `${JSON.stringify(exports, null, 2)}\n`);
}
