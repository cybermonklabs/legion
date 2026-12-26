import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  hostAgentRoster,
  type SessionIdentityContext,
  subagentSessionCheck,
} from "./subagent-session";

// No package of this workspace provides Oh My Pi's agent registry module, and no suite of this
// package stands one in, so the module's import of it fails here as it does on a host without it.
const transcripts = temporaryDirectory("subagent-session");

/** A session whose transcript is `sessionFile`, and each publish of it the check asked for. */
function session(sessionFile: string): {
  readonly context: SessionIdentityContext;
  readonly publishes: string[];
} {
  const publishes: string[] = [];
  return {
    context: {
      sessionManager: {
        getSessionId: () => `ses_${path.basename(sessionFile, ".jsonl")}`,
        getSessionFile: () => sessionFile,
        ensureOnDisk: async () => {
          publishes.push(sessionFile);
        },
      },
    },
    publishes,
  };
}

describe("on a host without the agent registry module", () => {
  test("the module loads with an empty roster, and the subagent check answers from the transcript", async () => {
    const registry = "@oh-my-pi/pi-coding-agent/registry/agent-registry";
    expect(() => Bun.resolveSync(registry, import.meta.dir)).toThrow();
    expect(hostAgentRoster()).toEqual([]);

    // Oh My Pi's file layout: a subagent's transcript sits in a directory named after its
    // parent's transcript, less the `.jsonl`.
    const parentFile = path.join(transcripts, "parent.jsonl");
    const childFile = path.join(transcripts, "parent", "Scout.jsonl");
    mkdirSync(path.dirname(childFile));
    writeFileSync(parentFile, "");
    writeFileSync(childFile, "");
    const parent = session(parentFile);
    const child = session(childFile);

    expect(await subagentSessionCheck()(parent.context)).toBe(false);
    expect(await subagentSessionCheck()(child.context)).toBe(true);
    // Each check published its transcript before reading it, which it does only when the roster
    // gives no opinion.
    expect(parent.publishes).toEqual([parentFile]);
    expect(child.publishes).toEqual([childFile]);
  });
});
