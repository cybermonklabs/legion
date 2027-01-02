//! A system that gives no more threads, at will: a user or a container can have only so many.

use std::cell::Cell;
use std::ffi::{c_int, c_void};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering::SeqCst};

thread_local! {
    /// How many threads this one still makes, and how many it is refused after those.
    static LEFT: Cell<(usize, usize)> = const { Cell::new((0, 0)) };
    static REFUSED: Cell<usize> = const { Cell::new(0) };
    /// Whether this one still makes its threads where the others are refused theirs.
    static MAKES: Cell<bool> = const { Cell::new(false) };
}

/// Whether each thread of this process is refused one, and how many were.
pub static NONE: AtomicBool = AtomicBool::new(false);
pub static WERE: AtomicUsize = AtomicUsize::new(0);

/// Refuses each thread of this process one from now on, but for what this does in this thread.
#[allow(dead_code)] // not each program that has this module uses it
pub fn refused_but_for<T>(does: impl FnOnce() -> T) -> T {
    MAKES.set(true);
    NONE.store(true, SeqCst);
    let done = does();
    MAKES.set(false);
    done
}

/// Does this while this thread is refused so many threads, after so many that it gets. Gives how many it was refused.
pub fn refused<T>(after: usize, many: usize, does: impl FnOnce() -> T) -> (T, usize) {
    LEFT.set((after, many));
    REFUSED.set(0);
    let done = does();
    LEFT.set((0, 0));
    (done, REFUSED.get())
}

/// Each thread of this program is made by this call, since the linker takes it before the one of the C library.
#[unsafe(no_mangle)]
unsafe extern "C" fn pthread_create(
    thread: *mut libc::pthread_t,
    how: *const libc::pthread_attr_t,
    runs: extern "C" fn(*mut c_void) -> *mut c_void,
    with: *mut c_void,
) -> c_int {
    type Create = unsafe extern "C" fn(
        *mut libc::pthread_t,
        *const libc::pthread_attr_t,
        extern "C" fn(*mut c_void) -> *mut c_void,
        *mut c_void,
    ) -> c_int;
    if NONE.load(SeqCst) && !MAKES.get() {
        WERE.fetch_add(1, SeqCst);
        return libc::EAGAIN;
    }
    match LEFT.get() {
        (0, 0) => {}
        (0, many) => {
            LEFT.set((0, many - 1));
            REFUSED.set(REFUSED.get() + 1);
            return libc::EAGAIN;
        }
        (after, many) => LEFT.set((after - 1, many)),
    }
    let next = unsafe { libc::dlsym(libc::RTLD_NEXT, c"pthread_create".as_ptr()) };
    assert!(!next.is_null());
    // SAFETY: it is the same function of the C library.
    unsafe { std::mem::transmute::<*mut c_void, Create>(next)(thread, how, runs, with) }
}
