import type { NatsConnection, Status } from "@nats-io/nats-core";

type MessageHeaders = { readonly get: (name: string) => string };

type Message = {
  readonly subject: string;
  readonly data: Uint8Array;
  readonly reply: string;
  readonly headers?: MessageHeaders;
};

export interface ProcessSubscription {
  readonly push: (data: string, reply?: string, headers?: Readonly<Record<string, string>>) => void;
}

export interface ProcessNats {
  readonly connect: (options: unknown) => Promise<NatsConnection>;
  readonly subscription: (subject: string) => ProcessSubscription | undefined;
  readonly published: readonly { readonly subject: string; readonly data: string }[];
  readonly freeze: () => void;
}

function never<T>(): Promise<T> {
  return new Promise<T>(() => undefined);
}

export function createProcessNats(touched: () => void): ProcessNats {
  let frozen = false;
  const subscriptions = new Map<string, ProcessSubscription>();
  const published: { readonly subject: string; readonly data: string }[] = [];
  const decoder = new TextDecoder();
  const encoder = new TextEncoder();
  const connect = async (): Promise<NatsConnection> => {
    if (frozen) return never();
    touched();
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
      status: () => ({
        [Symbol.asyncIterator]: () => ({
          next: async (): Promise<IteratorResult<Status>> => {
            await ended.promise;
            return { done: true, value: undefined };
          },
        }),
      }),
      flush: async () => {
        if (frozen) return never<void>();
        touched();
      },
      stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: published.length }),
      publish: (subject: string, data?: Uint8Array) => {
        if (frozen) return;
        touched();
        published.push({ subject, data: data === undefined ? "" : decoder.decode(data) });
      },
      subscribe: (subject: string) => {
        touched();
        let active = true;
        const queue: Message[] = [];
        let wake: (() => void) | undefined;
        const notify = () => {
          wake?.();
          wake = undefined;
        };
        subscriptions.set(subject, {
          push: (data, reply = "", headers) => {
            if (frozen || !active) return;
            queue.push({
              subject,
              data: encoder.encode(data),
              reply,
              ...(headers === undefined
                ? {}
                : { headers: { get: (name: string) => headers[name] ?? "" } }),
            });
            notify();
          },
        });
        return {
          unsubscribe: () => {
            active = false;
            notify();
          },
          [Symbol.asyncIterator]: () => ({
            next: async (): Promise<IteratorResult<Message>> => {
              for (;;) {
                if (frozen) return never();
                if (!active || closed) return { done: true, value: undefined };
                const item = queue.shift();
                if (item !== undefined) {
                  touched();
                  return { done: false, value: item };
                }
                const pending = Promise.withResolvers<void>();
                wake = pending.resolve;
                await pending.promise;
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
    published,
    freeze: () => {
      frozen = true;
    },
  };
}
