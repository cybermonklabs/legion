// turns.c DIR: one thread looks at a relative name while the other goes back and forth between two directories. A trial.
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>
static _Atomic int over;
static void *looks(void *_) { struct stat s; while (!over) stat("x", &s); return 0; }
int main(int count, char **args) {
  char a[4096], b[4096]; snprintf(a, 4096, "%s/a", args[1]); snprintf(b, 4096, "%s/b", args[1]); mkdir(a, 0700); mkdir(b, 0700);
  if (count < 2 || chdir(a)) return 1;
  pthread_t t; pthread_create(&t, 0, looks, 0);
  for (int i = 0; i < 20000; i++) if (chdir(i & 1 ? a : b)) return 2;
  over = 1; pthread_join(t, 0); return 0;
}
