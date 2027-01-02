import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { clock, EngineHost, type EngineRequest } from "./engine-host.js";

let host: EngineHost | undefined;
let failure: unknown;

function problem(error: unknown): string {
  const { message, stack } = error instanceof Error ? error : new Error(String(error));
  return JSON.stringify({ error: { message, stack } });
}

Object.assign(globalThis, {
  dispatchEngine: {
    install(schemaJSON: string): void {
      host = undefined;
      failure = undefined;
      EngineHost.create(JSON.parse(schemaJSON) as BlockSchema).then(
        (made) => {
          host = made;
        },
        (error: unknown) => {
          failure = error;
        }
      );
    },
    ready(): boolean {
      if (failure !== undefined) throw failure;
      return host !== undefined;
    },
    call(requestJSON: string): string {
      try {
        if (host === undefined) throw new Error("no block schema is installed");
        const began = clock();
        return JSON.stringify(host.call(JSON.parse(requestJSON) as EngineRequest, began));
      } catch (error) {
        return problem(error);
      }
    },
  },
});
