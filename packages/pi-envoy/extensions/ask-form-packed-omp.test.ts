import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  createSurfaceFixture,
  messageFrames,
  type SurfaceSession,
  skip,
  text,
} from "../test/session-surface-omp-fixture";

const { startSession } = createSurfaceFixture();
const work = temporaryDirectory("ask-form-packed", {
  root: bunModuleRoot({ outsideRepository: true }),
});
const PACK_SCRIPT = path.resolve(import.meta.dir, "../../../scripts/e2e/lib/pack-plugin.sh");

const FORM = `<form>
  <p>Which branch ships?</p>
  <label><input type="radio" name="branch" value="a"> Main</label>
  <label><input type="radio" name="branch" value="b"> Release</label>
  <label for="why">Why?</label><textarea id="why" name="why"></textarea>
</form>`;

interface CallPart {
  readonly type: string;
  readonly toolName?: string;
  readonly kind?: string;
  readonly view?: unknown;
}

function packedPlugin(name: string): string {
  const out = path.join(work, `${name}-tarball`);
  const pack = Bun.spawnSync(["bash", PACK_SCRIPT, "pi-envoy", out], { stderr: "pipe" });
  if (pack.exitCode !== 0) {
    throw new Error(`pack-plugin.sh exited ${pack.exitCode}: ${pack.stderr.toString()}`);
  }
  const plugin = path.join(work, name);
  mkdirSync(plugin);
  const tarball = pack.stdout.toString().trim().split("\n").at(-1) ?? "";
  const unpack = Bun.spawnSync(["tar", "xzf", tarball, "-C", plugin, "--strip-components=1"]);
  if (unpack.exitCode !== 0) throw new Error(`tar could not unpack ${tarball}`);
  return plugin;
}

function askCalls(session: SurfaceSession): CallPart[] {
  return messageFrames(session.frames).flatMap(({ message }) =>
    (Array.isArray(message.parts) ? (message.parts as CallPart[]) : []).filter(
      (part) => part.type === "tool-call" && part.toolName === "ask"
    )
  );
}

async function askForm(session: SurfaceSession): Promise<void> {
  await session.command({ type: "prompt", message: "Ask me which branch ships." });
  const turn = await session.nextTurn("the model request that asks the form");
  turn.reply([call("ask", { html: FORM })]);
  await session.until("the frame of the ask call", () =>
    askCalls(session).length > 0 ? true : undefined
  );
}

test.skipIf(skip)(
  "the packed plugin reads an ask form's question in Oh My Pi's own process from the reader bundle, which its start does not load",
  async () => {
    const plugin = packedPlugin("intact");
    const reader = path.join(plugin, "dist", "ask-form-question.js");
    const loads = path.join(work, "reader-loads");
    writeFileSync(
      reader,
      `import { appendFileSync as markReaderLoad } from "node:fs";\nmarkReaderLoad(${JSON.stringify(loads)}, "loaded\\n");\n${readFileSync(reader, "utf8")}`
    );
    const session = await startSession({ extension: path.join(plugin, "dist", "envoy.js") });
    await session.arm();
    expect(existsSync(loads)).toBe(false);

    await askForm(session);
    const viewed = await session.until("the ask call's question", () =>
      askCalls(session).find((part) => part.view !== undefined)
    );
    expect(viewed).toMatchObject({
      kind: "question",
      view: {
        kind: "question",
        more: [{ choices: [], question: "Why?" }],
        question: { choices: ["Main", "Release"], question: "Which branch ships?" },
      },
    });
    expect(readFileSync(loads, "utf8")).toBe("loaded\n");
  }
);

test.skipIf(skip)(
  "the packed plugin without its reader bundle still publishes an ask call, with no question, and the session goes on",
  async () => {
    const plugin = packedPlugin("readerless");
    rmSync(path.join(plugin, "dist", "ask-form-question.js"), { force: true });
    const session = await startSession({ extension: path.join(plugin, "dist", "envoy.js") });
    await session.arm();

    await askForm(session);
    await session.command({ type: "abort" });
    await session.settled();
    await session.command({ type: "prompt", message: "Say done." });
    const next = await session.nextTurn("the model request after the ask");
    next.reply([text("Done.")]);
    await session.settled();
    await session.flushed();
    const calls = askCalls(session);
    expect(calls.length).toBeGreaterThan(0);
    expect(calls.map(({ kind, view }) => ({ kind, view }))).toEqual(
      calls.map(() => ({ kind: "question", view: undefined }))
    );
    expect(
      messageFrames(session.frames).some(
        ({ message }) => message.role === "assistant" && JSON.stringify(message).includes("Done.")
      )
    ).toBe(true);
  }
);
