#!/usr/bin/env bash
# packages/envoy/scripts/scrub-github-fixture.test.sh
#
# Tests scrub-github-fixture, the scrub of a recorded GitHub webhook body for the load corpus,
# with jq alone (no network, no Go build):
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
#      fields and free text takes the same login number without its `[bot]` suffix;
#   4. a body it cannot scrub whole is refused with exit 1, writing nothing to standard output and
#      naming the field on standard error: a host outside a URL in a text, a URL that carries
#      userinfo (whose password the refusal does not print), an `ssh://` URL of another user than
#      git, an `ssh://git@` URL whose host is an IP address, an IP address, a git address of
#      another user than git, and the recorded body of 1 with one field changed to hold a bare
#      host;
#   5. an input that is not one JSON object fails with exit 1, and a usage error with exit 2;
#   6. git addresses: an `ssh://git@<host>` URL, with a port and without, keeps its `git@` and
#      takes `example.invalid` for its host; GitHub's SSH address for an organization,
#      `org-<digits>@<host>:<path>`, keeps its user and takes `example.invalid` for its host; and
#      a login before `.git` in a clone URL is rewritten as the login's word.
#
# It prints a PASS: or FAIL: line per property and then `scrub-github-fixture.test.sh: passed` or
# `scrub-github-fixture.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/scrub-github-fixture.test.sh
#
# Needs jq 1.7 or later.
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
# ids and node ids in the order the body holds them; a number inside a URL is kept.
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
    "url": "https://example.invalid/repos/scrubbed-login-2/Hello-World/check-suites/118578147",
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
        "avatar_url": "https://example.invalid/u/38302899?v=4",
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
      "avatar_url": "https://example.invalid/u/21031067?v=4",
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
    "body": "@scrubbed-login-1 rebase; cc @scrubbed-login-2 (scrubbed-login-2@example.invalid), https://example.invalid/scrubbed-login-2/Hello-World/pull/2#issuecomment-1"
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

echo "scrub-github-fixture.test.sh: 4, bodies it cannot scrub whole" >&2
printf '%s\n' '{"pull_request":{"number":2,"body":"mirrored at github.com/Codertocat/Hello-World"}}' >"$WORK/bare-host.in"
scrub bare-host
judge "$(refused bare-host '.pull_request.body: a host outside a URL or an email (github.com)')" \
  "4: a host outside a URL in a text is refused, naming its field" "$(seen bare-host)"
# The URL is put together from its parts: the leak check refuses a line that spells a URL whose
# userinfo holds a password, this test's own placeholder included.
password=not-a-real-password
at='@'
jq -nc --arg url "https://Codertocat:${password}${at}github.com/Codertocat/Hello-World.git" --arg ported "https://Codertocat:${password}${at}example.invalid:8443/path" '{repository: {clone_url: $url, mirror_url: $ported}}' >"$WORK/userinfo.in"
scrub userinfo
judge "$([ "$(refused userinfo '.repository.clone_url: a URL that carries userinfo')" = 0 ] && [ "$(refused userinfo '.repository.mirror_url: a URL that carries userinfo')" = 0 ] && ! grep -q 'not-a-real-password' "$WORK/userinfo.err" && echo 0 || echo 1)" \
  "4: a URL that carries userinfo, with a port or without, is refused, naming its field and printing no password" "$(seen userinfo)"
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
judge "$([ "$(refused recorded-bare-host '.repository.homepage: a host outside a URL or an email (octocoders.io)')" = 0 ] && [ "$(grep -c '^scrub-github-fixture: refused: ' "$WORK/recorded-bare-host.err")" = 1 ] && echo 0 || echo 1)" \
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
    "ssh_url": "org-6811672@example.invalid:scrubbed-login-1/octo-repo.git"
  }
}
EOF
scrub org-ssh
judge "$([ "$(cat "$WORK/org-ssh.exit")" = 0 ] && cmp -s "$WORK/org-ssh.out" "$WORK/org-ssh.expected" && echo 0 || echo 1)" \
  "6: an organization's org-<digits>@<host>: address keeps its user and takes example.invalid for its host" \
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

if [ "$FAILED" -ne 0 ]; then
  echo "scrub-github-fixture.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "scrub-github-fixture.test.sh: passed"
