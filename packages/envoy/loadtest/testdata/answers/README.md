# Answer fixtures

Three answers of production's Dispatch, each with its status line and headers, for the replay's
validator test (`TestAPollSendsItsReadersLastTag`). Each was captured with `curl -sS -i`, the
session's own Dispatch credential sent on standard input as a header (so no command line holds
it), on 2026-12-02 between 00:23:56Z and 00:24:04Z (each answer's `Date` header):

```sh
printf 'Authorization: Bearer %s\n' "$(tr -d '\n' < "$DISPATCH_TOKEN_FILE")" |
  curl -sS -i -H @- "$DISPATCH_URL/<request of the table below>" > raw/answers/<answer>.http
```

and redacted by

```sh
loadgen mix-redact -answer -in raw/answers/<answer>.http -out testdata/answers/<answer>.http
```

which keeps the status line and the headers, replaces each issue key with `FIXT-<n>`, each uuid
with `00000000-0000-4000-8000-<n>` and each email with `person-<n>@example.com`, the keys of the
headers first so that the issue both reference answers name is `FIXT-1` in each, and, in the body,
keeps the first item of each list, writes `<field>-redacted` for each free-text field (a name, a
summary, a session's host, machine, working directory and title) and `FIXT` for a project's key.
The `ETag` is kept as production sent it. Content-Length is the redacted body's; the references
200 came chunked, and since curl writes the body it de-chunked, its `Transfer-Encoding: chunked`
became that Content-Length, so each fixture reads as one HTTP answer (`http.ReadResponse`).

| fixture | request | status | sha256 of the raw answer |
| --- | --- | --- | --- |
| `question-map-200.http` | `api/v1/references/questions?kind=comment&id=<a comment id of a public project>` | 200, no `ETag` | `f8e7bfb2f8d6a1d3da90de8b361bdf7c63748287d5bf2e040e852504ecaa708d` |
| `references-200.http` | `api/v1/issues/<a public key>/references` | 200 with its `ETag` | `57bff8977e1eaa0859827b610384dfea9e4feb8deaa053046b40ec9250bc6290` |
| `references-304.http` | the same, with the header `If-None-Match: <that ETag>` beside the credential on standard input | 304 with the same `ETag` | `46a8fb1e08ff307763293f49b9d8f65514e047e22388a6d0971270905b614a34` |

The comment id is the first of that issue's comments, from a list of them captured beside the
answers (raw sha256 `0256922920bccbf8aac842645251c36c6e081e24bb5a29e7f771deaa43214aa7`, not kept).
