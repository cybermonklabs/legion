// order N: a look (sets its mark, reads W) and a write (raises W, reads the marks) in two processes at once. Never may both miss the other. A trial.
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>
struct { _Atomic int turn[2]; char a[56]; _Atomic int mark; char b[60]; _Atomic int w; char c[60]; int saw[2][1 << 16]; } *s;
int main(int count, char **args) {
  int n = count > 1 ? atoi(args[1]) : 2000000;
  s = mmap(0, sizeof *s, PROT_READ | PROT_WRITE, MAP_SHARED | MAP_ANONYMOUS, -1, 0);
  for (int barrier = 1; barrier >= 0; barrier--) {
    long missed = 0, met = 0;
    for (int done = 0; done < n; done += 1 << 16) {
      s->turn[0] = s->turn[1] = -1; s->mark = s->w = -1;
      pid_t child = fork(); int me = child == 0;
      for (int i = 0; i < 1 << 16; i++) {
        atomic_store(&s->turn[me], i); while (atomic_load_explicit(&s->turn[!me], memory_order_acquire) < i) __builtin_ia32_pause();
        _Atomic int *mine = me ? &s->w : &s->mark, *other = me ? &s->mark : &s->w;
        if (barrier) atomic_exchange(mine, i); else atomic_store_explicit(mine, i, memory_order_relaxed);
        s->saw[me][i] = atomic_load_explicit(other, memory_order_relaxed) >= i;
      }
      if (me) _exit(0);
      waitpid(child, 0, 0);
      for (int i = 0; i < 1 << 16; i++) { missed += !s->saw[0][i] && !s->saw[1][i]; met += s->saw[0][i] && s->saw[1][i]; }
    }
    printf("%s: %ld times both missed the other, %ld times both saw it, of %d\n", barrier ? "with the barrier" : "without it", missed, met, (n + 65535) >> 16 << 16);
  }
}
