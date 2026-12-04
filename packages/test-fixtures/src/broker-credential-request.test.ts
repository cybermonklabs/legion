import { afterAll, beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import type { Server } from "bun";

import {
  brokerCredentialRequest,
  brokerProofHeaders,
  type HeldCredential,
  holding,
} from "./broker-credential-request";

// The one request helper that presents a broker credential it holds
// (@legion/test-fixtures/broker-credential-request). A stand-in Dispatch of this file answers each
// request with what it read, so a row sees the headers and the body that crossed the wire: the
// stand-in reads the proof as Dispatch's `ciphertoken` does, its `htm`, `htu` and `ath` against
// the request it got, which is what makes a proof good for one request and one token only.

/** What the stand-in read of one request. */
interface Seen {
  readonly method: string;
  readonly url: string;
  readonly authorization: string | null;
  readonly proof: string | null;
  readonly contentType: string | null;
  readonly custom: string | null;
  readonly body: string;
}

const seen: Seen[] = [];
let stand: Server<undefined>;
interface Latch {
  readonly done: Promise<void>;
  open(): void;
}

function latch(): Latch {
  let open = () => {};
  const done = new Promise<void>((resolve) => {
    open = resolve;
  });
  return { done, open };
}

/** What the stand-in does with the request in flight, per path: answers at once unless `held`. */
let held: Latch | undefined;
let heldArrived: Latch | undefined;

beforeAll(() => {
  stand = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      seen.push({
        authorization: request.headers.get("Authorization"),
        body: await request.text(),
        contentType: request.headers.get("Content-Type"),
        custom: request.headers.get("X-Caller"),
        method: request.method,
        proof: request.headers.get("DPoP"),
        url: request.url,
      });
      if (url.pathname === "/held" && held !== undefined) {
        heldArrived?.open();
        await held.done;
      }
      return Response.json({ seen: seen.length });
    },
  });
});

afterAll(() => {
  void stand.stop(true);
});

const sha256 = (text: string): string => createHash("sha256").update(text).digest("base64url");

/** A key that signs no real proof: its proof is the JSON of what the request asked it to sign,
 *  which is what the stand-in checks the request against. */
const key = {
  async proof(input: { accessToken: string; method: string; url: string }) {
    return JSON.stringify({
      ath: sha256(input.accessToken),
      htm: input.method,
      htu: input.url,
      jti: crypto.randomUUID(),
    });
  },
};

/** What the stand-in credential presents: a plain word, held by no broker. */
const presented = "held-by-this-file";
const credential: HeldCredential = { accessToken: presented, key };
const target = (path: string): string => `http://127.0.0.1:${stand.port}${path}`;

function lastSeen(): Seen {
  const last = seen.at(-1);
  if (last === undefined) throw new Error("the stand-in read no request");
  return last;
}

function proofOf(read: Seen): { ath: string; htm: string; htu: string; jti: string } {
  if (read.proof === null) throw new Error("the request carried no DPoP header");
  return JSON.parse(read.proof);
}

test("the request carries a fresh proof of its own method and URL, its body, headers and deadline", async () => {
  const url = target("/one");
  const first = await brokerCredentialRequest({
    body: JSON.stringify({ name: "ada" }),
    deadline: AbortSignal.timeout(10_000),
    headers: { "X-Caller": "row" },
    method: "POST",
    presenter: holding(credential),
    url,
  });
  expect(first.status).toBe(200);
  const one = lastSeen();
  expect(one.method).toBe("POST");
  expect(one.authorization).toBe(`DPoP ${presented}`);
  expect(one.contentType).toBe("application/json");
  expect(one.custom).toBe("row");
  expect(one.body).toBe(JSON.stringify({ name: "ada" }));
  expect(proofOf(one)).toMatchObject({ ath: sha256(presented), htm: "POST", htu: url });

  await brokerCredentialRequest({ method: "GET", presenter: holding(credential), url });
  const two = lastSeen();
  // A second request is a second proof: the jti is not the first's, and a body-less request names
  // no content type.
  expect(proofOf(two).jti).not.toBe(proofOf(one).jti);
  expect(proofOf(two).htm).toBe("GET");
  expect(two.contentType).toBeNull();
  expect(two.body).toBe("");
});

test("the credential's headers override a header of the caller's with the same name", async () => {
  await brokerCredentialRequest({
    headers: { Authorization: "Bearer someone-else", "X-Caller": "kept" },
    method: "GET",
    presenter: holding(credential),
    url: target("/override"),
  });
  const read = lastSeen();
  expect(read.authorization).toBe(`DPoP ${presented}`);
  expect(read.custom).toBe("kept");
});

test("a request whose deadline fires while the stand-in holds it ends with the deadline's reason", async () => {
  held = latch();
  heldArrived = latch();
  const deadline = new AbortController();
  const waiting = brokerCredentialRequest({
    deadline: deadline.signal,
    method: "GET",
    presenter: holding(credential),
    url: target("/held"),
  });
  // The deadline fires once the request is in the stand-in's hands, not on a clock.
  await heldArrived.done;
  deadline.abort(new Error("the row's deadline"));
  await expect(waiting).rejects.toThrow("the row's deadline");
  held.open();
});

test("the proof headers of a socket's upgrade are the request's own, for the method and URL asked", async () => {
  const url = target("/relay");
  const headers = await brokerProofHeaders(credential, "GET", url);
  expect(Object.keys(headers).sort()).toEqual(["Authorization", "DPoP"]);
  expect(headers["Authorization"]).toBe(`DPoP ${presented}`);
  expect(JSON.parse(headers["DPoP"] ?? "{}")).toMatchObject({ htm: "GET", htu: url });
});
