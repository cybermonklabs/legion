import { appendLine, argument, type Json, serveJson } from "./server.ts";

interface Effect {
  readonly id: string;
  readonly kind: string;
  readonly key: string;
  readonly body: string;
  readonly source: string;
  readonly copy: string;
  readonly url: string;
}

interface Run {
  readonly effects: Effect[];
  armed: string | undefined;
  readonly gates: Map<string, PromiseWithResolvers<void>>;
  readonly waiting: Set<string>;
  held: { readonly release: () => void } | undefined;
}

const log = argument("log");
const runs = new Map<string, Run>();

function runOf(name: string): Run {
  const found = runs.get(name) ?? {
    effects: [],
    armed: undefined,
    gates: new Map(),
    waiting: new Set(),
    held: undefined,
  };
  runs.set(name, found);
  return found;
}

async function record(name: string, input: Json, copy: string): Promise<Effect> {
  const run = runOf(name);
  const id = `e${run.effects.length + 1}`;
  const effect: Effect = {
    id,
    kind: String(input["kind"]),
    key: String(input["key"]),
    body: String(input["body"]),
    source: String(input["source"]),
    copy,
    url: `https://destination.example/${name}/${id}`,
  };
  run.effects.push(effect);
  appendLine(log, { event: "effect", run: name, ...effect });
  if (run.armed !== effect.kind) return effect;
  run.armed = undefined;
  const { promise, resolve } = Promise.withResolvers<void>();
  run.held = { release: resolve };
  appendLine(log, { event: "held", run: name, id });
  await promise;
  run.held = undefined;
  appendLine(log, { event: "released", run: name, id });
  return effect;
}

serveJson(async ({ method, path, query, body }) => {
  const [root, name, ...rest] = path;
  const [action, copy] = rest[0] === "copies" ? [rest[2], rest[1]] : [rest[0], undefined];
  if (root === "runs" && name !== undefined) {
    const run = runOf(name);
    switch (`${method} ${action}`) {
      case "POST effects": {
        const effect = await record(name, body, copy ?? String(body["copy"]));
        return { status: 201, body: { id: effect.id, url: effect.url } };
      }
      case "GET effects": {
        const kind = query.get("kind");
        const effects = run.effects.filter((effect) => kind === null || effect.kind === kind);
        return { status: 200, body: { effects } };
      }
      case "POST arm":
        run.armed = String(body["kind"]);
        return { status: 200, body: {} };
      case "GET gate": {
        const caller = String(query.get("copy"));
        const gate = run.gates.get(caller);
        if (gate !== undefined) {
          appendLine(log, { event: "waits at the gate", run: name, copy: caller });
          run.waiting.add(caller);
          await gate.promise;
          run.waiting.delete(caller);
        }
        return { status: 200, body: {} };
      }
      case "POST gate": {
        const caller = String(body["copy"]);
        const closed = body["closed"] === true;
        run.gates.get(caller)?.resolve();
        run.gates.delete(caller);
        if (closed) run.gates.set(caller, Promise.withResolvers<void>());
        const event = closed ? "gate closed" : "gate opened";
        appendLine(log, { event, run: name, copy: caller });
        return { status: 200, body: {} };
      }
      case "GET waiting":
        return { status: 200, body: { copies: [...run.waiting] } };
      case "GET held":
        return { status: 200, body: { held: run.held !== undefined } };
      case "POST release":
        run.armed = undefined;
        run.held?.release();
        return { status: 200, body: {} };
    }
  }
  return { status: 404, body: { error: "no such path" } };
});
