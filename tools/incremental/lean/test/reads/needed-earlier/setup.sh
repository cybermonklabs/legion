set -e
mkdir -p "$OUTSIDE/b"
cc -shared -fPIC -o "$OUTSIDE/b/libfoo.so" native/foo.c
