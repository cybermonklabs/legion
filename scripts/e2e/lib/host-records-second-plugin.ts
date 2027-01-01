import type { Host } from "./host-records-host";

/** Where the host's files keep the plugin. The agent loads it beside the plugin under test when it is there. */
export const SECOND_PLUGIN = "second-plugin";

/**
 * The module of another plugin in the same Claude Code. It follows the model stand-in's word:
 * it refuses each line that holds a named text, or the first such line alone, keeps each prompt or line that holds one until the name is gone, and throws in
 * as many steps of the agent as it is told.
 * It asks outside of any turn, since Claude Code ends what a stopped turn still waits for.
 */
const moduleOf = (url: string): string => `
const url = ${JSON.stringify(`${url}/second-plugin`)};
let known = "";
const refused = new Set();
let state = { refusesOnce: [], refusesLines: [], keepsPrompts: [], keepsLines: [], keepsTurns: [], looksAtTurnEnds: false, failsSteps: null };
const passed = [];
const failed = new Map();
let isFollowing = false;
const kept = [];
const said = [];
const textOf = (content) => content.map((part) => (typeof part.text === "string" ? part.text : "")).join("\\n");
const names = (list, text) => list.some((each) => text.includes(each));

async function follow($) {
  for (;;) {
    try {
      const telling = said.slice();
      const answer = await $.http.fetch(url, { method: "POST", body: JSON.stringify({ known, said: telling }) });
      said.splice(0, telling.length);
      state = JSON.parse(answer.text);
      known = answer.text;
      for (const prompt of kept.splice(0)) {
        if (names(state[prompt.by], prompt.text)) kept.push(prompt);
        else prompt.letGo();
      }
    } catch (error) {
      said.push({ kind: "failed", error: String(error) });
    }
    await $.clock.sleep(50);
  }
}

export function register(on) {
  on("session.start", async ($, e, next) => {
    const result = await next(e);
    if (!isFollowing) {
      isFollowing = true;
      void follow($);
    }
    return result;
  });
  for (const door of ["note", "prompt", "delivery"]) {
    on("session.append", { door }, async (_, e, next) => {
      const text = textOf(e.message.content);
      const once = state.refusesOnce.find((each) => text.includes(each) && !refused.has(each));
      if (once !== undefined) {
        refused.add(once);
        said.push({ kind: "line", door, uuid: e.uuid, text, isRefused: true });
        return { deny: "another plugin refused this line" };
      }
      if (names(state.keepsLines, text)) {
        said.push({ kind: "kept-line", door, uuid: e.uuid, text });
        await new Promise((letGo) => kept.push({ by: "keepsLines", text, letGo }));
      }
      const isRefused = names(state.refusesLines, text);
      said.push({ kind: "line", door, uuid: e.uuid, text, isRefused });
      if (isRefused) return { deny: "another plugin refused this line" };
      const line = { door, uuid: e.uuid, text: text.slice(0, 160) };
      passed.push(line);
      const stored = await next(e);
      if (stored.uuid !== undefined) line.stored = stored.uuid;
      if (stored.deny !== undefined) said.push({ kind: "denied-line", door, uuid: e.uuid, text, deny: stored.deny });
      return stored;
    });
  }
  on("session.append", { door: "response" }, async (_, e, next) => {
    passed.push({ door: "response", uuid: e.uuid, text: textOf(e.message.content).slice(0, 160) });
    return await next(e);
  });
  on("turn.complete", async ($, e, next) => {
    said.push({ kind: "turn-complete", turnId: e.turnId, reason: e.reason, agentId: e.agentId, when: Date.now() });
    if (state.looksAtTurnEnds) {
      const rows = [];
      for (const line of passed.slice(-8)) {
        try {
          const below = await $.session.messages({ after: line.stored ?? line.uuid });
          const isList = Array.isArray(below);
          const answer = passed.findLast(({ door }) => door === "response");
          rows.push({
            ...line,
            askedAt: Date.now(),
            isList,
            below: isList ? below.length : null,
            entries: isList ? below.slice(0, 6).map((each) => JSON.stringify(each).slice(0, 220)) : null,
            namesTheAnswer: isList && answer !== undefined && JSON.stringify(below).includes(answer.uuid),
            raw: isList ? null : JSON.stringify(below).slice(0, 300),
          });
        } catch (error) {
          rows.push({ ...line, error: String(error) });
        }
      }
      said.push({ kind: "turn-end-rows", turnId: e.turnId, reason: e.reason, rows });
    }
    return await next(e);
  });
  const waitsAt = async (at, turnId) => {
    if (!names(state.keepsTurns, at)) return;
    said.push({ kind: "kept-turn", place: at, turnId });
    await new Promise((letGo) => kept.push({ by: "keepsTurns", text: at, letGo }));
    said.push({ kind: "let-turn-go", place: at, turnId });
  };
  on("turn.start", async (_, e, next) => {
    await waitsAt("its-start", e.turnId);
    return await next(e);
  });
  on("turn.step", async function* (_, e, next) {
    if (e.index === 0) await waitsAt("its-first-step", e.turnId);
    const asked = state.failsSteps;
    const before = failed.get(asked?.name) ?? 0;
    if (asked !== null && before < asked.times) {
      failed.set(asked.name, before + 1);
      said.push({ kind: "failed-step", name: asked.name, turnId: e.turnId, index: e.index });
      throw new Error("another plugin failed this step");
    }
    return yield* next(e);
  });
  on("prompt.submit", async (_, e, next) => {
    if (names(state.keepsPrompts, e.text)) {
      said.push({ kind: "kept", text: e.text });
      await new Promise((letGo) => kept.push({ by: "keepsPrompts", text: e.text, letGo }));
    }
    try {
      const result = await next(e);
      said.push({ kind: "prompt", text: e.text, drop: result.drop ?? null });
      return result;
    } catch (error) {
      said.push({ kind: "prompt", text: e.text, error: String(error) });
      throw error;
    }
  });
}
`;

/** Named in the plugin's own folder when it loads before the plugin under test. */
export const LOADS_FIRST = "loads-first";

export function addSecondPlugin(host: Host, url: string, loads: "first" | "last" = "last"): void {
  if (loads === "first") host.files[`${SECOND_PLUGIN}/${LOADS_FIRST}`] = "";
  host.files[`${SECOND_PLUGIN}/.claude-plugin/plugin.json`] = JSON.stringify({
    name: "host-records-second",
    description: "Another plugin of the same session, made for this proof",
    version: "1.0.0",
  });
  host.files[`${SECOND_PLUGIN}/hooks/hooks.json`] = JSON.stringify({
    hooks: {},
    modules: ["./mod.ts"],
  });
  host.files[`${SECOND_PLUGIN}/hooks/mod.ts`] = moduleOf(url);
}
