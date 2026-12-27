/**
 * The library's 128-bit random ids: a session send's publication id, which every retry of that
 * send keeps, and each catch-up request id, which names one attempt. Each is 128 bits from
 * `crypto.getRandomValues` written as 32 lowercase hexadecimal characters, the form the contracts'
 * catch-up codec reads as a random id and `decodeFrame` reads in a catch-up frame's
 * `Envoy-Frame-Request`.
 */

declare const randomIdBrand: unique symbol;

/** 32 lowercase hexadecimal characters of 128 random bits; only `randomId128` makes one. */
export type RandomId128 = string & { readonly [randomIdBrand]: true };

/** Fills `into` with random bytes. A test hands `randomId128` one of its own. */
export type RandomBytes = (into: Uint8Array) => void;

/** The platform's cryptographic random source. */
export const cryptoRandomBytes: RandomBytes = (into) => {
  crypto.getRandomValues(into);
};

/** A new id from 16 bytes of `fill`, `cryptoRandomBytes` unless a test hands it another. */
export function randomId128(fill: RandomBytes = cryptoRandomBytes): RandomId128 {
  const bytes = new Uint8Array(16);
  fill(bytes);
  let hex = "";
  for (const byte of bytes) hex += byte.toString(16).padStart(2, "0");
  return hex as RandomId128;
}
