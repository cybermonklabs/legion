set -e
cc -fPIC -c -o native/foo.o native/foo.c
rm -f native/libfoo.a
ar rcsD native/libfoo.a native/foo.o
