/**
 * Member-name pairs with whether Go's JSON decoder reads them as one member.
 * Each name is the body of a JSON string literal as a request sends it, so escapes stay undecoded.
 */
export const JSON_MEMBER_IDENTITY_PAIRS = {
  reason: ["reason", "reaſon", true],
  words: ["words", "wordſ", true],
  kelvin: ["kind", "\u212aind", true],
  dotlessI: ["id", "\u0131d", false],
  dottedI: ["id", "\u0130d", false],
  sharpS: ["\u00df", "\u1e9e", true],
  expandedSharpS: ["\u00df", "ss", false],
  theta: ["\u03b8", "\u03d1", true],
  capitalTheta: ["\u0398", "\u03f4", true],
  sigma: ["\u03c3", "\u03c2", true],
  micro: ["\u00b5", "\u039c", true],
  ypogegrammeni: ["\u0345", "\u03b9", true],
  iotaDialytikaTonos: ["\u0390", "\u1fd3", true],
  upsilonDialytikaTonos: ["\u03b0", "\u1fe3", true],
  yat: ["\u0462", "\u1c87", true],
  unblendedUk: ["\u1c88", "\ua64a", true],
  turnedF: ["\u2132", "\u214e", true],
  ligatureSt: ["\ufb05", "\ufb06", true],
  expandedLigatureSt: ["\ufb05", "st", false],
  georgian: ["\u10d0", "\u1c90", true],
  cherokee: ["\u13a0", "\uab70", true],
  ramshorn: ["\ua7cb", "\u0264", true],
  deseret: ["\u{10400}", "\u{10428}", true],
  beria: ["\u{16ea0}", "\u{16ebb}", true],
  loneHigh: ["\\ud800s", "\\ufffdS", true],
  loneLow: ["\\udc00s", "\ufffdS", true],
  repeatedHigh: ["\\ud800\\ud800s", "\\ufffd\\ufffdS", true],
  lowHigh: ["\\udc00\\ud800s", "\\ufffd\\ufffdS", true],
  validPair: ["\\ud800\\udc00s", "\u{10000}S", true],
  validPairNotReplacement: ["\\ud800\\udc00s", "\\ufffd\\ufffdS", false],
  distinctAstral: ["\u{10000}s", "\u{10001}S", false],
  differingSuffix: ["\\ud800s", "\\ufffdT", false],
  replacementNotEmpty: ["\ufffd", "", false],
  suffixedRamshorn: ["\\ua7cbs", "\\u0264S", true],
  suffixedBeria: ["\\ud81b\\udea0s", "\\ud81b\\udebbS", true],
} as const;

/** Decodes a pair's names as JSON.parse keeps them in a parsed body. */
export function decodedJsonMemberPair([left, right, same]: readonly [string, string, boolean]) {
  return [JSON.parse(`"${left}"`) as string, JSON.parse(`"${right}"`) as string, same] as const;
}
