@[extern c inline "({ extern void *fopen(const char *, const char *); extern int fgetc(void *); extern int fclose(void *); void *f = fopen(\"data.txt\", \"r\"); int c = f ? fgetc(f) - 48 : 90; if (f) fclose(f); (uint32_t)(#1 + c); })"]
opaque D.read (n : UInt32) : UInt32

@[noinline] def D.next (n : UInt32) : UInt32 := D.read n
