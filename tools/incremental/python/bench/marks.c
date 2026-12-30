// marks <file>...: for each shared object, whether its machine code has the mark of watch.c (the number of openat or openat2
// loaded just before the instruction syscall), and whether it would have it if the number of open (2) counted too. Uses the
// library's own code for the first. Prints one line for each: <mark> <mark with open> <path>, then the counts.
#include "../watch/watch.c"

static int has_mark_or_open(const unsigned char *code, size_t size) {
    for (const unsigned char *c = code; (c = memmem(c, size - (size_t)(c - code), "\x0f\x05", 2)); c += 2)
        for (long back = 5; back <= 29 && c - back >= code; back++)
            if (c[-back] == 0xb8 && c[-back + 2] < 2 && !c[-back + 3] && !c[-back + 4]) {
                int number = c[-back + 1] | c[-back + 2] << 8;
                if (number == SYS_openat || number == SYS_openat2 || number == SYS_open) return 1;
                break;
            }
    return 0;
}

int main(int count, char **files) {
    int shared = 0, marked = 0, marked_with_open = 0;
    for (int i = 1; i < count; i++) {
        int fd = (int)K3(SYS_openat, AT_FDCWD, files[i], O_RDONLY | O_CLOEXEC);
        unsigned char b[4096];
        long n = fd < 0 ? -1 : K3(SYS_read, fd, b, sizeof b);
        const Elf64_Ehdr *e = (const void *)b;
        if (n < (long)sizeof *e || memcmp(b, ELFMAG, 4) || b[EI_CLASS] != ELFCLASS64 || e->e_type != ET_DYN ||
            e->e_phoff + (size_t)e->e_phnum * sizeof(Elf64_Phdr) > (size_t)n) {
            if (fd >= 0) K1(SYS_close, fd);
            continue;
        }
        const Elf64_Phdr *h = (const void *)(b + e->e_phoff);
        int one = file_has_mark(fd, h, e->e_phnum), two = 0;
        for (int j = 0; j < e->e_phnum && !two; j++) {
            if (h[j].p_type != PT_LOAD || !(h[j].p_flags & PF_X)) continue;
            size_t before = h[j].p_offset % 4096, size = h[j].p_filesz + before;
            void *code = (void *)K6(SYS_mmap, 0, size, PROT_READ, MAP_PRIVATE, fd, h[j].p_offset - before);
            if ((unsigned long)code > -4096ul) continue;
            two = has_mark_or_open((unsigned char *)code + before, h[j].p_filesz);
            K2(SYS_munmap, code, size);
        }
        K1(SYS_close, fd);
        shared++, marked += one, marked_with_open += two;
        printf("%d %d %s\n", one, two, files[i]);
    }
    printf("shared objects %d, with the mark %d, with the mark or open %d\n", shared, marked, marked_with_open);
    return 0;
}
