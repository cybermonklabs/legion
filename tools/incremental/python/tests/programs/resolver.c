// A library of a user's LD_PRELOAD whose dlsym opens a file before it asks the C library's.
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <unistd.h>

#include "machine.h"

void *dlsym(void *handle, const char *name) {
    int fd = open("resolver-input", O_RDONLY);
    if (fd >= 0) close(fd);
    void *(*theirs)(void *, const char *) = (void *(*)(void *, const char *))dlvsym(RTLD_NEXT, "dlsym", FIRST);
    return theirs(handle, name);
}
