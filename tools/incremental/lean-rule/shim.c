/* Trial: what stands between Python (or Rust) and the compiled rule: bytes become Lean's objects, and a text comes back. */
#include <lean/lean.h>
#include <stdlib.h>
#include <string.h>

extern void lean_initialize_runtime_module(void);
extern void lean_initialize_thread(void);
extern lean_object *RULE_INIT(uint8_t builtin);
extern lean_object *rule_check_lean(lean_object *found, lean_object *entries);
extern lean_object *rule_decide_lean(lean_object *found, lean_object *entries);
extern uint8_t rule_keys_lean(lean_object *keys, lean_object *changed);

static _Thread_local int knows_thread;

LEAN_EXPORT int rule_start(void) {
	lean_initialize_runtime_module();
	lean_object *done = RULE_INIT(1);
	int ok = lean_io_result_is_ok(done);
	lean_dec_ref(done);
	lean_io_mark_end_initialization();
	knows_thread = 1;
	return ok;
}

static void thread(void) {
	if (!knows_thread && !getenv("RULE_NO_THREAD")) lean_initialize_thread();
	knows_thread = 1;
}

static int32_t number(const char **at) { int32_t n; memcpy(&n, *at, 4); *at += 4; return n; }
static lean_object *text(const char **at, int32_t n) { lean_object *s = lean_mk_string_from_bytes(*at, n); *at += n; return s; }
static lean_object *one(unsigned tag, lean_object *a) { lean_object *o = lean_alloc_ctor(tag, 1, 0); lean_ctor_set(o, 0, a); return o; }
static lean_object *two(unsigned tag, lean_object *a, lean_object *b) {
	lean_object *o = lean_alloc_ctor(tag, 2, 0); lean_ctor_set(o, 0, a); lean_ctor_set(o, 1, b); return o;
}
/* -1: not known, -2: nothing is there. */
static lean_object *note(const char **at) {
	lean_object *question = text(at, number(at));
	int32_t n = number(at);
	return two(0, question, n == -1 ? lean_box(0) : one(1, n == -2 ? lean_box(0) : one(1, text(at, n))));
}
static lean_object *list(lean_object **all, int32_t n) {
	lean_object *l = lean_box(0);
	while (n) l = two(1, all[--n], l);
	return l;
}

static size_t given(lean_object *(*rule)(lean_object *, lean_object *), const char *at, char *out, size_t room) {
	thread();
	int32_t n = number(&at);
	lean_object **all = malloc(sizeof *all * (n + 1));
	for (int32_t i = 0; i < n; i++) all[i] = note(&at);
	lean_object *found = list(all, n);
	free(all);
	n = number(&at);
	all = malloc(sizeof *all * (n + 1));
	for (int32_t i = 0; i < n; i++) {
		int32_t why = number(&at);
		lean_object *excluded = why == -1 ? lean_box(0) : one(1, text(&at, why));
		int32_t count = number(&at);
		lean_object *notes = lean_alloc_array(count, count);
		for (int32_t j = 0; j < count; j++) lean_array_set_core(notes, j, note(&at));
		all[i] = two(0, excluded, notes);
	}
	lean_object *entries = list(all, n);
	free(all);
	lean_object *said = rule(found, entries);
	size_t size = lean_string_size(said) - 1;
	if (size <= room) memcpy(out, lean_string_cstr(said), size);
	lean_dec(said);
	return size;
}

LEAN_EXPORT size_t rule_check(const char *at, char *out, size_t room) { return given(rule_check_lean, at, out, room); }
LEAN_EXPORT size_t rule_decide(const char *at, char *out, size_t room) { return given(rule_decide_lean, at, out, room); }

static lean_object *bytes(const uint8_t *from, size_t n) {
	lean_object *b = lean_alloc_sarray(1, n, n); memcpy(lean_sarray_cptr(b), from, n); return b;
}
LEAN_EXPORT int rule_keys(const uint8_t *keys, size_t n, const uint8_t *changed, size_t m) {
	thread();
	return rule_keys_lean(bytes(keys, n), bytes(changed, m));
}
