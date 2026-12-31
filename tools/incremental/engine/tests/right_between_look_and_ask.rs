//! A right that somebody changes after the engine looked at its file for a unit's record and before it asked the kernel.
//! Its own binary, since it takes the place of `syscall` for the whole process: the engine asks the kernel about a right with
//! `faccessat2` through it.
#![allow(missing_docs)]
// The hook makes the system call itself, as x86-64 does.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question};
use std::cell::Cell;
use std::ffi::{CStr, CString, c_char, c_int, c_long};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The path whose right is taken away right before the kernel is asked about it, and how often it was asked since.
struct Armed {
    path: CString,
    asks: usize,
    /// At which ask the right goes, the first being 1.
    at: usize,
    fired: bool,
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// The tests share `ARMED`: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

thread_local! {
    /// Whether this thread is in the hook: its own calls go on unwatched.
    static IN_HOOK: Cell<bool> = const { Cell::new(false) };
}

/// The system call itself, as the C library makes it, without the hook.
///
/// # Safety
///
/// As the system call `n` with these arguments.
unsafe fn raw(n: c_long, a: [c_long; 6]) -> c_long {
    let done: c_long;
    // SAFETY: the system call instruction with the arguments in the registers that the kernel reads.
    unsafe {
        std::arch::asm!(
            "syscall",
            inlateout("rax") n => done,
            in("rdi") a[0], in("rsi") a[1], in("rdx") a[2], in("r10") a[3], in("r8") a[4], in("r9") a[5],
            lateout("rcx") _, lateout("r11") _,
            options(nostack),
        );
    }
    done
}

/// Every `syscall` of this process comes here; on x86-64 a call with fewer arguments puts them in the same places. Where it
/// asks the kernel about a right of the armed path, the right to read goes first, once, at the armed ask.
///
/// # Safety
///
/// As `syscall`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn syscall(
    n: c_long,
    a1: c_long,
    a2: c_long,
    a3: c_long,
    a4: c_long,
    a5: c_long,
    a6: c_long,
) -> c_long {
    if (n == libc::SYS_faccessat2 || n == libc::SYS_faccessat) && !IN_HOOK.get() {
        IN_HOOK.set(true);
        // SAFETY: the second argument of `faccessat` is a path that ends with a zero.
        let asked = unsafe { CStr::from_ptr(a2 as *const c_char) };
        let mut armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(one) = armed.as_mut()
            && one.path.as_c_str() == asked
        {
            one.asks += 1;
            if one.asks == one.at && !one.fired {
                let path = std::path::Path::new(std::ffi::OsStr::new(asked.to_str().unwrap()));
                fs::set_permissions(path, fs::Permissions::from_mode(0o200)).unwrap();
                one.fired = true;
            }
        }
        drop(armed);
        IN_HOOK.set(false);
    }
    // SAFETY: the arguments of `syscall`, as given.
    let done = unsafe { raw(n, [a1, a2, a3, a4, a5, a6]) };
    if (-4095..0).contains(&done) {
        // SAFETY: this thread's `errno`.
        unsafe { *libc::__errno_location() = c_int::try_from(-done).unwrap_or(libc::EINVAL) };
        return -1;
    }
    done
}

/// `u` reads `f` where it may, and says in `out/u` whether it could. After its run the right to read `f` goes right before
/// the engine asks the kernel about it for `u`'s record: after any look of the engine at `f` for that record, and before
/// the ask. What `u` made rests on a right that is gone. So the record can't keep `u`: the next run runs it, and it says
/// "no".
fn right_gone_between_look_and_ask(at: usize) {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("f", "1");
    later();
    let path = CString::new(scratch.path("f").into_os_string().into_encoded_bytes()).unwrap();
    let arms = Cell::new(true);
    let may = || Question::May("f".to_owned(), "read".to_owned());
    let run = |name: &str| {
        let could = fs::read(scratch.path("f")).is_ok();
        scratch.write("out/u", if could { "yes" } else { "no" });
        if arms.replace(false) {
            *ARMED.lock().unwrap_or_else(PoisonError::into_inner) =
                Some(Armed { path: path.clone(), asks: 0, at, fired: false });
        }
        with_path(done(name, vec![Asked::Alone(may())]), "text", "out/u")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    let armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().unwrap();
    assert!(
        armed.fired,
        "ask {at}: UNKNOWN, the engine asked the kernel about `f` only {} times after the run",
        armed.asks
    );
    assert!(matches!(ends["u"], End::Ran(..)), "ask {at}: {ends:?}");
    assert_eq!(scratch.read("out/u"), "yes", "ask {at}: the right went after the run");
    later();
    let ends = scratch.drive(&mut plugin);
    fs::set_permissions(scratch.path("f"), fs::Permissions::from_mode(0o644)).unwrap();
    assert!(
        matches!(ends["u"], End::Ran(..)),
        "ask {at}: WRONG KEEP, `u` was kept without the right to read `f`, though it made `out/u` with it: {ends:?}"
    );
    assert_eq!(scratch.read("out/u"), "no", "ask {at}: {ends:?}");
}

#[test]
fn a_right_that_goes_after_the_look_for_a_record_and_before_the_first_ask_keeps_no_unit() {
    right_gone_between_look_and_ask(1);
}
