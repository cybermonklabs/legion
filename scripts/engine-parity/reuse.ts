import { cutContext } from "./block-cuts.ts";

export function computationKey(source: string, markdown: string): string {
  return new Bun.CryptoHasher("sha256")
    .update(cutContext(source))
    .update("\0")
    .update(markdown)
    .digest("hex");
}
