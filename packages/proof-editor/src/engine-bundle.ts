import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { clock, EngineHost, type EngineRequest } from "./engine-host.js";
import type { TextForDisplay } from "./server-display.js";
import { createServerText } from "./server-text.js";
import { serverTextOps } from "./server-text-ops.js";
import { type TextPiece, textPlaces } from "./text-places.js";
import { type UploadStretchesRequest, uploadStretches } from "./upload-stretches.js";

type Op = (request: never, began: number) => unknown;

type Ops = Readonly<Record<string, Op>>;

async function engineHostOps(blockSchema: BlockSchema): Promise<Ops> {
  const host = await EngineHost.create(blockSchema);
  const call = (request: EngineRequest, began: number) => host.call(request, began);
  return { read: call, write: call, upload: call, "edit blocks": call, "upload blocks": call };
}

async function serverOps(blockSchema: BlockSchema): Promise<Ops> {
  const text = await createServerText(blockSchema);
  return {
    ...serverTextOps(text),
    "upload stretches": (request: UploadStretchesRequest) => uploadStretches(text, request),
  };
}

async function textPlacesOps(blockSchema: BlockSchema): Promise<Ops> {
  const find = textPlaces(blockSchema);
  const call = (request: { readonly pieces: readonly TextPiece[] }) => find(request.pieces);
  return { "find places": call };
}

async function displayOps(blockSchema: BlockSchema): Promise<Ops> {
  const text = await createServerText(blockSchema);
  type Request = { readonly texts: readonly TextForDisplay[] };
  return {
    "display-trees": ({ texts }: Request) => ({ trees: text.displayTrees(texts) }),
    "display-outlines": ({ texts }: Request) => ({ outlines: text.displayOutlines(texts) }),
  };
}

const MODULES: readonly ((blockSchema: BlockSchema) => Promise<Ops>)[] = [
  engineHostOps,
  serverOps,
  textPlacesOps,
  displayOps,
];

let ops: ReadonlyMap<string, Op> | undefined;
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
        const began = clock();
        const request = JSON.parse(requestJSON) as never;
        const { op } = request as { readonly op: string };
        const run = ops.get(op);
        if (run === undefined) throw new Error(`the engine has no op ${op}`);
        return JSON.stringify(run(request, began));
      } catch (error) {
        return problem(error);
      }
    },
  },
});
