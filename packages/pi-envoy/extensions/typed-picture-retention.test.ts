import { expect, spyOn, test } from "bun:test";
import type { ImageContent, PiApi } from "@legion/pi-shared/pi-types";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { personMail, RECORDED_SESSION } from "../test/confirmed-host";
import { bootConsumer, SESSION } from "../test/consumer-delivery-session";
import { onPassClock, sessionContext, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";

useExtensionHarness();

const PNG_HEADER = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2);
const picture = (name: string) => `![${name}.png](dispatch://LEGION-1/artifact/${name}@v1)`;

const message = (body: string): string => {
  const id = crypto.randomUUID();
  return personMail({ body, event: id, message: id }).replaceAll(RECORDED_SESSION, SESSION);
};

async function withPictures(
  name: string,
  bytes: Uint8Array<ArrayBuffer>,
  sendUserInput: NonNullable<PiApi["sendUserInput"]>
) {
  const dispatch = new RecordedDispatch();
  const host = await bootConsumer(name, {
    sendUserInput,
    dispatch: (url, init) => {
      const artifact = /^\/api\/v1\/issues\/LEGION-1\/artifacts\/(.+)$/.exec(url.pathname)?.[1];
      if (artifact !== undefined) {
        return Response.json({
          id: artifact,
          kind: "image",
          name: `${artifact}.png`,
          versions: [{ number: 1, mime: "image/png", size: bytes.length }],
        });
      }
      if (url.pathname.startsWith("/api/v1/artifacts/")) {
        return new Response(bytes, { headers: { "Content-Type": "image/png" } });
      }
      return dispatch.answer(url, init);
    },
  });
  return {
    dispatch,
    host,
    relay: (seq: number, raw: string) => {
      dispatch.stores(raw);
      host.relay(seq, raw);
    },
    async input(text: string): Promise<readonly ImageContent[]> {
      const answer = (await host.fixture.handlers.get("input")?.(
        { text, source: "extension" },
        sessionContext(SESSION)
      )) as { readonly images?: readonly ImageContent[] } | undefined;
      return answer?.images ?? [];
    },
  };
}

test(
  "two earlier input handlers can finish after 30 seconds and the typed turn still gets its pictures",
  inRow(async () => {
    const waiting = Promise.withResolvers<void>();
    const firstHandler = Promise.withResolvers<void>();
    const secondHandler = Promise.withResolvers<void>();
    const images = Promise.withResolvers<readonly ImageContent[]>();
    const rig = await withPictures("slow-picture-input", PNG_HEADER, async (text) => {
      waiting.resolve();
      await firstHandler.promise;
      await secondHandler.promise;
      images.resolve(await rig.input(text));
      return { handled: "prompt" };
    });
    let elapsed = 0;
    const monotonic = spyOn(performance, "now").mockImplementation(() => elapsed);
    try {
      await onPassClock(async (clock) => {
        rig.relay(1, message(`Look at ${picture("first")}`));
        await clock.waitOn("the first input handler", waiting.promise);
        elapsed += 20_000;
        firstHandler.resolve();
        await clock.advance(20_000);
        elapsed += 20_000;
        secondHandler.resolve();
        await clock.advance(20_000);
        expect(await clock.waitOn("Envoy's input handler", images.promise)).toEqual([
          {
            type: "image",
            mimeType: "image/png",
            data: Buffer.from(PNG_HEADER).toString("base64"),
          },
        ]);
      });
    } finally {
      firstHandler.resolve();
      secondHandler.resolve();
      monotonic.mockRestore();
    }
  })
);

test(
  "a full picture budget refuses the new input and tells its sender and the agent",
  inRow(async () => {
    const bytes = new Uint8Array(3_500_000);
    bytes.set(PNG_HEADER);
    const waiting = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const calls: string[] = [];
    const rig = await withPictures("full-picture-input", bytes, async (text) => {
      calls.push(text);
      waiting.resolve();
      await release.promise;
      return { handled: "prompt" };
    });
    try {
      await onPassClock(async (clock) => {
        const first = `First ${picture("one")} ${picture("two")}`;
        rig.relay(1, message(first));
        await clock.waitOn("the admitted input", waiting.promise);
        rig.relay(2, message(`Second ${picture("three")} ${picture("four")}`));
        await clock.wait(
          "a refusal or another host input",
          () => rig.dispatch.replies.length > 0 || calls.length > 1
        );
        expect(calls).toEqual([first]);
        expect(rig.dispatch.replies.map(({ body }) => body.body)).toEqual([
          expect.stringContaining("its picture queue was full"),
        ]);
        expect(rig.host.cards("its picture queue was full")).toHaveLength(1);
      });
    } finally {
      release.resolve();
    }
  })
);
