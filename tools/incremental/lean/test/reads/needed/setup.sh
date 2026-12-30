set -e
mkdir -p "$OUTSIDE"
cc -shared -fPIC -o "$OUTSIDE/libfoo.so" native/foo.c
