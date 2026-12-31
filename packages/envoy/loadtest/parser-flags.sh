# shellcheck shell=bash
parser_flags() {
  awk '
    /^[A-Za-z_][A-Za-z0-9_]*\(\) *\{ *$/ { fn = $1; sub(/\(\).*/, "", fn); next }
    /^}/ { fn = ""; next }
    /^[A-Za-z_][A-Za-z0-9_]*\(\) / || /^[[:space:]]*#/ { next }
    fn != "" && fn != "main" && fn !~ /^cmd_/ { next }
    match($0, /^[[:space:]]*parse "[^"]*" "[^"]*"/) {
      n = split(substr($0, RSTART, RLENGTH), words, /[[:space:]"]+/)
      for (i = 1; i <= n; i++) if (words[i] != "" && words[i] != "parse") print "--" words[i]
      next
    }
    match($0, /^[[:space:]]*[-A-Za-z0-9_.*"'\'']+([[:space:]]*\|[[:space:]]*[-A-Za-z0-9_.*"'\'']+)*\)/) {
      n = split(substr($0, RSTART, RLENGTH - 1), alts, /\|/)
      for (i = 1; i <= n; i++) {
        gsub(/[[:space:]]/, "", alts[i])
        if (alts[i] ~ /^--?[A-Za-z][-A-Za-z0-9]*$/) print alts[i]
      }
    }
    {
      line = $0
      while (match(line, /==? --?[A-Za-z][-A-Za-z0-9]* \]/)) {
        flag = substr(line, RSTART, RLENGTH)
        sub(/^==? /, "", flag)
        sub(/ \]$/, "", flag)
        print flag
        line = substr(line, RSTART + RLENGTH)
      }
    }
  ' "$@" | sort -u
}
