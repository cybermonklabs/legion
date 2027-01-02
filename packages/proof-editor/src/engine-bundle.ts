import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { EngineHost, type EngineRequest } from "./engine-host.js";

type Ops = Readonly<Record<string, (request: never) => unknown>>;

async function engineHostOps(blockSchema: BlockSchema): Promise<Ops> {
  const host = await EngineHost.create(blockSchema);
  const call = (request: EngineRequest) => host.call(request);
  return { read: call, write: call, upload: call, edit: call };
}

const MODULES: readonly ((blockSchema: BlockSchema) => Promise<Ops>)[] = [engineHostOps];

let ops: ReadonlyMap<string, (request: never) => unknown> | undefined;
let failure: unknown;

function problem(error: unknown): string {
  const { message, stack } = error instanceof Error ? error : new Error(String(error));
  return JSON.stringify({ error: { message, stack } });
}

Object.assign(globalThis, {
  dispatchEngine: {
    install(schemaJSON: string): void {
      ops = undefined;
      failure = undefined;
      const blockSchema = JSON.parse(schemaJSON) as BlockSchema;
      Promise.all(MODULES.map((open) => open(blockSchema))).then(
        (opened) => {
          ops = new Map(opened.flatMap((own) => Object.entries(own)));
        },
        (error: unknown) => {
          failure = error;
        }
      );
    },
    ready(): boolean {
      if (failure !== undefined) throw failure;
      return ops !== undefined;
    },
    call(requestJSON: string): string {
      try {
        if (ops === undefined) throw new Error("no block schema is installed");
        const request = JSON.parse(requestJSON) as never;
        const { op } = request as { readonly op: string };
        const run = ops.get(op);
        if (run === undefined) throw new Error(`the engine has no op ${op}`);
        return JSON.stringify(run(request));
      } catch (error) {
        return problem(error);
      }
    },
  },
});
