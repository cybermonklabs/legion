# lib/merge-base.sh

`merge_base_sha STATUS BODY` prints GitHub's `merge_base_commit.sha` only for HTTP `200` and a SHA of 40 lowercase hexadecimal digits.
On any other answer it returns 1 with the status and the first 500 bytes of the response on stderr.
It does not parse a non-`200` body.

[`lib/merge-base.test.ts`](../../lib/merge-base.test.ts) reads the [captured comparisons](../../testdata/github-compare/) for a branch head one empty commit ahead of its merge base with `main`, and for an unknown commit:

```sh
curl -sS -D pushed-head.headers -o pushed-head.json -H 'Accept: application/vnd.github+json' 'https://api.github.com/repos/cybermonklabs/legion/compare/main...7036b1cf0892c61f6e93dfdfac343c0361b3d4b7'
curl -sS -D unknown-commit.headers -o unknown-commit.json -H 'Accept: application/vnd.github+json' 'https://api.github.com/repos/cybermonklabs/legion/compare/main...0000000000000000000000000000000000000001'
```
