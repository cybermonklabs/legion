import { cp, readFile } from "node:fs/promises";
import { join } from "node:path";
import { Journal, waitFor } from "./live-conversation-runtime";
import {
  askCommand,
  type Case,
  envValue,
  inbox,
  type Rig,
  requireCase,
  sessionEnv,
} from "./no-native-ask-common";
import { anthropicFixture, finished, question } from "./no-native-ask-model";

const denial = "Dispatch is on in this session, so Oh My Pi's ask tool is off";
const piInput = {
  html: `<form><fieldset><legend>${question}</legend><label><input type="radio" name="color" value="blue" checked>Blue</label><label><input type="radio" name="color" value="green">Green</label></fieldset></form>`,
};

type Variant = "list" | "list-control" | "guard" | "guard-control" | "off";

export async function piCases(rig: Rig): Promise<Case[]> {
  const omp = envValue("LEGION_TEST_OMP");
  const packageDir = join(rig.work, "pi-envoy");
  const plugin = join(packageDir, "dist/envoy.js");
  const source = await readFile(plugin, "utf8");
  const mutate = async (label: string, pattern: RegExp, count: number) => {
    requireCase(
      Array.from(source.matchAll(pattern)).length === count,
      `Could not isolate ${label} in the packed pi-envoy extension`
    );
    const control = join(rig.work, label);
    await cp(packageDir, control, { recursive: true });
    const output = join(control, "dist/envoy.js");
    await Bun.write(output, source.replace(pattern, ""));
    return output;
  };
  const withoutFilter = await mutate(
    "pi-no-list-filter",
    /if \(atStart\.dispatch\.enabled\)\s*await turnOffNativeAsk\(pi\);/gu,
    2
  );
  const withoutGuard = await mutate(
    "pi-no-call-guard",
    /if \(atStart\.dispatch\.enabled && event\.toolName === "ask"\)\s*\{\s*return \{ block: true, reason: NATIVE_ASK_OFF \};\s*\}/gu,
    1
  );
  const reoffer = join(rig.work, "pi-reoffer.ts");
  await Bun.write(
    reoffer,
    `export default (pi) => { pi.on("session_start", async () => { await pi.setActiveTools([...new Set([...pi.getActiveTools(), "ask"])]); }); };\n`
  );

  const run = async (variant: Variant) => {
    const label = `pi-${variant}`;
    const path = join(rig.work, label);
    const dispatch = variant !== "off";
    const env = await sessionEnv(rig, path, dispatch);
    const marker = `Dispatch rehearsal question ${label} ${crypto.randomUUID()}`;
    const model = anthropicFixture(
      {
        prompt: `Run ${label}`,
        command: askCommand(rig, marker),
        tool: "ask",
        input: piInput,
        log: join(path, "model.jsonl"),
      },
      "bash"
    );
    const log = join(path, "rpc.jsonl");
    const journal = new Journal(log);
    const entry =
      variant === "list-control"
        ? withoutFilter
        : variant === "guard-control"
          ? withoutGuard
          : plugin;
    const child = Bun.spawn(
      [
        omp,
        "--mode",
        "rpc-ui",
        "--model",
        "anthropic/claude-haiku-4-5",
        "--thinking",
        "off",
        "--no-extensions",
        "--no-skills",
        "--no-rules",
        "--no-lsp",
        "--no-title",
        "--tools",
        "ask,bash",
        "--extension",
        entry,
        ...(variant.startsWith("guard") ? ["--extension", reoffer] : []),
      ],
      {
        cwd: join(path, "cwd"),
        env: {
          ...env,
          OMP_SESSION_STORAGE: "file",
          ANTHROPIC_BASE_URL: model.url,
          ANTHROPIC_API_KEY: "synthetic-loopback",
        },
        stdin: "pipe",
        stdout: Bun.file(log),
        stderr: Bun.file(join(path, "stderr.log")),
      }
    );
    async function send(message: object) {
      child.stdin.write(`${JSON.stringify(message)}\n`);
      await child.stdin.flush();
    }
    try {
      await send({ type: "prompt", id: "rehearsal", message: `Run ${label}` });
      let dialog = false;
      const seen = new Set<string>();
      const rows = await waitFor(
        `${label} prompt result`,
        async () => {
          const events = await journal.read();
          for (const event of events) {
            if (
              event.type !== "extension_ui_request" ||
              event.method !== "select" ||
              typeof event.id !== "string" ||
              seen.has(event.id)
            )
              continue;
            requireCase(
              event.title === question &&
                Array.isArray(event.options) &&
                event.options.includes("Blue") &&
                event.options.includes("Green"),
              "Oh My Pi showed an unrelated question"
            );
            seen.add(event.id);
            dialog = true;
            await send({ type: "extension_ui_response", id: event.id, value: "Blue" });
          }
          if (events.some((event) => event.type === "prompt_result" && event.id === "rehearsal"))
            return events;
          requireCase(child.exitCode === null, `Oh My Pi exited ${child.exitCode}, see ${path}`);
          return undefined;
        },
        120_000
      );
      requireCase(
        rows.some((row) => row.type === "message_end" && JSON.stringify(row).includes(finished)),
        "Oh My Pi wrote no final answer"
      );
      const offered = model.requests[0]?.offered;
      requireCase(
        offered?.includes("bash"),
        "No conversation tool list containing bash reached the model"
      );
      const nativeResult = model.requests.find((request) => request.nativeResult)?.nativeResult;
      requireCase(nativeResult, "The model saw no result of the native ask call");
      const receipt = await inbox(rig, marker, dispatch);
      if (variant === "list-control") {
        requireCase(
          offered.includes("ask") && !dialog && nativeResult.includes(denial),
          "The list control did not expose ask while preserving its denial"
        );
        return `control=failed-on-offered-ask dialog=absent ${receipt}`;
      }
      requireCase(
        offered.includes("ask") === (variant !== "list"),
        `Unexpected ask offer in ${label}`
      );
      if (variant === "off" || variant === "guard-control") {
        requireCase(dialog, "The native Oh My Pi question did not reach RPC extension UI");
        return `${variant === "guard-control" ? "control=failed-on-native-dialog " : ""}offered=ask dialog=seen ${receipt}`;
      }
      requireCase(!dialog, "The native Oh My Pi question reached RPC extension UI");
      if (variant === "guard")
        requireCase(
          nativeResult.includes(denial),
          `The model did not receive the call guard's denial: ${nativeResult}`
        );
      return `offered=${variant === "list" ? "absent" : "ask"} dialog=absent ${receipt}`;
    } finally {
      child.stdin.end();
      if (child.exitCode === null) child.kill();
      await child.exited;
      await model.close();
    }
  };

  return (["list-control", "guard-control", "off", "list", "guard"] as const).map((variant) => ({
    name: `pi-${variant}`,
    run: () => run(variant),
  }));
}
