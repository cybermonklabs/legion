"""c-write-recipients (INFRA-6331): the two command mutants, in copies of the packages.

Run at the repository root after `cp -a packages/envoy-client packages/wr-mut-cli-nobody`,
`cp -a packages/envoy-client packages/wr-mut-cli-help` and `cp -a packages/contracts packages/wr-mut-contracts`.
- wr-mut-cli-nobody prints nothing where the answer's recipient list is known and empty.
- wr-mut-cli-help reads its help from wr-mut-contracts, where comment --reply-to lost its rule.
Each pattern must occur exactly once, or this stops with an AssertionError.
"""
from pathlib import Path

changes = (
    ("packages/wr-mut-cli-nobody/src/dispatch-commands/results.ts", '? "Recipients: nobody."', '? ""'),
    (
        "packages/wr-mut-contracts/src/dispatch-tools/dispatch_comment.ts",
        "Replies can reach thread participants and the issue's routed session. Use --reply-to-ask to reply directly to an ask.",
        "Use --reply-to-ask to reply directly to an ask.",
    ),
    ("packages/wr-mut-cli-help/tsconfig.json", "../contracts/src/index.ts", "../wr-mut-contracts/src/index.ts"),
)
for path, old, new in changes:
    p = Path(path)
    text = p.read_text()
    assert text.count(old) == 1, (path, text.count(old))
    p.write_text(text.replace(old, new, 1))
    print(f"MUTANT {path}: replaced {old!r} with {new!r}")
