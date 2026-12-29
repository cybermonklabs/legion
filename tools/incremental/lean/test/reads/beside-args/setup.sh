set -e
cc -fPIC -c -o ../shared/foo.o ../shared/foo.c
rm -f ../shared/libfoo.a
ar rcsD ../shared/libfoo.a ../shared/foo.o
