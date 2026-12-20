#!/usr/bin/env bash
# packages/envoy/scripts/scrub-github-fixture.test.sh
#
# Tests scrub-github-fixture, the scrub of a recorded GitHub webhook body for the load corpus,
# with jq and the corpus generator's scan, which each scrub runs on the body it would write (no
# network). With WEBHOOK_CORPUS set, as the Bazel target sets it to the generator binary in its
# data, each scrub runs that binary; with it unset, the test builds nothing and each scrub takes
# its own `go run` of the generator, so a run under Bazel exercises the one route and a run by
# hand the other:
#
#   1. a recorded body in, the expected body out, byte for byte: a `check_suite` `completed`
#      delivery from octokit/webhooks' payload-examples (api.github.com/check_suite/completed.payload.json
#      at aa80c24a3f55354465b8b1438d33dd5602956d0d), cut to 89 lines, whose hosts, logins, emails,
#      ids and node ids come out as fixed test values, one value for each input, and whose every
#      other value (branch, shas, names of the repository and the App, dates, the commit's message)
#      comes out as it went in;
#   2. the same body read from standard input gives the same bytes;
#   3. a comment's text: a login in another letter case, a `[bot]` login and an email in the text
#      are scrubbed to the values their own fields take; a GitHub bot's noreply email in nested
#      fields and free text takes the same login number without its `[bot]` suffix; a login that
#      ends in an id's digits, also in a field a consumer reads, and a noreply email inside a URL
#      take their scrubbed values whole; a login after the `](` of a markdown link whose text is a
#      pathless URL takes its login's value; a login made only of digits, and an email whose user
#      is made only of digits (a noreply email's included), are refused, naming the field and
#      printing no email;
#   4. a body it cannot scrub whole is refused with exit 1, writing nothing to standard output and
#      naming the field on standard error: a host outside a URL in a text, also after an `@` that
#      begins no email, the rest of a host after a URL's host that ends at a backtick, a `]` or
#      an escaped period (`\.`), and an email kept whole in a URL's query, whose scrubbed
#      `example.invalid` an `=` (in a query key) or an `&` (in a query value) follows, each
#      refused by the generator's scan, as is a bare host
#      under any public suffix outside a URL's scheme and authority, an email or a git address
#      (`mycompany.de`, and `notes.md` in a text and in a URL's path), also one written in Unicode
#      (`evil.рф`, `пример.рф`, `evil.中国`, and `evil。de` and `evil．de`, whose labels an
#      ideographic or a fullwidth full stop parts), named as the text
#      writes it, a URL that carries userinfo (whose password the refusal does not print), also
#      with an upper-case scheme or with punctuation in its password, a URL whose
#      user is an email or whose password holds an `@` (no part of either printed), a URL glued to
#      the character before it that carries userinfo, an `ssh://git@` URL glued that way, an email
#      the host rewrite makes, an `ssh://` URL of another user than git, an `ssh://git@` URL whose
#      host is an IP address, an IP address, a git address of another user than git, and the
#      recorded body of 1 with one field changed to hold a bare host; while a URL in a code span,
#      in brackets or before a sentence's full stop, `README.md`, the file name the scan's
#      exemption list holds, in a text and in a URL's path, and prose in Chinese whose sentences
#      an ideographic full stop parts, its last label no top-level domain, are scrubbed, not
#      refused; and a scan that cannot run refuses the body, writing nothing;
#   5. an input that is not one JSON object fails with exit 1, and a usage error with exit 2;
#   6. git addresses: an `ssh://git@<host>` URL, with a port and without, keeps its `git@` and
#      takes `example.invalid` for its host; GitHub's SSH address for an organization,
#      `org-<digits>@<host>:<path>`, maps its id and takes `example.invalid` for its host;
#      a login before `.git` in a clone URL is rewritten as the login's word; and a login named
#      `git`, in either letter case, leaves the `git@` user of a `git@<host>:<path>` address as
#      it is, in a text, a URL's query and a query key, while its other words still map;
#   7. ids in strings: field ids and recognized path, query and address forms share fixed
#      values, whole node ids map, and issue, pull, milestone and attempt URL numbers, avatar
#      versions, ports, SPDX license URL versions, head SHAs, compare SHA references and diff
#      hunk headers stay, also when a login is the word before such a number (`pull`,
#      `attempts`, `v`) and when a full stop ends the URL; a login equal to what the id pass
#      writes for a fragment id or an organization's address id (`issuecomment-1000001`,
#      `org-1000001`) leaves that id as the id pass wrote it, and a login named `discussion`
#      leaves GitHub's `#discussion_r` fragment prefix as it is; an unknown digits-only URL path
#      segment or query value is refused, also before a URL's trailing sentence punctuation, a
#      backtick or a `]`, where a known id maps with the punctuation kept, as does an id after the
#      `](` of a markdown link whose text is a pathless URL; and an id-equal token outside a
#      recognized id form in a field a consumer reads is refused;
#   8. mentions, `@<login>` as the generator's scan reads one: the two mentions in the summary of
#      octokit/webhooks' `check_run` `requested_action` example, whose logins no login field holds,
#      take the next numbers after the login fields, and their other words in that text take them
#      too; a mention of a login a login field holds takes that field's value, and one login in
#      mixed letter case takes one value in every mention and every word of it; a mention before
#      sentence or markdown punctuation or a `/` maps with the punctuation kept; an email's host,
#      a git address's `git@` and an `@` glued to the word before it begin no mention, so no word
#      of theirs becomes a login; an `@` before a dotted name is the scan's host to judge, not a
#      mention to map; a URL's userinfo is refused, printing no part of it, though its user is
#      mentioned elsewhere; and an `@` form the scrub cannot classify, a mention whose login is
#      made only of digits, is refused, naming its field and printing no number.
#
# It prints a PASS: or FAIL: line per property and then `scrub-github-fixture.test.sh: passed` or
# `scrub-github-fixture.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/scrub-github-fixture.test.sh
#
# Needs jq 1.7 or later, and Go when WEBHOOK_CORPUS is unset.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRUB="$SCRIPT_DIR/scrub-github-fixture"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <property> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

# scrub <name> [<arg>...] runs the scrub with its arguments and the file $WORK/<name>.in on
# standard input, keeping its output, error and exit status beside it.
scrub() {
  local name="$1"
  shift
  set +e
  bash "$SCRUB" "$@" <"$WORK/$name.in" >"$WORK/$name.out" 2>"$WORK/$name.err"
  echo "$?" >"$WORK/$name.exit"
  set -e
}
seen() { printf 'exit %s, printed %s, stderr %s' "$(cat "$WORK/$1.exit")" "$(head -c 300 "$WORK/$1.out" | tr '\n' ' ')" "$(tr '\n' '|' <"$WORK/$1.err")"; }
refused() { # <name> <field and reason the error must hold>
  [ "$(cat "$WORK/$1.exit")" = 1 ] && [ ! -s "$WORK/$1.out" ] &&
    grep -qxF "scrub-github-fixture: refused: $2" "$WORK/$1.err" && echo 0 || echo 1
}

cat >"$WORK/recorded.json" <<'EOF'
{
  "action": "completed",
  "check_suite": {
    "id": 118578147,
    "node_id": "MDEwOkNoZWNrU3VpdGUxMTg1NzgxNDc=",
    "head_branch": "changes",
    "head_sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
    "status": "completed",
    "conclusion": "success",
    "url": "https://api.github.com/repos/Codertocat/Hello-World/check-suites/118578147",
    "before": "6113728f27ae82c7b1a177c8d03f9e96e0adf246",
    "after": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
    "pull_requests": [
      {
        "url": "https://api.github.com/repos/Codertocat/Hello-World/pulls/2",
        "id": 279147437,
        "number": 2,
        "head": {
          "ref": "changes",
          "sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
          "repo": {
            "id": 186853002,
            "url": "https://api.github.com/repos/Codertocat/Hello-World",
            "name": "Hello-World"
          }
        }
      }
    ],
    "app": {
      "id": 29310,
      "node_id": "MDM6QXBwMjkzMTA=",
      "owner": {
        "login": "Octocoders",
        "id": 38302899,
        "node_id": "MDEyOk9yZ2FuaXphdGlvbjM4MzAyODk5",
        "avatar_url": "https://avatars1.githubusercontent.com/u/38302899?v=4",
        "gravatar_id": "",
        "url": "https://api.github.com/users/Octocoders",
        "html_url": "https://github.com/Octocoders",
        "type": "Organization",
        "site_admin": false
      },
      "name": "octocoders-linter",
      "external_url": "https://octocoders.io",
      "html_url": "https://github.com/apps/octocoders-linter"
    },
    "created_at": "2019-05-15T15:20:31Z",
    "head_commit": {
      "id": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
      "tree_id": "31b122c26a97cf9af023e9ddab94a82c6e77b0ea",
      "message": "Update README.md",
      "timestamp": "2019-05-15T15:20:30Z",
      "author": {
        "name": "Codertocat",
        "email": "21031067+Codertocat@users.noreply.github.com"
      },
      "committer": {
        "name": "Codertocat",
        "email": "21031067+Codertocat@users.noreply.github.com"
      }
    }
  },
  "repository": {
    "id": 186853002,
    "node_id": "MDEwOlJlcG9zaXRvcnkxODY4NTMwMDI=",
    "name": "Hello-World",
    "full_name": "Codertocat/Hello-World",
    "private": false,
    "owner": {
      "login": "Codertocat",
      "id": 21031067,
      "node_id": "MDQ6VXNlcjIxMDMxMDY3",
      "avatar_url": "https://avatars1.githubusercontent.com/u/21031067?v=4",
      "html_url": "https://github.com/Codertocat",
      "type": "User"
    },
    "html_url": "https://github.com/Codertocat/Hello-World",
    "git_url": "git://github.com/Codertocat/Hello-World.git",
    "ssh_url": "git@github.com:Codertocat/Hello-World.git",
    "clone_url": "https://github.com/Codertocat/Hello-World.git",
    "homepage": null
  },
  "sender": {
    "login": "Codertocat",
    "id": 21031067,
    "node_id": "MDQ6VXNlcjIxMDMxMDY3",
    "type": "User"
  }
}
EOF

# The logins are numbered in the order of the body's login values (the App's owner first), the
# ids and node ids in the order the body holds them; URL id paths take their field ids' values,
# while pull request numbers and avatar versions stay.
cat >"$WORK/expected.json" <<'EOF'
{
  "action": "completed",
  "check_suite": {
    "id": 1000001,
    "node_id": "SCRUBBED_NODE_ID_1",
    "head_branch": "changes",
    "head_sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
    "status": "completed",
    "conclusion": "success",
    "url": "https://example.invalid/repos/scrubbed-login-2/Hello-World/check-suites/1000001",
    "before": "6113728f27ae82c7b1a177c8d03f9e96e0adf246",
    "after": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
    "pull_requests": [
      {
        "url": "https://example.invalid/repos/scrubbed-login-2/Hello-World/pulls/2",
        "id": 1000002,
        "number": 2,
        "head": {
          "ref": "changes",
          "sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
          "repo": {
            "id": 1000003,
            "url": "https://example.invalid/repos/scrubbed-login-2/Hello-World",
            "name": "Hello-World"
          }
        }
      }
    ],
    "app": {
      "id": 1000004,
      "node_id": "SCRUBBED_NODE_ID_2",
      "owner": {
        "login": "scrubbed-login-1",
        "id": 1000005,
        "node_id": "SCRUBBED_NODE_ID_3",
        "avatar_url": "https://example.invalid/u/1000005?v=4",
        "gravatar_id": "",
        "url": "https://example.invalid/users/scrubbed-login-1",
        "html_url": "https://example.invalid/scrubbed-login-1",
        "type": "Organization",
        "site_admin": false
      },
      "name": "octocoders-linter",
      "external_url": "https://example.invalid",
      "html_url": "https://example.invalid/apps/octocoders-linter"
    },
    "created_at": "2019-05-15T15:20:31Z",
    "head_commit": {
      "id": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
      "tree_id": "31b122c26a97cf9af023e9ddab94a82c6e77b0ea",
      "message": "Update README.md",
      "timestamp": "2019-05-15T15:20:30Z",
      "author": {
        "name": "scrubbed-login-2",
        "email": "scrubbed-login-2@example.invalid"
      },
      "committer": {
        "name": "scrubbed-login-2",
        "email": "scrubbed-login-2@example.invalid"
      }
    }
  },
  "repository": {
    "id": 1000003,
    "node_id": "SCRUBBED_NODE_ID_4",
    "name": "Hello-World",
    "full_name": "scrubbed-login-2/Hello-World",
    "private": false,
    "owner": {
      "login": "scrubbed-login-2",
      "id": 1000006,
      "node_id": "SCRUBBED_NODE_ID_5",
      "avatar_url": "https://example.invalid/u/1000006?v=4",
      "html_url": "https://example.invalid/scrubbed-login-2",
      "type": "User"
    },
    "html_url": "https://example.invalid/scrubbed-login-2/Hello-World",
    "git_url": "git://example.invalid/scrubbed-login-2/Hello-World.git",
    "ssh_url": "git@example.invalid:scrubbed-login-2/Hello-World.git",
    "clone_url": "https://example.invalid/scrubbed-login-2/Hello-World.git",
    "homepage": null
  },
  "sender": {
    "login": "scrubbed-login-2",
    "id": 1000006,
    "node_id": "SCRUBBED_NODE_ID_5",
    "type": "User"
  }
}
EOF

echo "scrub-github-fixture.test.sh: 1 and 2, the recorded body by path and on standard input" >&2
: >"$WORK/by-path.in"
scrub by-path "$WORK/recorded.json"
judge "$([ "$(cat "$WORK/by-path.exit")" = 0 ] && cmp -s "$WORK/by-path.out" "$WORK/expected.json" && echo 0 || echo 1)" \
  "1: the recorded body read from its path comes out as the expected body, byte for byte" \
  "$(seen by-path); diff: $(diff "$WORK/expected.json" "$WORK/by-path.out" | head -n 12 | tr '\n' '|')"
cp "$WORK/recorded.json" "$WORK/by-stdin.in"
scrub by-stdin
judge "$([ "$(cat "$WORK/by-stdin.exit")" = 0 ] && cmp -s "$WORK/by-stdin.out" "$WORK/expected.json" && echo 0 || echo 1)" \
  "2: the same body on standard input gives the same bytes" "$(seen by-stdin)"
cp "$WORK/recorded.json" "$WORK/by-dash.in"
scrub by-dash -
judge "$([ "$(cat "$WORK/by-dash.exit")" = 0 ] && cmp -s "$WORK/by-dash.out" "$WORK/expected.json" && echo 0 || echo 1)" \
  "2: \`-\` reads standard input too" "$(seen by-dash)"

echo "scrub-github-fixture.test.sh: 3, a comment's text" >&2
cat >"$WORK/text.in" <<'EOF'
{"comment":{"user":{"login":"dependabot[bot]","id":49699333,"type":"Bot"},"body":"@Dependabot rebase; cc @codertocat (21031067+Codertocat@users.noreply.github.com), https://github.com/Codertocat/Hello-World/pull/2#issuecomment-1"},"sender":{"login":"Codertocat","id":21031067}}
EOF
cat >"$WORK/text.expected" <<'EOF'
{
  "comment": {
    "user": {
      "login": "scrubbed-login-1[bot]",
      "id": 1000001,
      "type": "Bot"
    },
    "body": "@scrubbed-login-1 rebase; cc @scrubbed-login-2 (scrubbed-login-2@example.invalid), https://example.invalid/scrubbed-login-2/Hello-World/pull/2#issuecomment-1000003"
  },
  "sender": {
    "login": "scrubbed-login-2",
    "id": 1000002
  }
}
EOF
scrub text
judge "$([ "$(cat "$WORK/text.exit")" = 0 ] && cmp -s "$WORK/text.out" "$WORK/text.expected" && echo 0 || echo 1)" \
  "3: a login in another case, a [bot] login and an email in a text take the values of their own fields" \
  "$(seen text); diff: $(diff "$WORK/text.expected" "$WORK/text.out" | tr '\n' '|')"

cat >"$WORK/bot-email.in" <<'EOF'
{"sender":{"login":"robot[bot]"},"head_commit":{"author":{"email":"123+robot[bot]@users.noreply.github.com"},"committer":{"email":"robot[bot]@users.noreply.github.com"}},"comment":{"body":"Contact 123+robot[bot]@users.noreply.github.com or robot[bot]@users.noreply.github.com; cc human@example.com."}}
EOF
cat >"$WORK/bot-email.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1[bot]"
  },
  "head_commit": {
    "author": {
      "email": "scrubbed-login-1@example.invalid"
    },
    "committer": {
      "email": "scrubbed-login-1@example.invalid"
    }
  },
  "comment": {
    "body": "Contact scrubbed-login-1@example.invalid or scrubbed-login-1@example.invalid; cc scrubbed-login-2@example.invalid."
  }
}
EOF
scrub bot-email
judge "$([ "$(cat "$WORK/bot-email.exit")" = 0 ] && cmp -s "$WORK/bot-email.out" "$WORK/bot-email.expected" && echo 0 || echo 1)" \
  "3: a bot's noreply email in nested fields and free text reuses its login number without the bot suffix" \
  "$(seen bot-email); diff: $(diff "$WORK/bot-email.expected" "$WORK/bot-email.out" | tr '\n' '|')"

# The id pass keeps each login's word and each email whole, so a login that ends in an id's
# digits, and an email inside a URL, take their scrubbed values whole.
printf '%s\n' '{"installation":{"id":1},"sender":{"login":"synthuser-1","html_url":"https://github.com/synthuser-1"},"check_run":{"output":{"summary":"thanks @synthuser-1 and synthuser-1"}}}' >"$WORK/login-digits.in"
cat >"$WORK/login-digits.expected" <<'EOF'
{
  "installation": {
    "id": 1000001
  },
  "sender": {
    "login": "scrubbed-login-1",
    "html_url": "https://example.invalid/scrubbed-login-1"
  },
  "check_run": {
    "output": {
      "summary": "thanks @scrubbed-login-1 and scrubbed-login-1"
    }
  }
}
EOF
scrub login-digits
judge "$([ "$(cat "$WORK/login-digits.exit")" = 0 ] && cmp -s "$WORK/login-digits.out" "$WORK/login-digits.expected" && echo 0 || echo 1)" \
  "3: a login that ends in an id's digits takes its own value in a URL and a text, and the id maps apart" \
  "$(seen login-digits); diff: $(diff "$WORK/login-digits.expected" "$WORK/login-digits.out" | tr '\n' '|')"
printf '%s\n' '{"sender":{"login":"octo","id":21031067},"check_run":{"output":{"summary":"https://github.com/o/r/commits?author=21031067+octo@users.noreply.github.com"}}}' >"$WORK/url-email.in"
cat >"$WORK/url-email.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1",
    "id": 1000001
  },
  "check_run": {
    "output": {
      "summary": "https://example.invalid/o/r/commits?author=scrubbed-login-1@example.invalid"
    }
  }
}
EOF
scrub url-email
judge "$([ "$(cat "$WORK/url-email.exit")" = 0 ] && cmp -s "$WORK/url-email.out" "$WORK/url-email.expected" && echo 0 || echo 1)" \
  "3: a noreply email inside a URL's query takes its login's value, the id in its local part included" \
  "$(seen url-email); diff: $(diff "$WORK/url-email.expected" "$WORK/url-email.out" | tr '\n' '|')"
# The same login in a field a consumer reads: the id pass keeps its word whole, so its digits are
# no number that equals an id.
printf '%s\n' '{"installation":{"id":1},"sender":{"login":"synthuser-1"},"comment":{"body":"thanks @synthuser-1"}}' >"$WORK/login-digits-consumer.in"
cat >"$WORK/login-digits-consumer.expected" <<'EOF'
{
  "installation": {
    "id": 1000001
  },
  "sender": {
    "login": "scrubbed-login-1"
  },
  "comment": {
    "body": "thanks @scrubbed-login-1"
  }
}
EOF
scrub login-digits-consumer
judge "$([ "$(cat "$WORK/login-digits-consumer.exit")" = 0 ] && cmp -s "$WORK/login-digits-consumer.out" "$WORK/login-digits-consumer.expected" && echo 0 || echo 1)" \
  "3: a login that ends in an id's digits, in a field a consumer reads, takes its own value and is no id-equal number" \
  "$(seen login-digits-consumer); diff: $(diff "$WORK/login-digits-consumer.expected" "$WORK/login-digits-consumer.out" | tr '\n' '|')"
# A pathless URL's authority ends at the `]` of a markdown link, where the generator's scan ends
# it, so a login after the `](` that opens the link's target is a login's word.
printf '%s\n' '{"id":5,"sender":{"login":"alice"},"t":"see [https://github.com](alice/repo) and [https://github.com](alice)"}' >"$WORK/link-login.in"
cat >"$WORK/link-login.expected" <<'EOF'
{
  "id": 1000001,
  "sender": {
    "login": "scrubbed-login-1"
  },
  "t": "see [https://example.invalid](scrubbed-login-1/repo) and [https://example.invalid](scrubbed-login-1)"
}
EOF
scrub link-login
judge "$([ "$(cat "$WORK/link-login.exit")" = 0 ] && cmp -s "$WORK/link-login.out" "$WORK/link-login.expected" && echo 0 || echo 1)" \
  "3: a login after the ]( of a markdown link whose text is a pathless URL takes its login's value" \
  "$(seen link-login); diff: $(diff "$WORK/link-login.expected" "$WORK/link-login.out" | tr '\n' '|')"
# A login, or an email's user, made only of digits is refused: in a text the scrub cannot tell
# its word from a number that the id pass maps or keeps. The email refusal prints no email.
printf '%s\n' '{"id":5,"sender":{"login":"1000001"},"t":"run https://github.com/o/r/actions/runs/5 and 5"}' >"$WORK/login-only-digits.in"
scrub login-only-digits
judge "$(refused login-only-digits '.sender.login: a login made only of digits, which the scrub cannot tell from a number')" \
  "3: a login made only of digits is refused, naming its field" "$(seen login-only-digits)"
printf '%s\n' '{"id":5,"t":"run https://github.com/o/r/actions/runs/5 and mail 1000001@example.com","u":"from 21+1000002[bot]@users.noreply.github.com"}' >"$WORK/email-only-digits.in"
scrub email-only-digits
judge "$([ "$(refused email-only-digits '.t: an email whose user is made only of digits, which the scrub cannot tell from a number')" = 0 ] && [ "$(refused email-only-digits '.u: an email whose user is made only of digits, which the scrub cannot tell from a number')" = 0 ] && ! grep -qF '@' "$WORK/email-only-digits.err" && echo 0 || echo 1)" \
  "3: an email whose user is made only of digits, a noreply email's included, is refused, naming its field and printing no email" "$(seen email-only-digits)"

echo "scrub-github-fixture.test.sh: 4, bodies it cannot scrub whole" >&2
printf '%s\n' '{"pull_request":{"number":2,"body":"mirrored at github.com/Codertocat/Hello-World"}}' >"$WORK/bare-host.in"
scrub bare-host
judge "$(refused bare-host '.pull_request.body: a host other than example.invalid (github.com)')" \
  "4: a host outside a URL in a text is refused, naming its field" "$(seen bare-host)"
# An `@` that begins no email does not hide the host after it.
printf '%s\n' '{"body":"write to <name>@github.com or @api.github.com"}' >"$WORK/bare-host-at.in"
scrub bare-host-at
judge "$([ "$(refused bare-host-at '.body: a host other than example.invalid (github.com)')" = 0 ] && [ "$(refused bare-host-at '.body: a host other than example.invalid (api.github.com)')" = 0 ] && echo 0 || echo 1)" \
  "4: a host after an @ that begins no email is refused, naming its field" "$(seen bare-host-at)"
# A name under a public suffix is found wherever it starts: the rest of a host after a URL's host
# that ends at a backtick, a `]` or an escaped period (`\.`) is refused.
cat >"$WORK/bare-host-after-url.in" <<'EOF'
{"body":"use `https://api.github.com`.corp.mycompany.com/x and [https://github.com].internal.mycorp.io/y and ^https://hooks\\.corp-internal\\.mycompany\\.com/"}
EOF
scrub bare-host-after-url
judge "$([ "$(refused bare-host-after-url '.body: a host other than example.invalid (corp.mycompany.com)')" = 0 ] && [ "$(refused bare-host-after-url '.body: a host other than example.invalid (internal.mycorp.io)')" = 0 ] && [ "$(refused bare-host-after-url '.body: a host other than example.invalid (example.invalid\.corp-internal\.mycompany\.com)')" = 0 ] && echo 0 || echo 1)" \
  "4: the rest of a host after a URL's host that ends at a backtick, a ] or an escaped period is refused, naming its field" "$(seen bare-host-after-url)"
# An email in a URL's query key is kept whole, so no login rewrite breaks it, and the email
# rewrite writes its host as example.invalid; the generator's scan then refuses the `=` or `&`
# after that host, since only a path, query or fragment, a `](`, or closing punctuation before
# whitespace or the end of the text may follow example.invalid.
printf '%s\n' '{"id":5,"t":"mail alice@corp.com, see https://github.com/x?alice@corp.com=5"}' >"$WORK/query-key-email.in"
scrub query-key-email
judge "$(refused query-key-email '.t: a host other than example.invalid (example.invalid=1000001)')" \
  "4: an email kept whole in a URL's query key is refused by the scan for the = after its example.invalid, naming its field" "$(seen query-key-email)"
printf '%s\n' '{"id":5,"t":"mail alice@corp.com, see https://github.com/x?u=alice@corp.com&v=1"}' >"$WORK/query-value-email.in"
scrub query-value-email
judge "$(refused query-value-email '.t: a host other than example.invalid (example.invalid&v=1)')" \
  "4: an email kept whole in a URL's query value is refused by the scan for the & after its example.invalid, naming its field" "$(seen query-value-email)"
# A host outside a URL, an email or a git address is refused under any public suffix, through
# the generator's scan, and so is a file name that its exemption list does not hold.
for row in 'cc-host see mycompany.de for details|mycompany.de' 'cc-www see https://github.com/x then www.evil.de|evil.de' 'cc-scheme-relative //evil.de/x|evil.de' 'cc-newline see https://github.com/x\n.corp.mycompany.de|corp.mycompany.de' 'cc-file see notes.md|notes.md'; do
  name=${row%% *} rest=${row#* } text=${rest%|*} host=${rest##*|}
  printf '{"body":"%s"}\n' "$text" >"$WORK/$name.in"
  scrub "$name"
  judge "$([ "$(cat "$WORK/$name.exit")" = 1 ] && [ ! -s "$WORK/$name.out" ] && grep '^scrub-github-fixture: refused: \.body: ' "$WORK/$name.err" | grep -qF "$host" && echo 0 || echo 1)" \
    "4: a host under any public suffix outside a URL, an email or a git address is refused, naming its field and host ($host in: $text)" "$(seen "$name")"
done
# A host written in Unicode is refused too: a label may hold letters of any script, the scan
# judges the name by its IDNA form, and an ideographic or a fullwidth full stop parts labels as
# `.` does. The refusal names the host as the text writes it.
for row in 'idn-cyrillic-tld see evil.рф now|evil.рф' 'idn-cyrillic-name see пример.рф|пример.рф' 'idn-chinese-tld see evil.中国 now|evil.中国' 'idn-ideographic-stop see evil。de now|evil。de' 'idn-fullwidth-stop see evil．de now|evil．de'; do
  name=${row%% *} rest=${row#* } text=${rest%|*} host=${rest##*|}
  printf '{"body":"%s"}\n' "$text" >"$WORK/$name.in"
  scrub "$name"
  judge "$(refused "$name" ".body: a host other than example.invalid ($host)")" \
    "4: a host written in Unicode outside a URL, an email or a git address is refused, naming its field and host ($host in: $text)" "$(seen "$name")"
done
# A file name that the scan's exemption list holds, as written, names no host: the body is written.
printf '%s\n' '{"body":"see README.md"}' >"$WORK/readme.in"
cat >"$WORK/readme.expected" <<'EOF'
{
  "body": "see README.md"
}
EOF
scrub readme
judge "$([ "$(cat "$WORK/readme.exit")" = 0 ] && cmp -s "$WORK/readme.out" "$WORK/readme.expected" && echo 0 || echo 1)" \
  "4: README.md in a text, the file name the scan's exemption list holds, is written, not refused" \
  "$(seen readme); diff: $(diff "$WORK/readme.expected" "$WORK/readme.out" | tr '\n' '|')"
# The scan reads a URL's path, query and fragment as it reads any other text: a file name under a
# public suffix in a URL's path is refused, and README.md there, which the exemption list holds,
# is written with the URL's host scrubbed.
printf '%s\n' '{"body":"see https://github.com/o/r/blob/main/notes.md"}' >"$WORK/path-file.in"
scrub path-file
judge "$(refused path-file '.body: a host other than example.invalid (notes.md)')" \
  "4: a file name under a public suffix in a URL's path is refused, naming its field and the file name" "$(seen path-file)"
printf '%s\n' '{"body":"see https://github.com/o/r/blob/main/README.md"}' >"$WORK/path-readme.in"
cat >"$WORK/path-readme.expected" <<'EOF'
{
  "body": "see https://example.invalid/o/r/blob/main/README.md"
}
EOF
scrub path-readme
judge "$([ "$(cat "$WORK/path-readme.exit")" = 0 ] && cmp -s "$WORK/path-readme.out" "$WORK/path-readme.expected" && echo 0 || echo 1)" \
  "4: README.md in a URL's path, the file name the scan's exemption list holds, is written with the URL's host scrubbed, not refused" \
  "$(seen path-readme); diff: $(diff "$WORK/path-readme.expected" "$WORK/path-readme.out" | tr '\n' '|')"
# Prose in Chinese whose sentences an ideographic full stop parts holds a dotted name whose last
# label is no top-level domain, so it names no host: the body is written.
printf '%s\n' '{"body":"这是测试。这是第二句。"}' >"$WORK/chinese-prose.in"
cat >"$WORK/chinese-prose.expected" <<'EOF'
{
  "body": "这是测试。这是第二句。"
}
EOF
scrub chinese-prose
judge "$([ "$(cat "$WORK/chinese-prose.exit")" = 0 ] && cmp -s "$WORK/chinese-prose.out" "$WORK/chinese-prose.expected" && echo 0 || echo 1)" \
  "4: prose in Chinese whose sentences an ideographic full stop parts, its last label no top-level domain, is written, not refused" \
  "$(seen chinese-prose); diff: $(diff "$WORK/chinese-prose.expected" "$WORK/chinese-prose.out" | tr '\n' '|')"
# A scan that cannot run refuses the body: the scrub fails closed and writes nothing.
cp "$WORK/readme.in" "$WORK/no-scan.in"
(
  export WEBHOOK_CORPUS="$WORK/no-such-generator"
  scrub no-scan
)
judge "$([ "$(cat "$WORK/no-scan.exit")" = 1 ] && [ ! -s "$WORK/no-scan.out" ] && grep -q "^scrub-github-fixture: could not run the generator's scan: " "$WORK/no-scan.err" && echo 0 || echo 1)" \
  "4: a scan that cannot run refuses the body, writing nothing" "$(seen no-scan)"
# A URL in a code span, in brackets or before a sentence's full stop leaves no host behind.
cat >"$WORK/url-closing.in" <<'EOF'
{"t":"see `https://github.com/x`, [https://github.com] and https://github.com."}
EOF
cat >"$WORK/url-closing.expected" <<'EOF'
{
  "t": "see `https://example.invalid/x`, [https://example.invalid] and https://example.invalid."
}
EOF
scrub url-closing
judge "$([ "$(cat "$WORK/url-closing.exit")" = 0 ] && cmp -s "$WORK/url-closing.out" "$WORK/url-closing.expected" && echo 0 || echo 1)" \
  "4: a URL in a code span, in brackets or before a full stop is scrubbed, not refused" \
  "$(seen url-closing); diff: $(diff "$WORK/url-closing.expected" "$WORK/url-closing.out" | tr '\n' '|')"
# The URL is put together from its parts: the leak check refuses a line that spells a URL whose
# userinfo holds a password, this test's own placeholder included.
password=not-a-real-password
at='@'
jq -nc --arg url "https://Codertocat:${password}${at}github.com/Codertocat/Hello-World.git" --arg ported "https://Codertocat:${password}${at}example.invalid:8443/path" '{repository: {clone_url: $url, mirror_url: $ported}}' >"$WORK/userinfo.in"
scrub userinfo
judge "$([ "$(refused userinfo '.repository.clone_url: a URL that carries userinfo')" = 0 ] && [ "$(refused userinfo '.repository.mirror_url: a URL that carries userinfo')" = 0 ] && ! grep -q 'not-a-real-password' "$WORK/userinfo.err" && echo 0 || echo 1)" \
  "4: a URL that carries userinfo, with a port or without, is refused, naming its field and printing no password" "$(seen userinfo)"
# A URL's userinfo runs to its last `@`: a user that is an email and a password that holds a raw
# `@` are refused whole, and no refusal prints a part of either.
user=not-a-real-user
jq -nc --arg email_user "https://${user}${at}corp.example:${password}${at}example.invalid:8443/x" --arg at_password "https://${user}:${password}${at}${password}-tail${at}example.invalid:8443/x" '{repository: {mirror_url: $email_user, clone_url: $at_password}}' >"$WORK/userinfo-at.in"
scrub userinfo-at
judge "$([ "$(refused userinfo-at '.repository.mirror_url: a URL that carries userinfo')" = 0 ] && [ "$(refused userinfo-at '.repository.clone_url: a URL that carries userinfo')" = 0 ] && ! grep -qF -e 'not-a-real' -e 'tail' -e 'corp' "$WORK/userinfo-at.err" && echo 0 || echo 1)" \
  "4: a URL whose user is an email, or whose password holds a raw @, is refused, printing no part of its user or password" "$(seen userinfo-at)"
# An upper-case scheme, and punctuation in a password before its `@`, are read as userinfo too.
jq -nc --arg url "HTTPS://${user}:${password}${at}GITHUB.COM/x" '{repository: {mirror_url: $url}}' >"$WORK/userinfo-upper.in"
scrub userinfo-upper
judge "$([ "$(refused userinfo-upper '.repository.mirror_url: a URL that carries userinfo')" = 0 ] && ! grep -qF -e 'not-a-real' -e 'real-user' -e 'real-password' "$WORK/userinfo-upper.err" && echo 0 || echo 1)" \
  "4: a URL with an upper-case scheme that carries userinfo is refused, printing no part of its user or password" "$(seen userinfo-upper)"
jq -nc --arg body "see https://${user}:${password});${password}-tail${at}github.com/x now" '{comment: {body: $body}}' >"$WORK/userinfo-punctuation.in"
scrub userinfo-punctuation
judge "$([ "$(refused userinfo-punctuation '.comment.body: a URL that carries userinfo')" = 0 ] && ! grep -qF -e 'not-a-real' -e 'real-user' -e 'real-password' -e 'tail' "$WORK/userinfo-punctuation.err" && echo 0 || echo 1)" \
  "4: a URL whose password holds punctuation before its @ is refused, printing no part of its user or password" "$(seen userinfo-punctuation)"
jq -nc --arg body "see -https://user:${password}${at}example.invalid/x now" '{comment: {body: $body}}' >"$WORK/userinfo-glued.in"
scrub userinfo-glued
judge "$([ "$(refused userinfo-glued '.comment.body: a URL that carries userinfo')" = 0 ] && ! grep -qF 'not-a-real' "$WORK/userinfo-glued.err" && echo 0 || echo 1)" \
  "4: a URL glued to the character before it that carries userinfo is refused, printing no password" "$(seen userinfo-glued)"
printf '%s\n' '{"comment":{"body":"see -ssh://git@github.com/Codertocat/Hello-World.git"}}' >"$WORK/ssh-glued.in"
scrub ssh-glued
judge "$(refused ssh-glued '.comment.body: a URL that carries userinfo')" \
  "4: an ssh://git@ URL glued to the character before it, whose host the URL rewrite does not reach, is refused" "$(seen ssh-glued)"
# The host rewrite turns this URL's userinfo into an email the body did not hold.
jq -nc --arg url "ssh://git${at}${user}${at}corp.example/x" '{repository: {mirror_url: $url}}' >"$WORK/unmapped-email.in"
scrub unmapped-email
judge "$([ "$(refused unmapped-email '.repository.mirror_url: a URL that carries userinfo')" = 0 ] && [ "$(refused unmapped-email '.repository.mirror_url: an email the scrub did not map')" = 0 ] && ! grep -qF -e 'not-a-real' -e 'corp' "$WORK/unmapped-email.err" && echo 0 || echo 1)" \
  "4: an email the host rewrite makes is refused rather than written empty, printing no part of it" "$(seen unmapped-email)"
printf '%s\n' '{"repository":{"ssh_url":"ssh://deploy@github.com/Codertocat/Hello-World.git"}}' >"$WORK/ssh-user.in"
scrub ssh-user
judge "$(refused ssh-user '.repository.ssh_url: a URL that carries userinfo')" \
  "4: an ssh URL of another user than git is refused, naming its field" "$(seen ssh-user)"
printf '%s\n' '{"repository":{"ssh_url":"ssh://git@[2001:db8::1]:22/Codertocat/Hello-World.git"}}' >"$WORK/ssh-ip.in"
scrub ssh-ip
judge "$(refused ssh-ip ".repository.ssh_url: an IP address as a URL's host")" \
  "4: an ssh://git@ URL whose host is an IP address is refused, naming its field" "$(seen ssh-ip)"
printf '%s\n' '{"hook":{"config":{"url":"http://192.0.2.10/webhook"}}}' >"$WORK/ip.in"
scrub ip
judge "$(refused ip '.hook.config.url: an IP address (192.0.2.10)')" \
  "4: an IP address is refused, naming its field" "$(seen ip)"
printf '%s\n' '{"repository":{"ssh_url":"deploy@github.com:Codertocat/Hello-World.git"}}' >"$WORK/scp.in"
scrub scp
judge "$(refused scp '.repository.ssh_url: an address deploy@<host>: whose user is not git')" \
  "4: a git address of another user than git is refused, naming its field" "$(seen scp)"
jq '.repository.homepage = "see octocoders.io"' "$WORK/recorded.json" >"$WORK/recorded-bare-host.in"
scrub recorded-bare-host
judge "$([ "$(refused recorded-bare-host '.repository.homepage: a host other than example.invalid (octocoders.io)')" = 0 ] && [ "$(grep -c '^scrub-github-fixture: refused: ' "$WORK/recorded-bare-host.err")" = 1 ] && echo 0 || echo 1)" \
  "4: the recorded body with one bare host is refused whole, naming that field alone" \
  "$(seen recorded-bare-host)"

echo "scrub-github-fixture.test.sh: 5, inputs that are not one JSON object, and usage" >&2
printf 'not json\n' >"$WORK/not-json.in"
scrub not-json
judge "$([ "$(cat "$WORK/not-json.exit")" = 1 ] && [ ! -s "$WORK/not-json.out" ] && grep -q '^scrub-github-fixture: jq could not read the input as JSON' "$WORK/not-json.err" && echo 0 || echo 1)" \
  "5: an input that is not JSON fails with exit 1" "$(seen not-json)"
printf '%s\n%s\n' '{"a":1}' '{"b":2}' >"$WORK/two.in"
scrub two
judge "$(refused two 'the input holds 2 JSON values, not one')" \
  "5: an input of two JSON values fails with exit 1" "$(seen two)"
printf '%s\n' '["https://github.com"]' >"$WORK/array.in"
scrub array
judge "$(refused array '.: the body is a JSON array, not an object')" \
  "5: a body that is not an object fails with exit 1" "$(seen array)"
: >"$WORK/usage.in"
scrub usage "$WORK/recorded.json" "$WORK/recorded.json"
judge "$([ "$(cat "$WORK/usage.exit")" = 2 ] && [ ! -s "$WORK/usage.out" ] && grep -q '^usage: scrub-github-fixture' "$WORK/usage.err" && echo 0 || echo 1)" \
  "5: two arguments are a usage error, exit 2" "$(seen usage)"

echo "scrub-github-fixture.test.sh: 6, git addresses" >&2
printf '%s\n' '{"repository":{"owner":{"login":"github"},"git_url":"git://github.com/github/hello-world.git","ssh_url":"ssh://git@localhost:3035/github/hello-world.git","mirror_url":"ssh://git@github.com/github/hello-world.git"}}' >"$WORK/ssh-git.in"
cat >"$WORK/ssh-git.expected" <<'EOF'
{
  "repository": {
    "owner": {
      "login": "scrubbed-login-1"
    },
    "git_url": "git://example.invalid/scrubbed-login-1/hello-world.git",
    "ssh_url": "ssh://git@example.invalid:3035/scrubbed-login-1/hello-world.git",
    "mirror_url": "ssh://git@example.invalid/scrubbed-login-1/hello-world.git"
  }
}
EOF
scrub ssh-git
judge "$([ "$(cat "$WORK/ssh-git.exit")" = 0 ] && cmp -s "$WORK/ssh-git.out" "$WORK/ssh-git.expected" && echo 0 || echo 1)" \
  "6: an ssh://git@ URL keeps its git@ and takes example.invalid for its host, its port kept, and git is taken for no login" \
  "$(seen ssh-git); diff: $(diff "$WORK/ssh-git.expected" "$WORK/ssh-git.out" | tr '\n' '|')"
printf '%s\n' '{"repository":{"owner":{"login":"octo-org"},"ssh_url":"org-6811672@github.com:octo-org/octo-repo.git"}}' >"$WORK/org-ssh.in"
cat >"$WORK/org-ssh.expected" <<'EOF'
{
  "repository": {
    "owner": {
      "login": "scrubbed-login-1"
    },
    "ssh_url": "org-1000001@example.invalid:scrubbed-login-1/octo-repo.git"
  }
}
EOF
scrub org-ssh
judge "$([ "$(cat "$WORK/org-ssh.exit")" = 0 ] && cmp -s "$WORK/org-ssh.out" "$WORK/org-ssh.expected" && echo 0 || echo 1)" \
  "6: an organization's org-<digits>@<host>: address maps its id and takes example.invalid for its host" \
  "$(seen org-ssh); diff: $(diff "$WORK/org-ssh.expected" "$WORK/org-ssh.out" | tr '\n' '|')"
printf '%s\n' '{"repository":{"name":"electron","full_name":"electron/electron","owner":{"login":"electron"},"clone_url":"https://github.com/electron/electron.git","ssh_url":"git@github.com:electron/electron.git","description":"electron.gitkeep stays"}}' >"$WORK/login-git.in"
cat >"$WORK/login-git.expected" <<'EOF'
{
  "repository": {
    "name": "scrubbed-login-1",
    "full_name": "scrubbed-login-1/scrubbed-login-1",
    "owner": {
      "login": "scrubbed-login-1"
    },
    "clone_url": "https://example.invalid/scrubbed-login-1/scrubbed-login-1.git",
    "ssh_url": "git@example.invalid:scrubbed-login-1/scrubbed-login-1.git",
    "description": "electron.gitkeep stays"
  }
}
EOF
scrub login-git
judge "$([ "$(cat "$WORK/login-git.exit")" = 0 ] && cmp -s "$WORK/login-git.out" "$WORK/login-git.expected" && echo 0 || echo 1)" \
  "6: a login before .git in a clone URL is rewritten, and before .gitkeep is not" \
  "$(seen login-git); diff: $(diff "$WORK/login-git.expected" "$WORK/login-git.out" | tr '\n' '|')"
printf '%s\n' '{"sender":{"login":"git","id":3},"t":"clone git@github.com:o/r.git or ssh://git@github.com/o/r, by git"}' >"$WORK/login-named-git.in"
cat >"$WORK/login-named-git.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1",
    "id": 1000001
  },
  "t": "clone git@example.invalid:o/r.git or ssh://git@example.invalid/o/r, by scrubbed-login-1"
}
EOF
scrub login-named-git
judge "$([ "$(cat "$WORK/login-named-git.exit")" = 0 ] && cmp -s "$WORK/login-named-git.out" "$WORK/login-named-git.expected" && echo 0 || echo 1)" \
  "6: a login named git leaves the git@ of a git address and of an ssh:// URL as it is, and maps everywhere else" \
  "$(seen login-named-git); diff: $(diff "$WORK/login-named-git.expected" "$WORK/login-named-git.out" | tr '\n' '|')"
# A git address's `git@` is the protocol's user, not a login's word: a login named `Git` leaves
# it as `git` does, and a login named `git` still maps in a mention, a `full_name` and a clone
# path while a git address in a URL's query or query key keeps its `git@`.
jq -c '.sender.login = "Git"' "$WORK/login-named-git.in" >"$WORK/login-named-git-upper.in"
scrub login-named-git-upper
judge "$([ "$(cat "$WORK/login-named-git-upper.exit")" = 0 ] && cmp -s "$WORK/login-named-git-upper.out" "$WORK/login-named-git.expected" && echo 0 || echo 1)" \
  "6: a login named Git leaves the git@ of a git address and of an ssh:// URL as it is, and maps everywhere else" \
  "$(seen login-named-git-upper); diff: $(diff "$WORK/login-named-git.expected" "$WORK/login-named-git-upper.out" | tr '\n' '|')"
printf '%s\n' '{"sender":{"login":"git","id":3},"repository":{"full_name":"git/git","ssh_url":"git@github.com:git/git.git"},"t":"thanks @git, see https://github.com/x?u=git@github.com:o/r"}' >"$WORK/login-named-git-words.in"
cat >"$WORK/login-named-git-words.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1",
    "id": 1000001
  },
  "repository": {
    "full_name": "scrubbed-login-1/scrubbed-login-1",
    "ssh_url": "git@example.invalid:scrubbed-login-1/scrubbed-login-1.git"
  },
  "t": "thanks @scrubbed-login-1, see https://example.invalid/x?u=git@example.invalid:o/r"
}
EOF
scrub login-named-git-words
judge "$([ "$(cat "$WORK/login-named-git-words.exit")" = 0 ] && cmp -s "$WORK/login-named-git-words.out" "$WORK/login-named-git-words.expected" && echo 0 || echo 1)" \
  "6: a login named git still maps in a mention, a full_name and a clone path, and leaves the git@ of a git address in a URL's query" \
  "$(seen login-named-git-words); diff: $(diff "$WORK/login-named-git-words.expected" "$WORK/login-named-git-words.out" | tr '\n' '|')"
jq -c '.sender.login = "Git"' "$WORK/login-named-git-words.in" >"$WORK/login-named-git-words-upper.in"
scrub login-named-git-words-upper
judge "$([ "$(cat "$WORK/login-named-git-words-upper.exit")" = 0 ] && cmp -s "$WORK/login-named-git-words-upper.out" "$WORK/login-named-git-words.expected" && echo 0 || echo 1)" \
  "6: a login named Git still maps in a mention, a full_name and a clone path, and leaves the git@ of a git address in a URL's query" \
  "$(seen login-named-git-words-upper); diff: $(diff "$WORK/login-named-git-words.expected" "$WORK/login-named-git-words-upper.out" | tr '\n' '|')"
# A query key before a numeric value is written as the login's words are, and keeps a git
# address's `git@` too.
printf '%s\n' '{"sender":{"login":"git","id":5},"t":"https://github.com/x?git@github.com:o/r=5"}' >"$WORK/login-named-git-key.in"
cat >"$WORK/login-named-git-key.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1",
    "id": 1000001
  },
  "t": "https://example.invalid/x?git@example.invalid:o/r=1000001"
}
EOF
scrub login-named-git-key
judge "$([ "$(cat "$WORK/login-named-git-key.exit")" = 0 ] && cmp -s "$WORK/login-named-git-key.out" "$WORK/login-named-git-key.expected" && echo 0 || echo 1)" \
  "6: a login named git leaves the git@ of a git address in a URL's query key as it is" \
  "$(seen login-named-git-key); diff: $(diff "$WORK/login-named-git-key.expected" "$WORK/login-named-git-key.out" | tr '\n' '|')"

echo "scrub-github-fixture.test.sh: 7, ids in strings and numbers that stay" >&2
cat >"$WORK/string-ids.in" <<'EOF'
{
  "installation": {
    "id": 1
  },
  "workflow_job": {
    "runner_id": 5,
    "runner_name": "GitHub Actions 5",
    "check_run_url": "https://api.github.com/check-runs/4?id=4"
  },
  "user": {
    "id": 21031067,
    "node_id": "MDQ6VXNlcjIxMDMxMDY3",
    "login": "octocat",
    "avatar_url": "https://avatars1.githubusercontent.com/u/21031067?v=1"
  },
  "check_run_id": 4,
  "check_suite_id": 2,
  "links": "org-6811672@github.com:o/r.git https://avatars1.githubusercontent.com/u/38302899?v=1 https://github.com/o/r/actions/runs/1291536064 https://api.github.com/repos/o/r/jobs/1291536064",
  "query_url": "https://api.github.com/x?id=77&repository_id=77&owner_id=21031067&other=21031067&v=1",
  "ssh_url": "org-21031067@github.com:o/r.git",
  "number_paths": "https://api.github.com/repos/o/r/milestones/1 https://github.com/o/r/milestone/1 https://github.com/o/r/issues/1 https://github.com/o/r/pull/1 https://api.github.com/repos/o/r/pulls/1 https://api.github.com/repos/o/r/actions/runs/1291536064/attempts/1",
  "discussion_url": "https://github.com/o/r/discussions/1",
  "port_url": "ssh://git@localhost:5/o/r.git",
  "head_sha": "d6fde92930d4715a2b49857d24b940956b26d2d3",
  "compare_url": "https://github.com/o/r/compare/6113728f27ae82c7b1a177c8d03f9e96e0adf246...0000000000000000000000000000000000000000",
  "short_compare_url": "https://github.com/o/r/compare/000000000000...d6fde92930d4",
  "diff_hunk": "@@ -1 +1 @@",
  "text": "1 5 21031067 v1.0 avatars1 a5 5a",
  "node_text": "MDQ6VXNlcjIxMDMxMDY3",
  "email": "999+octocat@users.noreply.github.com",
  "noreply_id_text": "999",
  "number": 1,
  "run_number": 5,
  "run_attempt": 1,
  "size": 5
}
EOF
cat >"$WORK/string-ids.expected" <<'EOF'
{
  "installation": {
    "id": 1000001
  },
  "workflow_job": {
    "runner_id": 1000002,
    "runner_name": "GitHub Actions 1000002",
    "check_run_url": "https://example.invalid/check-runs/1000004?id=1000004"
  },
  "user": {
    "id": 1000003,
    "node_id": "SCRUBBED_NODE_ID_1",
    "login": "scrubbed-login-1",
    "avatar_url": "https://example.invalid/u/1000003?v=1"
  },
  "check_run_id": 1000004,
  "check_suite_id": 1000005,
  "links": "org-1000008@example.invalid:o/r.git https://example.invalid/u/1000006?v=1 https://example.invalid/o/r/actions/runs/1000007 https://example.invalid/repos/o/r/jobs/1000007",
  "query_url": "https://example.invalid/x?id=1000009&repository_id=1000009&owner_id=1000003&other=1000003&v=1",
  "ssh_url": "org-1000003@example.invalid:o/r.git",
  "number_paths": "https://example.invalid/repos/o/r/milestones/1 https://example.invalid/o/r/milestone/1 https://example.invalid/o/r/issues/1 https://example.invalid/o/r/pull/1 https://example.invalid/repos/o/r/pulls/1 https://example.invalid/repos/o/r/actions/runs/1000007/attempts/1",
  "discussion_url": "https://example.invalid/o/r/discussions/1000001",
  "port_url": "ssh://git@example.invalid:5/o/r.git",
  "head_sha": "d6fde92930d4715a2b49857d24b940956b26d2d3",
  "compare_url": "https://example.invalid/o/r/compare/6113728f27ae82c7b1a177c8d03f9e96e0adf246...0000000000000000000000000000000000000000",
  "short_compare_url": "https://example.invalid/o/r/compare/000000000000...d6fde92930d4",
  "diff_hunk": "@@ -1 +1 @@",
  "text": "1000001 1000002 1000003 v1.0 avatars1 a5 5a",
  "node_text": "SCRUBBED_NODE_ID_1",
  "email": "scrubbed-login-1@example.invalid",
  "noreply_id_text": "1000010",
  "number": 1,
  "run_number": 5,
  "run_attempt": 1,
  "size": 5
}
EOF
scrub string-ids
judge "$([ "$(cat "$WORK/string-ids.exit")" = 0 ] && cmp -s "$WORK/string-ids.out" "$WORK/string-ids.expected" && echo 0 || echo 1)" \
  "7: string ids share their field or form value, while number paths, versions, ports, SHAs, diff hunks and non-id numbers stay" \
  "$(seen string-ids); diff: $(diff "$WORK/string-ids.expected" "$WORK/string-ids.out" | tr '\n' '|')"
printf '%s\n' '{"url":"https://api.github.com/repos/o/r/widgets/77"}' >"$WORK/unknown-id.in"
scrub unknown-id
judge "$(refused unknown-id '.url: a number the scrub cannot tell is an id (widgets/77)')" \
  "7: an unknown digits-only URL path segment is refused, naming its field and writing nothing" \
  "$(seen unknown-id)"
printf '%s\n' '{"url":"https://api.github.com/x?mystery=77"}' >"$WORK/unknown-query-id.in"
scrub unknown-query-id
judge "$(refused unknown-query-id '.url: a number the scrub cannot tell is an id (mystery=77)')" \
  "7: an unknown numeric URL query token is refused, naming its field and writing nothing" \
  "$(seen unknown-query-id)"
# A run of sentence punctuation that ends a URL is no part of it: the number before it is refused
# when it is unknown, and maps when it is an id, the punctuation kept.
printf '%s\n' '{"body":"see https://api.github.com/repos/o/r/actions/runners/77."}' >"$WORK/unknown-id-stop.in"
scrub unknown-id-stop
judge "$(refused unknown-id-stop '.body: a number the scrub cannot tell is an id (runners/77)')" \
  "7: an unknown digits-only URL path segment before a sentence's full stop is refused" \
  "$(seen unknown-id-stop)"
printf '%s\n' '{"body":"(see https://api.github.com/x?mystery=77)"}' >"$WORK/unknown-query-paren.in"
scrub unknown-query-paren
judge "$(refused unknown-query-paren '.body: a number the scrub cannot tell is an id (mystery=77)')" \
  "7: an unknown numeric URL query value before a closing parenthesis is refused" \
  "$(seen unknown-query-paren)"
# A markdown code span or link around the URL ends a query value as it ends a path segment, and a
# closing parenthesis ends a path segment.
cat >"$WORK/unknown-query-backtick.in" <<'EOF'
{"body":"see `https://api.github.com/x?mystery=77` here"}
EOF
scrub unknown-query-backtick
judge "$(refused unknown-query-backtick '.body: a number the scrub cannot tell is an id (mystery=77)')" \
  "7: an unknown numeric URL query value before a backtick is refused" \
  "$(seen unknown-query-backtick)"
printf '%s\n' '{"body":"[https://api.github.com/x?mystery=77]"}' >"$WORK/unknown-query-bracket.in"
scrub unknown-query-bracket
judge "$(refused unknown-query-bracket '.body: a number the scrub cannot tell is an id (mystery=77)')" \
  "7: an unknown numeric URL query value before a closing bracket is refused" \
  "$(seen unknown-query-bracket)"
cat >"$WORK/unknown-id-backtick.in" <<'EOF'
{"body":"see `https://api.github.com/repos/o/r/actions/runners/77` "}
EOF
scrub unknown-id-backtick
judge "$(refused unknown-id-backtick '.body: a number the scrub cannot tell is an id (runners/77)')" \
  "7: an unknown digits-only URL path segment before a backtick is refused" \
  "$(seen unknown-id-backtick)"
printf '%s\n' '{"body":"(see https://api.github.com/repos/o/r/actions/runners/77)"}' >"$WORK/unknown-id-paren.in"
scrub unknown-id-paren
judge "$(refused unknown-id-paren '.body: a number the scrub cannot tell is an id (runners/77)')" \
  "7: an unknown digits-only URL path segment before a closing parenthesis is refused" \
  "$(seen unknown-id-paren)"
printf '%s\n' '{"id":77,"body":"see https://api.github.com/repos/o/r/actions/runners/77. Or (https://api.github.com/x?mystery=77)!"}' >"$WORK/known-id-punctuation.in"
cat >"$WORK/known-id-punctuation.expected" <<'EOF'
{
  "id": 1000001,
  "body": "see https://example.invalid/repos/o/r/actions/runners/1000001. Or (https://example.invalid/x?mystery=1000001)!"
}
EOF
scrub known-id-punctuation
judge "$([ "$(cat "$WORK/known-id-punctuation.exit")" = 0 ] && cmp -s "$WORK/known-id-punctuation.out" "$WORK/known-id-punctuation.expected" && echo 0 || echo 1)" \
  "7: a known id before a URL's trailing sentence punctuation maps, the punctuation kept" \
  "$(seen known-id-punctuation); diff: $(diff "$WORK/known-id-punctuation.expected" "$WORK/known-id-punctuation.out" | tr '\n' '|')"
# The same end of a pathless URL's authority lets an id after a markdown link's `](` map.
printf '%s\n' '{"id":12345,"t":"see [https://github.com](12345/x)"}' >"$WORK/link-id.in"
cat >"$WORK/link-id.expected" <<'EOF'
{
  "id": 1000001,
  "t": "see [https://example.invalid](1000001/x)"
}
EOF
scrub link-id
judge "$([ "$(cat "$WORK/link-id.exit")" = 0 ] && cmp -s "$WORK/link-id.out" "$WORK/link-id.expected" && echo 0 || echo 1)" \
  "7: an id after the ]( of a markdown link whose text is a pathless URL maps" \
  "$(seen link-id); diff: $(diff "$WORK/link-id.expected" "$WORK/link-id.out" | tr '\n' '|')"
printf '%s\n' '{"url":"https://api.github.com/widgets/version-77?other=value-77&path=/77"}' >"$WORK/mixed-url.in"
cat >"$WORK/mixed-url.expected" <<'EOF'
{
  "url": "https://example.invalid/widgets/version-77?other=value-77&path=/77"
}
EOF
scrub mixed-url
judge "$([ "$(cat "$WORK/mixed-url.exit")" = 0 ] && cmp -s "$WORK/mixed-url.out" "$WORK/mixed-url.expected" && echo 0 || echo 1)" \
  "7: unknown numbers inside mixed URL path segments or query values are kept" \
  "$(seen mixed-url); diff: $(diff "$WORK/mixed-url.expected" "$WORK/mixed-url.out" | tr '\n' '|')"
# A login equal to the word of a protected URL form (`pull`, `attempts`, `v`) does not let the id
# pass reach the number after it: each number stays, in fields a consumer reads, and the login's
# word takes the login's value.
printf '%s\n' '{"installation":{"id":5},"repository":{"id":2},"organization":{"id":4},"sender":{"login":"pull"},"issue":{"user":{"login":"attempts"},"body":"see https://github.com/o/r/actions/runs/1/attempts/2"},"comment":{"user":{"login":"v"},"body":"see https://avatars.githubusercontent.com/u/9?v=4"},"pull_request":{"body":"see https://github.com/o/r/pull/5"}}' >"$WORK/login-url-words.in"
cat >"$WORK/login-url-words.expected" <<'EOF'
{
  "installation": {
    "id": 1000001
  },
  "repository": {
    "id": 1000002
  },
  "organization": {
    "id": 1000003
  },
  "sender": {
    "login": "scrubbed-login-1"
  },
  "issue": {
    "user": {
      "login": "scrubbed-login-2"
    },
    "body": "see https://example.invalid/o/r/actions/runs/1000004/scrubbed-login-2/2"
  },
  "comment": {
    "user": {
      "login": "scrubbed-login-3"
    },
    "body": "see https://example.invalid/u/1000005?scrubbed-login-3=4"
  },
  "pull_request": {
    "body": "see https://example.invalid/o/r/scrubbed-login-1/5"
  }
}
EOF
scrub login-url-words
judge "$([ "$(cat "$WORK/login-url-words.exit")" = 0 ] && cmp -s "$WORK/login-url-words.out" "$WORK/login-url-words.expected" && echo 0 || echo 1)" \
  "7: a login equal to pull, attempts or v keeps the pull, attempt and avatar version number after it in a consumer field" \
  "$(seen login-url-words); diff: $(diff "$WORK/login-url-words.expected" "$WORK/login-url-words.out" | tr '\n' '|')"
printf '%s\n' '{"id":2,"t":"fixed in https://github.com/o/r/pull/2."}' >"$WORK/pull-stop.in"
cat >"$WORK/pull-stop.expected" <<'EOF'
{
  "id": 1000001,
  "t": "fixed in https://example.invalid/o/r/pull/2."
}
EOF
scrub pull-stop
judge "$([ "$(cat "$WORK/pull-stop.exit")" = 0 ] && cmp -s "$WORK/pull-stop.out" "$WORK/pull-stop.expected" && echo 0 || echo 1)" \
  "7: a pull request number before a sentence's full stop stays though it equals an id" \
  "$(seen pull-stop); diff: $(diff "$WORK/pull-stop.expected" "$WORK/pull-stop.out" | tr '\n' '|')"
# A login equal to what the id pass writes for a fragment id or an organization's address id
# leaves that id as the id pass wrote it: the id pass writes each login's word itself, and no
# login is rewritten after it.
printf '%s\n' '{"id":5,"sender":{"login":"issuecomment-1000001"},"t":"see https://github.com/o/r/pull/2#issuecomment-5 and 5"}' >"$WORK/login-fragment.in"
cat >"$WORK/login-fragment.expected" <<'EOF'
{
  "id": 1000001,
  "sender": {
    "login": "scrubbed-login-1"
  },
  "t": "see https://example.invalid/o/r/pull/2#issuecomment-1000001 and 1000001"
}
EOF
scrub login-fragment
judge "$([ "$(cat "$WORK/login-fragment.exit")" = 0 ] && cmp -s "$WORK/login-fragment.out" "$WORK/login-fragment.expected" && echo 0 || echo 1)" \
  "7: a login equal to a fragment id's written form leaves the fragment's id and the text's id as the id pass wrote them" \
  "$(seen login-fragment); diff: $(diff "$WORK/login-fragment.expected" "$WORK/login-fragment.out" | tr '\n' '|')"
# GitHub's fragment prefixes are GitHub's syntax and name no user: a login named `discussion`
# leaves `#discussion_r` as it is, and its other words still map.
printf '%s\n' '{"id":5,"sender":{"login":"discussion"},"t":"see https://github.com/o/r/pull/2#discussion_r5 and discussion_notes by discussion"}' >"$WORK/login-discussion.in"
cat >"$WORK/login-discussion.expected" <<'EOF'
{
  "id": 1000001,
  "sender": {
    "login": "scrubbed-login-1"
  },
  "t": "see https://example.invalid/o/r/pull/2#discussion_r1000001 and scrubbed-login-1_notes by scrubbed-login-1"
}
EOF
scrub login-discussion
judge "$([ "$(cat "$WORK/login-discussion.exit")" = 0 ] && cmp -s "$WORK/login-discussion.out" "$WORK/login-discussion.expected" && echo 0 || echo 1)" \
  "7: a login named discussion leaves GitHub's #discussion_r fragment prefix as it is, and maps in the text" \
  "$(seen login-discussion); diff: $(diff "$WORK/login-discussion.expected" "$WORK/login-discussion.out" | tr '\n' '|')"
printf '%s\n' '{"organization":{"id":5},"sender":{"login":"org-1000001"},"repository":{"ssh_url":"org-5@github.com:o/r.git"}}' >"$WORK/login-org-address.in"
cat >"$WORK/login-org-address.expected" <<'EOF'
{
  "organization": {
    "id": 1000001
  },
  "sender": {
    "login": "scrubbed-login-1"
  },
  "repository": {
    "ssh_url": "org-1000001@example.invalid:o/r.git"
  }
}
EOF
scrub login-org-address
judge "$([ "$(cat "$WORK/login-org-address.exit")" = 0 ] && cmp -s "$WORK/login-org-address.out" "$WORK/login-org-address.expected" && echo 0 || echo 1)" \
  "7: a login equal to an organization address's written form leaves the address's id as the id pass wrote it" \
  "$(seen login-org-address); diff: $(diff "$WORK/login-org-address.expected" "$WORK/login-org-address.out" | tr '\n' '|')"

cat >"$WORK/license.in" <<'EOF'
{"repository":{"id":3,"license":{"id":0,"node_id":"LICENSE_NODE","url":"https://api.github.com/licenses/gpl-3.0"}},"avatar_url":"https://avatars1.githubusercontent.com/u/3?v=3","zero_url":"https://api.github.com/repositories/0","body":"3 0"}
EOF
cat >"$WORK/license.expected" <<'EOF'
{
  "repository": {
    "id": 1000001,
    "license": {
      "id": 1000002,
      "node_id": "SCRUBBED_NODE_ID_1",
      "url": "https://example.invalid/licenses/gpl-3.0"
    }
  },
  "avatar_url": "https://example.invalid/u/1000001?v=3",
  "zero_url": "https://example.invalid/repositories/1000002",
  "body": "1000001 1000002"
}
EOF
scrub license
judge "$([ "$(cat "$WORK/license.exit")" = 0 ] && cmp -s "$WORK/license.out" "$WORK/license.expected" && echo 0 || echo 1)" \
  "7: an SPDX version in repository.license.url stays despite id collisions, while id and node_id fields and id forms map" \
  "$(seen license); diff: $(diff "$WORK/license.expected" "$WORK/license.out" | tr '\n' '|')"
jq '.mystery_url = "https://api.github.com/x?mystery=77"' "$WORK/license.in" >"$WORK/license-unknown.in"
scrub license-unknown
judge "$(refused license-unknown '.mystery_url: a number the scrub cannot tell is an id (mystery=77)')" \
  "7: the body with a protected SPDX version still refuses an unknown numeric URL query" \
  "$(seen license-unknown)"
printf '%s\n' '{"id":3,"other_id":0,"url":"https://api.github.com/licenses/gpl-3.0"}' >"$WORK/not-license-field.in"
cat >"$WORK/not-license-field.expected" <<'EOF'
{
  "id": 1000001,
  "other_id": 1000002,
  "url": "https://example.invalid/licenses/gpl-1000001.1000002"
}
EOF
scrub not-license-field
judge "$([ "$(cat "$WORK/not-license-field.exit")" = 0 ] && cmp -s "$WORK/not-license-field.out" "$WORK/not-license-field.expected" && echo 0 || echo 1)" \
  "7: the SPDX version context does not exempt id-equal numbers outside repository.license.url" \
  "$(seen not-license-field); diff: $(diff "$WORK/not-license-field.expected" "$WORK/not-license-field.out" | tr '\n' '|')"

printf '%s\n' '{"action":"opened","pull_request":{"id":1,"title":"1"}}' >"$WORK/consumer-title.in"
scrub consumer-title
judge "$(refused consumer-title '.pull_request.title: a number in a field a consumer reads equals an id (1)')" \
  "7: an id-equal number in a pull request title refuses the body rather than change a consumer field" \
  "$(seen consumer-title)"
printf '%s\n' '{"workflow_job":{"runner_id":6,"runner_name":"GitHub Actions 5"},"other":{"id":5}}' >"$WORK/consumer-runner.in"
scrub consumer-runner
judge "$(refused consumer-runner '.workflow_job.runner_name: a number in a field a consumer reads equals an id (5)')" \
  "7: a runner name whose number differs from its own runner_id refuses even when another field has that id" \
  "$(seen consumer-runner)"
printf '%s\n' '{"Action":"opened","Pull_Request":{"id":1,"Title":"1"}}' >"$WORK/consumer-case.in"
scrub consumer-case
judge "$(refused consumer-case '.Pull_Request.Title: a number in a field a consumer reads equals an id (1)')" \
  "7: consumer field paths match without ASCII letter case" \
  "$(seen consumer-case)"
printf '%s\n' '{"pull_request":{"id":1,"number":{"nested":["1"]}}}' >"$WORK/consumer-number.in"
scrub consumer-number
judge "$(refused consumer-number '.pull_request.number.nested[0]: a number in a field a consumer reads equals an id (1)')" \
  "7: strings anywhere under a number field that consumers stringify are protected" \
  "$(seen consumer-number)"
printf '%s\n' '{"workflow_job":{"runner_id":5,"labels":["5"]}}' >"$WORK/consumer-label.in"
scrub consumer-label
judge "$(refused consumer-label '.workflow_job.labels[0]: a number in a field a consumer reads equals an id (5)')" \
  "7: workflow job label strings are protected consumer fields" \
  "$(seen consumer-label)"
printf '%s\n' '{"workflow_job":{"runner_id":5,"check_run_url":"https://api.github.com/widgets/5?other=5"}}' >"$WORK/consumer-url.in"
scrub consumer-url
judge "$(refused consumer-url '.workflow_job.check_run_url: a number in a field a consumer reads equals an id (5)')" \
  "7: a known id in an unrecognized URL path or query form still refuses in a consumer field" \
  "$(seen consumer-url)"

echo "scrub-github-fixture.test.sh: 8, mentions" >&2
# The summary of octokit/webhooks' check_run requested_action example, as the pinned commit
# publishes it: its two mentions name logins that no login field holds.
printf '%s\n' '{"action":"requested_action","check_run":{"output":{"summary":"<!-- ||  {\"approved\":[\"MarshallOfSound\",\"nornagon\"],\"declined\":[],\"requestedChanges\":[]}  || -->\n#### Approved\n\n* @MarshallOfSound \n ,* @nornagon \n \n"}},"sender":{"login":"codebytere"}}' >"$WORK/mention-pinned.in"
cat >"$WORK/mention-pinned.expected" <<'EOF'
{
  "action": "requested_action",
  "check_run": {
    "output": {
      "summary": "<!-- ||  {\"approved\":[\"scrubbed-login-2\",\"scrubbed-login-3\"],\"declined\":[],\"requestedChanges\":[]}  || -->\n#### Approved\n\n* @scrubbed-login-2 \n ,* @scrubbed-login-3 \n \n"
    }
  },
  "sender": {
    "login": "scrubbed-login-1"
  }
}
EOF
scrub mention-pinned
judge "$([ "$(cat "$WORK/mention-pinned.exit")" = 0 ] && cmp -s "$WORK/mention-pinned.out" "$WORK/mention-pinned.expected" && echo 0 || echo 1)" \
  "8: the requested_action example's two mentions, in no login field, take the next numbers, and their words in the text too" \
  "$(seen mention-pinned); diff: $(diff "$WORK/mention-pinned.expected" "$WORK/mention-pinned.out" | tr '\n' '|')"
printf '%s\n' '{"sender":{"login":"Octocat"},"issue":{"user":{"login":"hubot"},"body":"cc @OCTOCAT and @MonaLisa; @monalisa, @MONALISA: thanks"},"comment":{"body":"MonaLisa reviewed; @Hubot agreed"}}' >"$WORK/mention-login-field.in"
cat >"$WORK/mention-login-field.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1"
  },
  "issue": {
    "user": {
      "login": "scrubbed-login-2"
    },
    "body": "cc @scrubbed-login-1 and @scrubbed-login-3; @scrubbed-login-3, @scrubbed-login-3: thanks"
  },
  "comment": {
    "body": "scrubbed-login-3 reviewed; @scrubbed-login-2 agreed"
  }
}
EOF
scrub mention-login-field
judge "$([ "$(cat "$WORK/mention-login-field.exit")" = 0 ] && cmp -s "$WORK/mention-login-field.out" "$WORK/mention-login-field.expected" && echo 0 || echo 1)" \
  "8: a mention of a login a login field holds takes the field's value, and a login in mixed case takes one value in every mention and word" \
  "$(seen mention-login-field); diff: $(diff "$WORK/mention-login-field.expected" "$WORK/mention-login-field.out" | tr '\n' '|')"
cat >"$WORK/mention-punctuation.in" <<'EOF'
{"sender":{"login":"octocat"},"comment":{"body":"thanks @monalisa. (@monalisa), @monalisa! @monalisa? `@monalisa` *@monalisa* [@monalisa] @monalisa's turn: run `npx @biomejs/biome`; last @monalisa."}}
EOF
cat >"$WORK/mention-punctuation.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1"
  },
  "comment": {
    "body": "thanks @scrubbed-login-2. (@scrubbed-login-2), @scrubbed-login-2! @scrubbed-login-2? `@scrubbed-login-2` *@scrubbed-login-2* [@scrubbed-login-2] @scrubbed-login-2's turn: run `npx @scrubbed-login-3/biome`; last @scrubbed-login-2."
  }
}
EOF
scrub mention-punctuation
judge "$([ "$(cat "$WORK/mention-punctuation.exit")" = 0 ] && cmp -s "$WORK/mention-punctuation.out" "$WORK/mention-punctuation.expected" && echo 0 || echo 1)" \
  "8: a mention before sentence or markdown punctuation or a / maps, the punctuation kept" \
  "$(seen mention-punctuation); diff: $(diff "$WORK/mention-punctuation.expected" "$WORK/mention-punctuation.out" | tr '\n' '|')"
# The scan reads no mention in an email, a git address or an @ glued to the word before it, so
# acme, github and main stay words of no login, while the email's own user maps as an email's.
printf '%s\n' '{"sender":{"login":"octocat"},"comment":{"body":"@monalisa: mail help@acme.dev, clone git@github.com:o/r.git, uses o/r/.github/workflows/ci.yaml@main; acme and github stay"}}' >"$WORK/mention-boundaries.in"
cat >"$WORK/mention-boundaries.expected" <<'EOF'
{
  "sender": {
    "login": "scrubbed-login-1"
  },
  "comment": {
    "body": "@scrubbed-login-3: mail scrubbed-login-2@example.invalid, clone git@example.invalid:o/r.git, uses o/r/.github/workflows/ci.yaml@main; acme and github stay"
  }
}
EOF
scrub mention-boundaries
judge "$([ "$(cat "$WORK/mention-boundaries.exit")" = 0 ] && cmp -s "$WORK/mention-boundaries.out" "$WORK/mention-boundaries.expected" && echo 0 || echo 1)" \
  "8: an email's host, a git address's git@ and an @ glued to the word before it begin no mention, and no word of theirs becomes a login" \
  "$(seen mention-boundaries); diff: $(diff "$WORK/mention-boundaries.expected" "$WORK/mention-boundaries.out" | tr '\n' '|')"
# An @ before a dotted name is a host's, as the scan reads it: the scan judges the whole name, and
# the mention elsewhere of the same login maps.
printf '%s\n' '{"sender":{"login":"octocat"},"comment":{"body":"@monalisa, see @monalisa.github.io"}}' >"$WORK/mention-host.in"
scrub mention-host
judge "$([ "$(refused mention-host '.comment.body: a host other than example.invalid (monalisa.github.io)')" = 0 ] && ! grep -qF 'a login the scrub did not write' "$WORK/mention-host.err" && echo 0 || echo 1)" \
  "8: an @ before a dotted name is refused as the scan's host, not mapped as a mention, and the mention beside it maps" \
  "$(seen mention-host)"
printf '%s\n' '{"sender":{"login":"octocat"},"comment":{"body":"@monalisa, see https://monalisa@github.com/x"}}' >"$WORK/mention-userinfo.in"
scrub mention-userinfo
judge "$([ "$(refused mention-userinfo '.comment.body: a URL that carries userinfo')" = 0 ] && ! grep -qF 'monalisa' "$WORK/mention-userinfo.err" && echo 0 || echo 1)" \
  "8: a URL's userinfo is refused, printing no part of it, though its user is mentioned elsewhere in the text" \
  "$(seen mention-userinfo)"
printf '%s\n' '{"comment":{"body":"ping @12345 now"}}' >"$WORK/mention-digits.in"
scrub mention-digits
judge "$([ "$(refused mention-digits '.comment.body: a mention of a login made only of digits, which the scrub cannot tell from a number')" = 0 ] && ! grep -qF '12345' "$WORK/mention-digits.err" && echo 0 || echo 1)" \
  "8: an @ form the scrub cannot classify, a mention whose login is made only of digits, is refused, naming its field and printing no number" \
  "$(seen mention-digits)"

if [ "$FAILED" -ne 0 ]; then
  echo "scrub-github-fixture.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "scrub-github-fixture.test.sh: passed"
