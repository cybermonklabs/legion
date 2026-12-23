import { daemonContract } from "@legion/contracts/daemon-contract";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import pkg from "../package.json";
import { createLegionTool } from "../src/tools";

const Input = z.object({
  daemonUrl: z.string(),
  dispatchUrl: z.string(),
  dispatchToken: z.string(),
  claim: z.object({
    sessionID: z.string(),
    tree: z.string(),
    issue: z.string(),
    role: z.literal("architect"),
    secret: z.string(),
    claimToken: z.string(),
    generation: z.number(),
  }),
  call: z.record(z.string(), z.unknown()),
});

function recordingFetch(requests: string[]): typeof fetch {
  return ((input: string | URL | Request, init?: RequestInit) => {
    const request = input instanceof Request ? input : undefined;
    const url = new URL(request?.url ?? String(input));
    requests.push(`${init?.method ?? request?.method ?? "GET"} ${url.pathname}${url.search}`);
    return fetch(input, init);
  }) as typeof fetch;
}

const input = Input.parse(JSON.parse(await Bun.stdin.text()));
const daemonRequests: string[] = [];
const dispatchRequests: string[] = [];
const daemon = createLegionDaemonClient(input.daemonUrl, {
  pluginContract: daemonContract(pkg, import.meta.dir),
  fetch: recordingFetch(daemonRequests),
});
const board = new DispatchClient(
  input.dispatchUrl,
  bearerCredential(input.dispatchToken),
  recordingFetch(dispatchRequests)
);
const unexpected = async (what: string): Promise<never> => {
  throw new Error(`a register_gate call reads no ${what}`);
};

const pi = { zod: z } as unknown as PiApi;
const context: SessionContext = {
  cwd: process.cwd(),
  hasUI: true,
  setInterval: () => undefined,
  setTimeout: () => undefined,
  sessionManager: {
    getSessionId: () => input.claim.sessionID,
    getSessionFile: () => undefined,
    ensureOnDisk: async () => undefined,
    getEntries: () => [],
  },
  ui: { notify: () => undefined },
};

const tool = createLegionTool({
  pi,
  daemon: () => daemon,
  session: () => ({ kind: "architect", ...input.claim }),
  controllerGrant: () => unexpected("controller grant"),
  onUpdateAnswered: () => undefined,
  handoffReport: () => unexpected("handoff report"),
  branchHead: () => unexpected("branch head"),
  dispatch: async () => board,
});
const result = await tool.execute("k8", input.call, undefined, undefined, context);
const text = result.content
  .flatMap((block) => (block.type === "text" ? [block.text] : []))
  .join("");
process.stdout.write(
  `${JSON.stringify({ isError: result.isError === true, text, daemonRequests, dispatchRequests })}\n`
);
