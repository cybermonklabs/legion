set -e
cc -fPIC -c -o native/foo.o native/foo.c
rm -f native/b/libbar.a
ar rcsD native/b/libbar.a native/foo.o
