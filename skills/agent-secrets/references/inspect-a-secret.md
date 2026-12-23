# Inspect a secret without printing it

Each example is the `<command>` of a run, whose form is listed in `agent-secrets --help`.

## Check a plain value

Check a plain value's shape by its length and expected prefix alone.
Report only the length and whether the prefix matches. The example checks for `ghp_`:

```sh
sh -c 'echo "${#NAME}"; case "$NAME" in ghp_*) echo prefix-ok;; *) echo prefix-no;; esac'
```

## Check a JSON value

Check and report only each leaf's key path and length. Never print a leaf, even masked.
`try … catch` keeps jq's parse error, which quotes the value, out of the output:

```sh
jq -n 'env.NAME | try fromjson catch error("the value is not JSON") | [paths(type != "object" and type != "array") as $p | {path: ($p | join(".")), length: (getpath($p) | tostring | length)}]'
```

## Extract a credential from JSON

Extract the credential inside the command that uses it.
If `jq -e` fails, stop before sending the request:

```sh
sh -c '
  token=$(printf %s "$NAME" | jq -er ".path.to.token" 2>/dev/null) || { echo "no token at .path.to.token" >&2; exit 1; }
  printf "Authorization: Bearer %s" "$token" | curl -sS -H @- https://api.example.com/'
```

## Compare two values

Inside the run, check only whether the two values are equal. Report only that result.
