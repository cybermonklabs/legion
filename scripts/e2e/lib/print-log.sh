# shellcheck shell=bash
print_log() {
  python3 -c 'import os, shutil, sys
os.set_blocking(1, True)
os.set_blocking(2, True)
with open(sys.argv[1], "rb") as src:
  shutil.copyfileobj(src, sys.stdout.buffer)
sys.stdout.buffer.flush()' "$1"
}
