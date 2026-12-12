/**
 * The entry of the Markdown engine's bundle, which `scripts/build-engine-bundle.ts` builds into
 * packages/envoy/internal/dispatch/mdengine/engine.js and the Go server runs in V8.
 *
 * It installs what V8 alone lacks and the engine calls (`./engine-polyfills.ts`, imported first,
 * since a dependency calls it as it loads), then `globalThis.dispatchEngine`, whose members take
 * strings and answer a string, so the Go side moves one string each way:
 * - `install(schemaJSON)` installs a block schema. The engine is then built through microtasks
 *   alone, which a microtask checkpoint runs.
 * - `ready()` says whether the engine is built for the schema installed last, and throws the
 *   build's error where it failed.
 * - `call(requestJSON)` answers one request of `./engine-host.ts`, synchronously.
 */

import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { createEngineHost, type EngineHost, type EngineRequest } from "./engine-host.js";

let host: EngineHost | undefined;
let built = false;
let failure: unknown;

/** Follows the build that `engine`'s last install started. */
function followBuild(engine: EngineHost): void {
  const ready = engine.ready;
  built = false;
  failure = undefined;
  ready.then(
    () => {
      if (engine.ready === ready) built = true;
    },
    (error: unknown) => {
      if (engine.ready === ready) failure = error;
    }
  );
}

Object.assign(globalThis, {
  dispatchEngine: {
    install(schemaJSON: string): void {
      const blockSchema = JSON.parse(schemaJSON) as BlockSchema;
      if (host === undefined) host = createEngineHost(blockSchema);
      else host.call({ op: "install", blockSchema });
      followBuild(host);
    },
    ready(): boolean {
      if (failure !== undefined) throw failure;
      return built;
    },
    call(requestJSON: string): string {
      if (host === undefined) {
        return JSON.stringify({ error: { message: "no block schema is installed", stack: "" } });
      }
      return JSON.stringify(host.call(JSON.parse(requestJSON) as EngineRequest));
    },
  },
});
