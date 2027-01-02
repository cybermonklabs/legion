import type { HeldMessages } from "@legion/envoy-client/host/held-messages";
import type { RecordRuntime } from "@legion/envoy-client/host/record-runtime";
import type { RecordView } from "@legion/envoy-client/host/records";
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host";
import {
  openSessionTransport,
  type SessionTransport,
  type SessionTransportSetup,
} from "@legion/envoy-client/host/session-transport";

export interface SessionWaySetup extends Omit<SessionTransportSetup, "mail" | "save" | "view"> {
  readonly records: RecordRuntime;
  readonly held: HeldMessages;
  readonly openedView: RecordView;
  readonly startsFirst: boolean;
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>;
}

export interface SessionWay {
  readonly sessionID: string;
  readonly records: RecordRuntime;
  readonly held: HeldMessages;
  readonly transport: SessionTransport;
  readonly unnamedStops: Set<string>;
  readonly started: Promise<void>;
  readonly hasLeft: boolean;
  isReplaced: boolean;
  keepView(): void;
  leave(): Promise<void>;
}

export function openSessionWay({
  records,
  held,
  openedView,
  startsFirst,
  recordOf,
  ...setup
}: SessionWaySetup): SessionWay {
  let lastView: Promise<RecordView> | undefined;
  const savedView = async (): Promise<RecordView> => {
    const saved = await recordOf(setup.sessionId);
    const read = await saved?.records.read(saved.binding);
    if (read?.kind !== "found") throw new Error("the saved record of a left session was not read");
    return read.value;
  };
  const transport = openSessionTransport({
    ...setup,
    view: () => lastView ?? records.view(),
    save: (payload) => records.save("native-session", payload),
    mail: async () => ({
      binding: records.binding,
      records: records.records,
      hold: records.hold,
      waits: records.waits,
      held: { reporter: held, rowsInRecords: true },
      startsFirst,
      recordOf,
    }),
  });
  return {
    sessionID: setup.sessionId,
    records,
    held,
    transport,
    unnamedStops: new Set(),
    started: transport.start(),
    get hasLeft() {
      return lastView !== undefined;
    },
    isReplaced: false,
    keepView() {
      lastView ??= Promise.resolve(openedView);
    },
    async leave() {
      const first = records.view();
      lastView = first.catch(savedView);
      lastView.catch(() => undefined);
      await transport.leave();
      lastView = records
        .view()
        .catch(savedView)
        .catch(() => first);
      await lastView;
    },
  };
}
