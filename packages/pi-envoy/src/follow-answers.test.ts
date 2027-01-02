import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  followAnswersConformance,
} from "@legion/envoy-client/test/follow-answers-conformance";
import { bootRecordedHost, ConfirmedJournal, RECORDED_SESSION } from "../test/confirmed-host";
import { inRow } from "../test/listener-stand-in";
import { useRecordedRows } from "../test/recorded-rows";

useRecordedRows();

let boots = 0;

async function boot() {
  boots += 1;
  const running = await bootRecordedHost(`follow-answers-${boots}`, new ConfirmedJournal());
  const host: FollowHost = {
    session: RECORDED_SESSION,
    call: async (tool, args) => {
      const { content, details, isError } = await running.callTool(tool, args);
      return isError ? { refusal: content[0]?.text ?? "" } : { answer: details };
    },
    listed: () => (running.envoy.libraries.length === 0 ? [] : running.listedTopics()),
    close: async () => {
      await running.kill();
    },
  };
  return { running, host };
}

followAnswersConformance(
  {
    "messages on": async () => (await boot()).host,
    "messages off": async () => {
      delete process.env.ENVOY_NATIVE_NATS_URL;
      return (await boot()).host;
    },
    stopping: async () => {
      const { running, host } = await boot();
      await running.follow(FOLLOWED_BEFORE_THE_STOP);
      const ended = Promise.withResolvers<void>();
      running.envoy.library.endsAfter = ended.promise;
      const stopped = running.shutDown();
      return {
        ...host,
        close: async () => {
          ended.resolve();
          await stopped;
        },
      };
    },
  },
  inRow
);
