const scope = globalThis as Record<string, unknown>;

if (scope.console === undefined) {
  const ignore = () => {};
  scope.console = { debug: ignore, error: ignore, info: ignore, log: ignore, warn: ignore };
}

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

if (scope.TextEncoder === undefined) {
  scope.TextEncoder = class {
    encode(input = ""): Uint8Array {
      const escaped = encodeURIComponent(input.replace(/\p{Surrogate}/gu, "\ufffd"));
      const bytes: number[] = [];
      for (let index = 0; index < escaped.length; index += 1) {
        if (escaped[index] === "%") {
          bytes.push(Number.parseInt(escaped.slice(index + 1, index + 3), 16));
          index += 2;
        } else {
          bytes.push(escaped.charCodeAt(index));
        }
      }
      return new Uint8Array(bytes);
    }
  };
}

if (scope.TextDecoder === undefined) {
  scope.TextDecoder = class {
    decode(): string {
      throw new Error("the engine decodes no bytes");
    }
  };
}
