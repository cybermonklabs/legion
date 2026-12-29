set -e
mkdir -p native/b
cc -fPIC -c -o native/b/foo.o native/foo.c
ar rcsD native/b/libfoo.a native/b/foo.o
