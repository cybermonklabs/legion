__asm__(".pushsection .rodata\nshim_data:\n.incbin \"native/data.bin\"\n.popsection\n");
extern const unsigned char shim_data[] __attribute__((visibility("hidden")));
static inline unsigned shim_value(unsigned n) { return n + shim_data[0]; }
