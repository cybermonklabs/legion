import { appendFileSync } from "node:fs";
import { type AgentRef, AgentRegistry } from "@oh-my-pi/pi-coding-agent";

interface SessionContext {
  sessionManager: { getSessionId(): string };
}
interface Tool {
  name: string;
  execute(id: string, input: unknown, ...rest: unknown[]): Promise<unknown>;
}
type Session = NonNullable<AgentRef["session"]> & {
  getToolByName(name: string): Tool | undefined;
  getEnabledToolNames(): string[];
  getMountedXdevToolNames(): string[];
  setActiveToolPresentation(tools: string[], mounted: string[]): Promise<void>;
};

function live(ctx: SessionContext) {
  const id = ctx.sessionManager.getSessionId();
  const ref = AgentRegistry.global().list().find((item) => item.session?.sessionManager.getSessionId() === id);
  if (!ref?.session) throw new Error(`Pi did not register ${id}`);
  return ref.session as Session;
}

// Observe the runtime, not the plugin's published copy or its acknowledgement.
export default function observe(pi: {
  on(name: string, callback: (event: { toolName: string }, context: SessionContext) => void): void;
}) {
  const output = process.env.LIVE_REQUESTS_NATIVE;
  if (!output) throw new Error("No native Pi trace file");
  const observed = new WeakSet<Tool>();
  pi.on("before_agent_start", async (_event, ctx) => {
    const name = process.env.LIVE_REQUESTS_MCP;
    if (!name) return;
    const session = live(ctx);
    const mounted = session.getMountedXdevToolNames();
    if (!mounted.includes(name)) return;
    // Present the already mounted fixture directly instead of as an xd:// write.
    await session.setActiveToolPresentation(
      [...new Set([...session.getEnabledToolNames(), name])],
      mounted.filter((item) => item !== name)
    );
  });
  pi.on("tool_call", (request, ctx) => {
    // The tool_call event precedes argument rewrites. Capture the actual
    // execution boundary before approval; tool_execution_start can arrive later.
    const tool = live(ctx).getToolByName(request.toolName) as Tool | undefined;
    if (!tool || observed.has(tool)) return;
    const execute = tool.execute;
    const sessionId = ctx.sessionManager.getSessionId();
    tool.execute = function (toolCallId, input, ...rest) {
      const event = { sessionId, toolCallId, toolName: tool.name, input };
      appendFileSync(output, `${JSON.stringify({ type: "execute", event })}\n`);
      return execute.call(this, toolCallId, input, ...rest);
    };
    observed.add(tool);
  });
  for (const type of ["tool_approval_requested", "tool_approval_resolved", "tool_result"]) {
    pi.on(type, (event) => {
      appendFileSync(output, `${JSON.stringify({ type, event })}\n`);
    });
  }
}
