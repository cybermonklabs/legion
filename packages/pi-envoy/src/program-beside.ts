import { LoggableError } from "@legion/envoy-client/errors";
import type { UnsubscribeAnswer } from "@legion/envoy-client/host/follow-answers";
import type { ProgramBeside } from "@legion/envoy-client/host/program-beside";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";

export async function subscribeNoticeBeside(
  program: ProgramBeside,
  topic: string
): Promise<string | undefined> {
  const { refused, registration_error } = await program.subscribe(
    expandSubscriptionTopics([topic])
  );
  const [first] = refused;
  if (first !== undefined) {
    throw new LoggableError(`Envoy refused ${first.topic}: ${first.reason}`);
  }
  return registration_error;
}

export async function unsubscribeBeside(
  program: ProgramBeside,
  named: readonly string[] | undefined,
  notices: readonly string[],
  signal: AbortSignal | undefined
): Promise<UnsubscribeAnswer> {
  if (named === undefined && notices.length === 0) return program.unsubscribe(undefined, signal);
  const asked =
    named === undefined
      ? (await program.session(signal)).topics.map(({ topic }) => topic)
      : expandSubscriptionTopics(named);
  const answer = await program.unsubscribe(
    asked.filter((topic) => !notices.includes(topic)),
    signal
  );
  return { ...answer, kept: [...answer.kept, ...asked.filter((topic) => notices.includes(topic))] };
}
