import {
  FOLLOWED_BEFORE_THE_STOP,
  type FollowHost,
  type FollowListener,
  followAnswersConformance,
} from "@legion/envoy-client/test/follow-answers-conformance";
import { bootRecordedHost, ConfirmedJournal, RECORDED_SESSION } from "../test/confirmed-host";
import { inRow } from "../test/listener-stand-in";
import { useRecordedRows } from "../test/recorded-rows";

useRecordedRows();

let boots = 0;

async function boot(listener: FollowListener) {
  boots += 1;
  const running = await bootRecordedHost(`follow-answers-${boots}`, new ConfirmedJournal(), {
    listener,
  });
  const host: FollowHost = {
    session: RECORDED_SESSION,
    call: async (tool, args) => {
      const { content, details, isError } = await running.callTool(tool, args);
      return isError ? { refusal: content[0]?.text ?? "" } : { answer: details };
    },
    listed: running.listedTopics,
    close: async () => {
      await running.kill();
    },
  };
  return { running, host };
}

followAnswersConformance(
  {
    "messages on": async (listener) => (await boot(listener)).host,
    "messages off": async (listener) => {
      delete process.env.ENVOY_NATS_URL;
      return (await boot(listener)).host;
    },
    stopping: async (listener) => {
      const { running, host } = await boot(listener);
      await running.follow(FOLLOWED_BEFORE_THE_STOP);
      const { began, release } = listener.holdLeaving();
      const stopped = running.shutDown();
      await began;
      return {
        ...host,
        close: async () => {
          release();
          await stopped;
        },
      };
    },
  },
  inRow
);
