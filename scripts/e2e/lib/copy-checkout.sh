# shellcheck shell=bash

# Copy the working files so a control runs the same sources as the unplanted proof.
copy_checkout() {
  local source=$1 tree=$2 path
  git -C "$source" ls-files -z --cached --others --exclude-standard |
    while IFS= read -r -d '' path; do
      if [ -e "$source/$path" ] || [ -L "$source/$path" ]; then
        printf '%s\0' "$path"
      fi
    done |
    tar -C "$source" --null --no-recursion -T - -cf - |
    tar -xf - -C "$tree"
}
