import { tell } from "./processes";

// biome-ignore lint/suspicious/noExplicitAny: the objects of Kubernetes come as they are
export type Kube = any;

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string
  ) {
    super(message);
  }
}

/** A client of the Kubernetes API server. */
export class Api {
  constructor(
    readonly server: string,
    private readonly token: string,
    private readonly ca: string
  ) {}

  private ask(method: string, path: string, body?: unknown, type = "application/json") {
    return fetch(`${this.server}${path}`, {
      method,
      headers: { authorization: `Bearer ${this.token}`, "content-type": type },
      body: typeof body === "string" || body === undefined ? body : JSON.stringify(body),
      tls: { ca: this.ca },
      timeout: false,
    } as RequestInit);
  }

  async call(method: string, path: string, body?: unknown, type?: string): Promise<Kube> {
    const answer = await this.ask(method, path, body, type);
    const text = await answer.text();
    if (!answer.ok) throw new ApiError(answer.status, `${method} ${path}: ${text.slice(0, 600)}`);
    return text.startsWith("{") ? JSON.parse(text) : text;
  }

  get = (path: string) => this.call("GET", path);
  patch = (path: string, change: unknown, type = "application/strategic-merge-patch+json") =>
    this.call("PATCH", path, change, type);

  async find(path: string): Promise<Kube | undefined> {
    try {
      return await this.get(path);
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) return undefined;
      throw error;
    }
  }

  async make(path: string, object: Kube): Promise<Kube> {
    try {
      return await this.call("POST", path, object);
    } catch (error) {
      if (!(error instanceof ApiError) || error.status !== 409) throw error;
      return this.get(`${path}/${object.metadata.name}`);
    }
  }

  /** Tells of each object of a list as it is now and of each later change, for good. */
  async follow(path: string, told: (object: Kube, gone: boolean) => void) {
    let known = new Map<string, Kube>();
    for (;;)
      try {
        const list = await this.get(path);
        const now = new Map<string, Kube>();
        for (const item of list.items) now.set(item.metadata.uid, item);
        for (const [uid, item] of known) if (!now.has(uid)) told(item, true);
        for (const item of now.values()) told(item, false);
        known = now;
        const mark = path.includes("?") ? "&" : "?";
        const since = list.metadata.resourceVersion;
        const answer = await this.ask("GET", `${path}${mark}watch=1&resourceVersion=${since}`);
        if (!answer.ok || !answer.body) throw new Error(`the watch got ${answer.status}`);
        let rest = "";
        for await (const chunk of answer.body.pipeThrough(new TextDecoderStream())) {
          const lines = (rest + chunk).split("\n");
          rest = lines.pop() ?? "";
          for (const line of lines.filter(Boolean)) {
            const { type, object } = JSON.parse(line);
            if (type === "ERROR") throw new Error(object.message);
            if (type === "BOOKMARK") continue;
            if (type === "DELETED") known.delete(object.metadata.uid);
            else known.set(object.metadata.uid, object);
            told(object, type === "DELETED");
          }
        }
      } catch (error) {
        tell(`follow ${path}:`, String(error));
        await Bun.sleep(1000);
      }
  }
}
