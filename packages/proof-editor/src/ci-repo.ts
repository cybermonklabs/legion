/**
 * A check block's `ci_repo`, the one GitHub repository the check applies to, held to the rule the
 * document service holds it to (`ciRepoRule` in packages/envoy/internal/dispatch/docs/ci_check.go):
 * blank, or `owner/name` as GitHub serves it, read after Go's `strings.TrimSpace`. Every API route
 * that writes a document refuses another value (`INVALID_CI_CHECK`), but the service takes a
 * browser's write through the document's Yjs room unchecked, and only its settlement takes such a
 * value out afterwards. So the editor writes none: a command throws this refusal, a markdown parse
 * of the editor's (a text/plain paste, a suggestion's accept) throws it, and an HTML paste or drop
 * reads no typed block holding one. A stored document is read as it is, so a value written before
 * the rule held still loads.
 *
 * The refusal is worded as the service's (`ErrInvalidCICheck`): the block, its id where it has
 * one, the value as the rule reads it, and the rule. A value is quoted with `JSON.stringify` where
 * Go uses `%q`, which escapes a control or non-printing character differently.
 */

import { goTrimSpace } from "@legion/contracts/go-blank";
import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockIdOf } from "./editor/schema/block-ids";

const CI_REPO_RULE = "ci_repo names one GitHub repository as owner/repo";

// The halves `refs.SplitGitHubRepo` holds a repository to (packages/envoy/internal/dispatch/refs/
// repos.go): an owner of a letter or digit and up to 38 letters, digits, `-` and `_`, and a name of
// 1 to 100 letters, digits, `.`, `-` and `_` that is not `.` or `..`.
const OWNER = /^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$/;
const NAME = /^(?!\.{1,2}$)[A-Za-z0-9._-]{1,100}$/;

/**
 * Whether `value` breaks the rule of a check's `ci_repo`. It is trimmed by `goTrimSpace`, not
 * `trim`, which cuts U+FEFF and keeps U+0085 where Go does the opposite, and then held to
 * `SplitGitHubRepo` as it stands. That is not `@legion/contracts`' `parseGitHubRepository`, the
 * rule of an issue's repository (`refs.ParseGitHubRepo`), which lower-cases the value and cuts one
 * `.git` before it holds the stored form to `SplitGitHubRepo`: so `acme/<97 letters>.git` is
 * refused here and `acme/.git.git` taken, where that rule takes the first and refuses the second.
 * The name is held to the rule as written and again once one trailing `.git` of any case is cut,
 * since GitHub strips that suffix from a name.
 */
function breaksCIRepoRule(value: string): boolean {
  const repo = goTrimSpace(value);
  if (repo === "") return false;
  const slash = repo.indexOf("/");
  if (slash < 0) return true;
  const name = repo.slice(slash + 1);
  return (
    !OWNER.test(repo.slice(0, slash)) ||
    !NAME.test(name) ||
    !NAME.test(name.toLowerCase().replace(/\.git$/, ""))
  );
}

/**
 * Why a typed block of type `typeName` may not be written holding the attribute values `attrs`,
 * or undefined when it may: it is a check whose `ci_repo` breaks the rule. `block`, the block
 * written or the one it replaces (null for a new one), names it by its id.
 */
export function ciRepoRefusal(
  typeName: string,
  block: ProseMirrorNode | null,
  attrs: Readonly<Record<string, unknown>>
): string | undefined {
  const value = attrs.ci_repo;
  if (typeName !== "check" || typeof value !== "string" || !breaksCIRepoRule(value)) {
    return undefined;
  }
  const id = block === null ? null : blockIdOf(block);
  return `check${id === null ? "" : ` ${id}`} (ci_repo ${JSON.stringify(goTrimSpace(value))}): ${CI_REPO_RULE}`;
}

/** Throws the refusal (`ciRepoRefusal`) of the first block of `content`, in document order, that
 *  may not be written. */
export function assertCIRepoRule(content: Fragment): void {
  let refusal: string | undefined;
  content.descendants((node) => {
    refusal ??= ciRepoRefusal(node.type.name, node, node.attrs);
    return refusal === undefined;
  });
  if (refusal !== undefined) throw new Error(refusal);
}
