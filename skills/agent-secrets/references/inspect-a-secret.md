# Inspect a secret without printing it

Each example is the `<command>` of a run, whose form is listed in `agent-secrets --help`.

## Check a plain value

Report only its length and whether its prefix matches:

```sh
sh -c 'echo "${#NAME}"; case "$NAME" in ghp_*) echo prefix-ok;; *) echo prefix-no;; esac'
```

## Check a JSON value

Report only each leaf's key path and length, never the leaf itself, even masked.
`try … catch` keeps jq's parse error, which quotes the value, out of the output:

```sh
jq -n 'env.NAME | try fromjson catch error("the value is not JSON") | [paths(type != "object" and type != "array") as $p | {path: ($p | join(".")), length: (getpath($p) | tostring | length)}]'
```

## Extract a credential from JSON

Extract the credential inside the command that uses it.
If `jq -e` fails, stop before sending the request rather than use an empty credential:

```sh
sh -c '
  token=$(printf %s "$NAME" | jq -er ".path.to.token" 2>/dev/null) || { echo "no token at .path.to.token" >&2; exit 1; }
  printf "Authorization: Bearer %s" "$token" | curl -sS -H @- https://api.example.com/'
```

## Compare two values

Compare two values only for equality.
