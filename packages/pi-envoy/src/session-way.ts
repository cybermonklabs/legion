import type { HeldMessages } from "@legion/envoy-client/host/held-messages";
import type { RecordRuntime } from "@legion/envoy-client/host/record-runtime";
import type { RecordView } from "@legion/envoy-client/host/records";
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host";
import {
  openSessionTransport,
  type RelayStart,
  type SessionTransport,
  type SessionTransportSetup,
} from "@legion/envoy-client/host/session-transport";

export interface SessionWaySetup
  extends Omit<SessionTransportSetup, "mail" | "save" | "startRelay" | "view"> {
  readonly records: RecordRuntime;
  readonly held: HeldMessages;
  readonly openedView: RecordView;
  readonly startsFirst: boolean;
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>;
  readonly relayBegins: () => void;
  readonly relayEnds: () => Promise<void>;
}

export interface SessionWay {
  readonly sessionID: string;
  readonly records: RecordRuntime;
  readonly held: HeldMessages;
  readonly transport: SessionTransport;
  readonly unnamedStops: Set<string>;
  readonly followsBack: PromiseWithResolvers<void>;
  readonly started: Promise<void>;
  readonly relay: RelayStart | undefined;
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
  relayBegins,
  relayEnds,
  ...setup
}: SessionWaySetup): SessionWay {
  let relay: RelayStart | undefined;
  let lastView: Promise<RecordView> | undefined;
  const followsBack = Promise.withResolvers<void>();
  const savedView = async (): Promise<RecordView> => {
    const saved = await recordOf(setup.sessionId);
    const read = await saved?.records.read(saved.binding);
    if (read?.kind !== "found") throw new Error("the saved record of a left session was not read");
    return read.value;
  };
  const transport = openSessionTransport({
    ...setup,
    ...(setup.removals === undefined
      ? {}
      : { removals: { ...setup.removals, followsBack: followsBack.promise } }),
    view: () => lastView ?? records.view(),
    save: (payload) => records.save("native-session", payload),
    mail: async () => ({
      binding: records.binding,
      records: records.records,
      hold: records.hold,
      held: { reporter: held, rowsInRecords: true },
      startsFirst,
      isRecordNew: openedView.initialization === undefined,
      recordOf,
    }),
    async startRelay(given) {
      relay = given;
      relayBegins();
      return {
        async close() {
          relay = undefined;
          await relayEnds();
        },
        sendFrame: () => false,
        onOrder: () => undefined,
      };
    },
  });
  return {
    sessionID: setup.sessionId,
    records,
    held,
    transport,
    unnamedStops: new Set(),
    followsBack,
    started: transport.start(),
    get relay() {
      return relay;
    },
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

export function relayLease(records: RecordRuntime): RecordRuntime {
  const lease = new AbortController();
  return {
    ...records,
    deliver: (request) =>
      records.deliver({
        ...request,
        signal:
          request.signal === undefined
            ? lease.signal
            : AbortSignal.any([lease.signal, request.signal]),
      }),
    close: () => lease.abort(new Error("the relay closed")),
  };
}
