/**
 * An Oh My Pi extension that writes what each package the bundle leaves external (the `--external`
 * flags of scripts/pi-plugin-prepack.sh) exports to an extension on the host that loads it, and what
 * each subpath of those packages the bundle imports exports there: one JSON object of each module's
 * export names, in order, to the file HOST_EXPORTS_OUT names; a subpath the host does not serve
 * gets no entry. The host rewrites an extension's `@oh-my-pi/*` imports onto the modules it serves
 * extensions, so these are the names an import in the bundle can bind there.
 * README.md ("Published package") gives the command; neither host lets an extension end the
 * process while it loads.
 *
 * The subpaths are only those the bundle imports, statically or dynamically: upstream Oh My Pi
 * resolves an `@oh-my-pi/pi-tui/` subpath when it loads an extension and refuses the extension
 * when it does not serve it, the probe as well. Each is a literal, since the host rewrites only an
 * import that names its module.
 */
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
