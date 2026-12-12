/**
 * What V8 alone lacks and the Markdown engine calls, installed where the global lacks it.
 *
 * `./engine-bundle.ts` imports this module first: a module evaluates the modules it imports in
 * order before its own body, and a dependency of the engine (`@legion/contracts`) makes a
 * `TextEncoder` as it loads.
 */

const scope = globalThis as Record<string, unknown>;

// V8 has no console. Milkdown's parser logs a node it cannot build and goes on without it.
if (scope.console === undefined) {
  const ignore = () => {};
  scope.console = { debug: ignore, error: ignore, info: ignore, log: ignore, warn: ignore };
}

// V8 has no Web Crypto. A minted block id is a v4 UUID drawn from `crypto.getRandomValues`
// (`@legion/contracts/ids`); V8 seeds each isolate's `Math.random` from the operating system's
// entropy, and an id must be unique, not secret.
if (scope.crypto === undefined) {
  scope.crypto = {
    getRandomValues<View extends ArrayBufferView>(view: View): View {
      const bytes = new Uint8Array(view.buffer, view.byteOffset, view.byteLength);
      for (let index = 0; index < bytes.length; index += 1) {
        bytes[index] = Math.floor(Math.random() * 256);
      }
      return view;
    },
  };
}

// V8 has no Encoding API; the engine's dependencies encode and decode UTF-8 alone.
if (scope.TextEncoder === undefined) {
  scope.TextEncoder = class {
    readonly encoding = "utf-8";

    encode(input = ""): Uint8Array {
      const bytes: number[] = [];
      for (const character of input) {
        let point = character.codePointAt(0) ?? 0;
        // A surrogate standing alone is written as U+FFFD.
        if (point >= 0xd800 && point <= 0xdfff) point = 0xfffd;
        if (point < 0x80) bytes.push(point);
        else if (point < 0x800) bytes.push(0xc0 | (point >> 6), 0x80 | (point & 0x3f));
        else if (point < 0x10000) {
          bytes.push(0xe0 | (point >> 12), 0x80 | ((point >> 6) & 0x3f), 0x80 | (point & 0x3f));
        } else {
          bytes.push(
            0xf0 | (point >> 18),
            0x80 | ((point >> 12) & 0x3f),
            0x80 | ((point >> 6) & 0x3f),
            0x80 | (point & 0x3f)
          );
        }
      }
      return new Uint8Array(bytes);
    }
  };
}

if (scope.TextDecoder === undefined) {
  scope.TextDecoder = class {
    readonly encoding = "utf-8";

    /** UTF-8 to text, each byte that opens no well-formed sequence read as U+FFFD. */
    decode(input?: ArrayBuffer | ArrayBufferView): string {
      if (input === undefined) return "";
      const bytes = ArrayBuffer.isView(input)
        ? new Uint8Array(input.buffer, input.byteOffset, input.byteLength)
        : new Uint8Array(input);
      let text = "";
      let index = 0;
      while (index < bytes.length) {
        const lead = bytes[index] ?? 0;
        const length = lead < 0x80 ? 1 : lead >= 0xf0 ? 4 : lead >= 0xe0 ? 3 : 2;
        let point = length === 1 ? lead : lead & (0xff >> (length + 1));
        let valid = lead < 0x80 || (lead >= 0xc2 && lead < 0xf5);
        for (let next = 1; valid && next < length; next += 1) {
          const byte = bytes[index + next] ?? 0;
          valid = (byte & 0xc0) === 0x80;
          point = (point << 6) | (byte & 0x3f);
        }
        const smallest = [0, 0, 0x80, 0x800, 0x10000][length] ?? 0;
        if (
          !valid ||
          point < smallest ||
          point > 0x10ffff ||
          (point >= 0xd800 && point <= 0xdfff)
        ) {
          text += "\ufffd";
          index += 1;
          continue;
        }
        text += String.fromCodePoint(point);
        index += length;
      }
      return text;
    }
  };
}
