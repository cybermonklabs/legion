// mark_places: whether the look at machine code (watch.c) finds the mark wherever it stands, and none that is cut off. The
// code ends where the memory of this process does, so a look behind its end is a crash. Prints how many places it tried.
#include "../../watch/watch.c"

#if defined(__x86_64__)
int main(void) {
    static const unsigned char mark[] = {0xb8, SYS_openat & 0xff, SYS_openat >> 8, 0, 0, 0x0f, 0x05};
    unsigned char *room = mmap(NULL, 8192, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (room == MAP_FAILED || mprotect(room + 4096, 4096, PROT_NONE)) return 2;
    int tried = 0;
    for (size_t size = sizeof mark; size <= 80; size++)
        for (size_t at = 0; at + sizeof mark <= size; at++, tried++) {
            unsigned char *code = room + 4096 - size;
            memset(code, 0x0f, size);  // half of the instruction at each place, and at the end
            memcpy(code + at, mark, sizeof mark);
            if (!has_mark(code, size)) return printf("not found: at %zu of %zu\n", at, size), 1;
            code[at + 5] = 0x90;
            if (has_mark(code, size)) return printf("found without its instruction: at %zu of %zu\n", at, size), 1;
        }
    for (size_t size = 0; size < sizeof mark; size++)
        if (has_mark(memcpy(room + 4096 - size, mark, size), size)) return printf("found in %zu bytes\n", size), 1;
    printf("%d\n", tried);
    return 0;
}
#elif defined(__aarch64__)
// Each instruction is a word of 4 bytes at an address that is a multiple of 4. The mark: movz w8 with the number of openat,
// then svc #0, or up to 6 other words between them (24 bytes). Around it stand words of hvc #0, the instruction beside
// svc #0.
static void put_word(unsigned char *at, uint32_t word) { memcpy(at, &word, sizeof word); }

int main(void) {
    const uint32_t number = 0x52800008u | SYS_openat << 5, other = 0xd4000002u, nop = 0xd503201fu;
    unsigned char *room = mmap(NULL, 8192, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (room == MAP_FAILED || mprotect(room + 4096, 4096, PROT_NONE)) return 2;
    int tried = 0;
    for (size_t size = 8; size <= 80; size += 4)
        for (size_t at = 0; at + 8 <= size; at += 4, tried++) {
            unsigned char *code = room + 4096 - size;
            for (size_t gap = 0; at + 8 + 4 * gap <= size && gap <= 7; gap++) {
                for (size_t i = 0; i < size; i += 4) put_word(code + i, other);
                put_word(code + at, number);
                put_word(code + at + 4 + 4 * gap, SVC);
                if (has_mark(code, size) != (gap <= 6))
                    return printf("%s: at %zu of %zu, %zu words between\n", gap <= 6 ? "not found" : "found too far", at, size, gap), 1;
                put_word(code + at + 4 + 4 * gap, nop);
                if (has_mark(code, size)) return printf("found without its instruction: at %zu of %zu\n", at, size), 1;
            }
            if (at + 10 <= size) {  // between two instructions it is none
                for (size_t i = 0; i < size; i += 4) put_word(code + i, other);
                put_word(code + at + 2, number);
                put_word(code + at + 6, SVC);
                if (has_mark(code, size)) return printf("found between instructions: at %zu of %zu\n", at + 2, size), 1;
            }
        }
    unsigned char *end = room + 4096;
    put_word(end - 8, number);
    put_word(end - 4, SVC);
    if (has_mark(end - 4, 4)) return puts("found with the number before the code"), 1;
    if (has_mark(end - 8, 4) || has_mark(end, 0)) return puts("found in less than the mark"), 1;
    printf("%d\n", tried);
    return 0;
}
#endif
