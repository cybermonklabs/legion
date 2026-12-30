import { AGENT_STREAM_PROTOCOL, agentStreamControlSubject } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { rowProbe } from "./extension-harness";
import { natsState } from "./listener-stand-in";

const replaySchema = z.object({
  conversation: z.object({ id: z.string(), seq: z.number() }).optional(),
  earlier: z.string().nullable().optional(),
  frames: z.array(z.record(z.string(), z.unknown())),
});

export const sendStreamControl = (session: string, type: "watch" | "replay", reply?: string) => {
  const control = natsState.controls.get(agentStreamControlSubject(session));
  if (control?.active() !== true) throw new Error(`Expected a control subscription for ${session}`);
  control.push(JSON.stringify({ type, v: AGENT_STREAM_PROTOCOL }), reply);
};

export const replayAnswer = async (
  session: string,
  inbox: string,
  { watch = true }: { readonly watch?: boolean } = {}
) => {
  const before = natsState.published.length;
  if (watch) sendStreamControl(session, "watch");
  sendStreamControl(session, "replay", inbox);
  const answer = await until(
    `the first replay answer on ${inbox}`,
    rowProbe(() => natsState.published.slice(before).find(({ subject }) => subject === inbox))
  );
  return replaySchema.parse(JSON.parse(new TextDecoder().decode(answer.data)));
};
