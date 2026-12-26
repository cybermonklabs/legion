import { readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { waitFor } from "./live-conversation-runtime";
import { claudeCases } from "./no-native-ask-claude";
import { codexCases } from "./no-native-ask-codex";
import { type Case, type Rig, report, requireCase, type Stack } from "./no-native-ask-common";
import { piCases } from "./no-native-ask-pi";

const [, , work, pid, runtime] = process.argv;
requireCase(
  work && pid && /^(pi|claude|codex)?$/u.test(runtime ?? ""),
  "Start this driver with no-native-ask.sh"
);
const manifest = join(work, "stack/services.json");
const stack = await waitFor(
  "the local Dispatch stack",
  async () => {
    const contents = await readFile(manifest, "utf8").catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return undefined;
      throw error;
    });
    if (contents === undefined) {
      process.kill(Number(pid), 0);
      return undefined;
    }
    try {
      return JSON.parse(contents) as Stack;
    } catch (error) {
      throw new Error(`Cannot parse ${manifest}`, { cause: error });
    }
  },
  120_000
);
const rig: Rig = {
  root: resolve(import.meta.dir, "../../.."),
  work,
  stack,
  path: `${join(work, "bin")}:${process.env.PATH ?? "/usr/bin:/bin"}`,
};
const cases: Case[] = [];
if (!runtime || runtime === "pi") cases.push(...(await piCases(rig)));
if (!runtime || runtime === "claude") cases.push(...(await claudeCases(rig)));
if (!runtime || runtime === "codex") cases.push(...(await codexCases(rig)));
await report(cases);
