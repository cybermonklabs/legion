# lib/merge-base.sh

`merge_base_sha STATUS BODY` prints GitHub's `merge_base_commit.sha` only for HTTP `200` and a SHA of 40 lowercase hexadecimal digits.
On any other answer it returns 1 with the status and the first 500 bytes of the response on stderr.
It does not parse a non-`200` body.

`fetch_base_commit ROOT SHA` leaves the checkout at ROOT untouched when it already has commit SHA.
Otherwise it fetches SHA from `origin`: `--depth=1` into a shallow checkout, and with its history into a full one, which stays full.
It returns the fetch's status, so each caller prints its own refusal.

`refuse_head_base ROOT SHA` returns 1, naming both commits on stderr, when SHA is the checkout's `HEAD`, and 0 with no output otherwise.
`dispatch-openapi-document.sh` refuses a `BASE_COMMIT` that resolves to `HEAD` through it, since a comparison of the head with itself proves nothing.

[`lib/merge-base.test.ts`](../../lib/merge-base.test.ts) reads the [captured comparisons](../../testdata/github-compare/) for a branch head one empty commit ahead of its merge base with `main`, and for an unknown commit:

```sh
curl -sS -D pushed-head.headers -o pushed-head.json -H 'Accept: application/vnd.github+json' 'https://api.github.com/repos/cybermonklabs/legion/compare/main...7036b1cf0892c61f6e93dfdfac343c0361b3d4b7'
curl -sS -D unknown-commit.headers -o unknown-commit.json -H 'Accept: application/vnd.github+json' 'https://api.github.com/repos/cybermonklabs/legion/compare/main...0000000000000000000000000000000000000001'
```
