// The hang control (README.md, "Presses over a bound"): HANG_PRESS=<text id>@<caret> names one
// press of the newline key that the press child's key never returns from. Every other press gets
// the checkout's own key's answer, so a run with it set must fail that one press as a `hang` and
// press every other case of its slice as a run without it does.

/** The press HANG_PRESS names, or undefined where it is unset or empty; `refuse` ends the run on a
 *  value of another form. */
export function hangPressNamed(refuse: (message: string) => never): { readonly textId: string; readonly caret: number } | undefined {
  const value = process.env.HANG_PRESS;
  if (value === undefined || value === "") return undefined;
  const at = value.lastIndexOf("@");
  const caret = value.slice(at + 1);
  if (at <= 0 || !/^[0-9]+$/.test(caret)) refuse(`HANG_PRESS ${JSON.stringify(value)} is no <text id>@<caret>`);
  return { caret: Number(caret), textId: value.slice(0, at) };
}

/** `key`, but on `text` at `caret` a loop that never returns. */
export function hangingKey<E>(key: (text: string, caret: number) => E, text: string, caret: number): (text: string, caret: number) => E {
  return (pressed, at) => {
    if (pressed === text && at === caret) for (;;);
    return key(pressed, at);
  };
}
