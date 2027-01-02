import { RelayHeader } from "@legion/envoy-client/relay-frame";
import type { ScheduledProcess } from "@legion/envoy-client/test/harness-scheduler";
import type { RelayedMail } from "@legion/envoy-client/test/listener-model";
import type { NatsConnection, Status } from "@nats-io/nats-core";

type MessageHeaders = { readonly get: (name: string) => string };

type Message = {
  readonly subject: string;
  readonly data: Uint8Array;
  readonly reply: string;
  readonly headers?: MessageHeaders;
};

interface ProcessSubscription {
  readonly push: (data: string, reply?: string, headers?: Readonly<Record<string, string>>) => void;
}

export interface RelayedFrame {
  readonly data: string;
  readonly reply: string;
  readonly headers: Readonly<Record<string, string>>;
}

export interface ProcessNats {
  readonly connect: (options: unknown) => Promise<NatsConnection>;
  readonly subscription: (subject: string) => ProcessSubscription | undefined;
  readonly reconnect: () => void;
  readonly published: readonly { readonly subject: string; readonly data: string }[];
}

function never<T>(): Promise<T> {
  return Promise.withResolvers<T>().promise;
}

function waker() {
  let wake: (() => void) | undefined;
  return {
    wait: (): Promise<void> => {
      const woken = Promise.withResolvers<void>();
      wake = woken.resolve;
      return woken.promise;
    },
    wake: (): void => {
      wake?.();
      wake = undefined;
    },
  };
}

export function pushTo(
  subscription: ProcessSubscription
): (frame: RelayedFrame, delivered: number) => void {
  return ({ data, reply, headers }, delivered) =>
    subscription.push(data, reply, { ...headers, [RelayHeader.delivered]: String(delivered) });
}

export function createProcessNats(
  process: ScheduledProcess,
  mail: RelayedMail<RelayedFrame>
): ProcessNats {
  let frozen = false;
  process.onKill(() => {
    frozen = true;
  });
  const subscriptions = new Map<string, ProcessSubscription>();
  const statusReaders = new Set<(status: Status) => void>();
  const published: { readonly subject: string; readonly data: string }[] = [];
  const decoder = new TextDecoder();
  const encoder = new TextEncoder();
  const connect = async (): Promise<NatsConnection> => {
    if (frozen) return never();
    let closed = false;
    const ended = Promise.withResolvers<Error | undefined>();
    const connection = {
      isClosed: () => closed,
      closed: () => ended.promise,
      close: async () => {
        if (frozen) return never<void>();
        closed = true;
        ended.resolve(undefined);
      },
      drain: async () => {
        if (frozen) return never<void>();
        closed = true;
        ended.resolve(undefined);
      },
      reconnect: async () => (frozen ? never<void>() : undefined),
      status: () => {
        const statuses: Status[] = [];
        const wakes = waker();
        const read = (status: Status) => {
          statuses.push(status);
          wakes.wake();
        };
        statusReaders.add(read);
        void ended.promise.then(wakes.wake);
        return {
          [Symbol.asyncIterator]: () => ({
            next: async (): Promise<IteratorResult<Status>> => {
              for (;;) {
                if (frozen) return never();
                const status = statuses.shift();
                if (status !== undefined) return { done: false, value: status };
                if (closed) {
                  statusReaders.delete(read);
                  return { done: true, value: undefined };
                }
                await wakes.wait();
              }
            },
          }),
        };
      },
      flush: async () => {
        if (frozen) return never<void>();
      },
      stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: published.length }),
      publish: (subject: string, data?: Uint8Array) => {
        if (frozen) return;
        const answer = data === undefined ? "" : decoder.decode(data);
        published.push({ subject, data: answer });
        mail.answered(subject, answer);
      },
      subscribe: (subject: string) => {
        let active = true;
        const queue: Message[] = [];
        const wakes = waker();
        const subscription: ProcessSubscription = {
          push: (data, reply = "", headers) =>
            process.frame(subject, `a frame on ${subject}`, () => {
              if (!active) return;
              queue.push({
                subject,
                data: encoder.encode(data),
                reply,
                ...(headers === undefined
                  ? {}
                  : { headers: { get: (name: string) => headers[name] ?? "" } }),
              });
              wakes.wake();
            }),
        };
        subscriptions.set(subject, subscription);
        mail.subscribed(subject, pushTo(subscription));
        return {
          unsubscribe: () => {
            active = false;
            wakes.wake();
          },
          [Symbol.asyncIterator]: () => ({
            next: async (): Promise<IteratorResult<Message>> => {
              for (;;) {
                if (frozen) return never();
                if (!active || closed) return { done: true, value: undefined };
                const item = queue.shift();
                if (item !== undefined) return { done: false, value: item };
                await wakes.wait();
              }
            },
          }),
        };
      },
    };
    return connection as unknown as NatsConnection;
  };
  return {
    connect,
    subscription: (subject) => subscriptions.get(subject),
    reconnect: () =>
      process.frame("status", "a reconnect status", () => {
        for (const read of statusReaders) read({ type: "reconnect", server: "process-nats" });
      }),
    published,
  };
}
