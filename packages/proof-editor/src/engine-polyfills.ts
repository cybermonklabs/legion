const scope = globalThis as Record<string, unknown>;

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
