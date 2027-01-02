interface SourceRequest {
  promise: Promise<ArrayBuffer>;
  resolve: (bytes: ArrayBuffer) => void;
  reject: (error: Error) => void;
}

export interface ExplorerFrame {
  readonly data: Promise<ArrayBuffer>;
  readonly hash: string;
  readonly entry: number;
  onRestore(handler: (hash: string) => void): void;
  publishView(hash: string, push: boolean): void;
  moveHistory(steps: number): void;
  viewURL(): string;
  requestSource(): Promise<ArrayBuffer>;
}

function isHash(value: unknown): value is string {
  return typeof value === "string" && (value === "" || value.startsWith("#"));
}

function isCounter(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

export function connectExplorerFrame(frame: Window): ExplorerFrame {
  const { origin } = frame.location;
  const { parent } = frame;
  let hash = "";
  let generation = 0;
  let entry = 0;
  let latestEntry = 0;
  let receivedData = false;
  let pendingSource: SourceRequest | undefined;
  let restore: ((hash: string) => void) | undefined;
  const data = Promise.withResolvers<ArrayBuffer>();

  frame.addEventListener("message", (event) => {
    if (event.source !== parent || event.origin !== origin) return;
    const message: unknown = event.data;
    if (!message || typeof message !== "object" || !("v" in message) || message.v !== 1) return;
    if (!("type" in message)) return;
    switch (message.type) {
      case "explorer-data":
        if (
          !receivedData &&
          "bytes" in message &&
          message.bytes instanceof ArrayBuffer &&
          "hash" in message &&
          isHash(message.hash) &&
          "generation" in message &&
          isCounter(message.generation) &&
          "entry" in message &&
          isCounter(message.entry)
        ) {
          receivedData = true;
          hash = message.hash;
          generation = message.generation;
          entry = latestEntry = message.entry;
          data.resolve(message.bytes);
        }
        break;
      case "explorer-source":
        if (!pendingSource) return;
        if ("bytes" in message && message.bytes instanceof ArrayBuffer) {
          pendingSource.resolve(message.bytes);
        } else if ("error" in message && typeof message.error === "string") {
          pendingSource.reject(new Error(message.error));
        } else {
          return;
        }
        pendingSource = undefined;
        break;
      case "explorer-go":
        if (
          receivedData &&
          "hash" in message &&
          isHash(message.hash) &&
          "generation" in message &&
          isCounter(message.generation) &&
          message.generation > generation &&
          "entry" in message &&
          isCounter(message.entry)
        ) {
          hash = message.hash;
          generation = message.generation;
          entry = message.entry;
          latestEntry = Math.max(latestEntry, entry);
          restore?.(hash);
        }
        break;
    }
  });
  parent.postMessage({ v: 1, type: "explorer-ready" }, origin);

  return {
    data: data.promise,
    get hash() {
      return hash;
    },
    get entry() {
      return entry;
    },
    onRestore(handler: (hash: string) => void) {
      restore = handler;
    },
    publishView(nextHash: string, push: boolean) {
      hash = nextHash;
      if (push) entry = ++latestEntry;
      parent.postMessage({ v: 1, type: "explorer-view", hash, push, generation, entry }, origin);
    },
    moveHistory(steps: number) {
      parent.history.go(steps);
    },
    viewURL() {
      const url = new URL(parent.location.href);
      url.hash = hash;
      return url.href;
    },
    requestSource() {
      if (!pendingSource) {
        pendingSource = Promise.withResolvers<ArrayBuffer>();
        parent.postMessage({ v: 1, type: "explorer-need-source" }, origin);
      }
      return pendingSource.promise;
    },
  };
}
