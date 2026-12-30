# shellcheck shell=bash
omp_natives_dir() {
  if [ -n "${XDG_CACHE_HOME:-}" ] && [ -e "$XDG_CACHE_HOME/omp" ]; then
    printf '%s\n' "$XDG_CACHE_HOME/omp/natives"
  else
    printf '%s\n' "$HOME/.omp/natives"
  fi
}

make_omp_home() {
  local natives overlay=$1/.jjconfig-operator-paths.toml listing files line
  local pinned='^([A-Za-z0-9_.-]+) = "~/([^"\\]*)"$'
  files=$(jj config path --user | awk -v overlay="$overlay" '$0 != overlay' | paste -sd: -) ||
    { echo "make_omp_home: jj config path --user failed, so the operator's jj config cannot be named" >&2; return 1; }
  listing=$(JJ_CONFIG=$files jj config list --user) ||
    { echo "make_omp_home: jj config list --user failed, so the operator's ~/ jj paths cannot be pinned" >&2; return 1; }
  natives=$(omp_natives_dir)
  export MISE_DATA_DIR="${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}"
  export XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
  mkdir -p "$natives" "$1/.omp"
  : >"$overlay"
  while IFS= read -r line; do
    [[ $line == *'~/'* ]] || continue
    if [[ ! $line =~ $pinned ]]; then
      echo "make_omp_home: the operator's jj config value ${line%% = *} names a ~/ path this cannot pin to $HOME: $line" >&2
      return 1
    fi
    printf '%s = "%s/%s"\n' "${BASH_REMATCH[1]}" "$HOME" "${BASH_REMATCH[2]}" >>"$overlay"
  done <<<"$listing"
  printf 'fsmonitor.backend = "none"\n' >>"$overlay"
  export JJ_CONFIG="$files:$overlay"
  ln -sfT "$natives" "$1/.omp/natives"
}

omp_setup_wizard_off() {
  printf 'startup:\n  setupWizard: false\n' >>"$1"
}
