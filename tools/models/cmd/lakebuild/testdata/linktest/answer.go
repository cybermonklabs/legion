//go:build leanlink && cgo

package linktest

/*
#include <lean/lean.h>
#include <signal.h>

lean_object* initialize_fixture_Fixture(uint8_t builtin);
uint32_t lean_fixture_answer(uint32_t n);

static int start_fixture(void) {
	struct sigaction saved[NSIG];
	stack_t saved_stack;
	for (int s = 1; s < NSIG; s++) sigaction(s, NULL, &saved[s]);
	sigaltstack(NULL, &saved_stack);
	lean_set_panic_messages(false);
	lean_object* res = initialize_fixture_Fixture(1);
	lean_set_panic_messages(true);
	int started = lean_io_result_is_ok(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	sigaltstack(&saved_stack, NULL);
	for (int s = 1; s < NSIG; s++) {
		struct sigaction now;
		if (sigaction(s, NULL, &now) == 0 && (now.sa_sigaction != saved[s].sa_sigaction || now.sa_flags != saved[s].sa_flags)) {
			sigaction(s, &saved[s], NULL);
		}
	}
	return started;
}
*/
import "C"

import "sync"

var started = sync.OnceValue(func() bool { return C.start_fixture() != 0 })

// Answer is the linked Lean fixture's answer to n.
func Answer(n uint32) uint32 {
	if !started() {
		panic("linktest: the Lean fixture's module initializer failed")
	}
	return uint32(C.lean_fixture_answer(C.uint32_t(n)))
}
