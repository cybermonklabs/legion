//! Starts in a process that does other things meanwhile: it opens and closes files, and holds locks. At its start the work shares the
//! table of descriptors with this process. It is a program of its own, since it counts what is open here and moves its limits.

mod common;

use common::Scratch;
use observer::{Settings, Way};
use std::cell::Cell;
use std::ffi::{OsString, c_int, c_void};
use std::fs::File;
use std::io::ErrorKind;
use std::os::fd::{AsRawFd, IntoRawFd};
use std::path::Path;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering::SeqCst};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant};

thread_local! {
    /// How many threads this one makes before it is refused one. Below zero none is refused.
    static BEFORE_NONE: Cell<i32> = const { Cell::new(-1) };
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
    let left = BEFORE_NONE.get();
    BEFORE_NONE.set(left - 1);
    if left == 0 {
        return libc::EAGAIN;
    }
    let next = unsafe { libc::dlsym(libc::RTLD_NEXT, c"pthread_create".as_ptr()) };
    assert!(!next.is_null());
    // SAFETY: it is the same function of the C library.
    unsafe { std::mem::transmute::<*mut c_void, Create>(next)(thread, how, runs, with) }
}

fn alone() -> MutexGuard<'static, ()> {
    static ALONE: Mutex<()> = Mutex::new(());
    ALONE.lock().unwrap_or_else(|held| held.into_inner())
}

/// What is open in this process.
fn open() -> Vec<String> {
    let all = std::fs::read_dir("/proc/self/fd").unwrap().map(|one| one.unwrap().path());
    let mut all: Vec<_> = all.filter_map(|one| Some(std::fs::read_link(one).ok()?.display().to_string())).collect();
    all.retain(|one| !one.ends_with("/fd"));
    all.sort();
    all
}

/// How many threads of this test there are: each has the name of the one that made it.
fn threads() -> usize {
    let own = std::fs::read_to_string("/proc/thread-self/comm").unwrap();
    let all = std::fs::read_dir("/proc/self/task").unwrap();
    let name = |one: std::io::Result<std::fs::DirEntry>| std::fs::read_to_string(one.unwrap().path().join("comm")).ok();
    all.filter_map(name).filter(|name| *name == own).count()
}

/// How many are left beside this one. One that ended can be there for a moment more.
fn left_over() -> usize {
    let begin = Instant::now();
    while threads() > 1 && begin.elapsed() < Duration::from_secs(2) {
        std::thread::yield_now();
    }
    threads() - 1
}

/// Does this while other threads take the lowest free number again and again. Gives how often such a number was closed by somebody
/// else, or led to another file.
fn beside_others<T>(scratch: &Path, does: impl FnOnce() -> T) -> (T, usize) {
    let (is_over, wrong) = (AtomicBool::new(false), AtomicUsize::new(0));
    let gave = std::thread::scope(|scope| {
        for n in 0..8 {
            let (is_over, wrong) = (&is_over, &wrong);
            let path = scratch.join(format!("own-{n}.txt"));
            std::fs::write(&path, path.as_os_str().as_encoded_bytes()).unwrap();
            scope.spawn(move || {
                while !is_over.load(SeqCst) {
                    // At its limit this process gets none, and that is no fault.
                    let Ok(file) = File::open(&path) else { continue };
                    std::thread::yield_now();
                    let mut has = [0u8; 200];
                    let read = unsafe { libc::pread(file.as_raw_fd(), has.as_mut_ptr().cast(), has.len(), 0) };
                    let is_own = has.get(..read.cast_unsigned()) == Some(path.as_os_str().as_encoded_bytes());
                    let is_closed = unsafe { libc::close(file.into_raw_fd()) } == 0;
                    wrong.fetch_add(usize::from(!is_own || !is_closed), SeqCst);
                }
            });
        }
        let gave = std::panic::catch_unwind(std::panic::AssertUnwindSafe(does));
        is_over.store(true, SeqCst);
        gave
    });
    (gave.unwrap_or_else(|error| std::panic::resume_unwind(error)), wrong.load(SeqCst))
}

/// Starts a line and waits for its end.
fn run(scratch: &Path, piped: bool) -> std::io::Result<i32> {
    let line = ["/bin/sh", "-c", "read x < held.txt; /bin/true"].map(OsString::from);
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    observer::start(&line, scratch, &env, &common::settings(scratch), piped)?.wait()
}

/// One byte of a file, for a lock.
fn byte(at: i64) -> libc::flock {
    let mut one: libc::flock = unsafe { std::mem::zeroed() };
    (one.l_type, one.l_whence, one.l_start, one.l_len) = (libc::F_WRLCK as i16, libc::SEEK_SET as i16, at, 1);
    one
}

#[test]
fn many_starts_at_once_leave_the_files_and_locks_of_this_process_alone() {
    const LOCKS: i64 = 40;
    let _alone = alone();
    let scratch = Scratch::new("at-once");
    let held = File::create(scratch.write("held.txt", "one\n").with_file_name("locked.txt")).unwrap();
    for at in 0..LOCKS {
        let one = byte(at);
        assert_eq!(unsafe { libc::fcntl(held.as_raw_fd(), libc::F_SETLK, &raw const one) }, 0);
    }
    let before = open();
    let (ended, wrong) = beside_others(&scratch.at, || {
        std::thread::scope(|scope| {
            let four = |n: u32| {
                let ended: Vec<_> = (0..4).map(|round| run(&scratch.at, (n + round).is_multiple_of(2))).collect();
                ended
            };
            let starts: Vec<_> = (0..50).map(|n| scope.spawn(move || four(n))).collect();
            starts.into_iter().flat_map(|one| one.join().unwrap()).collect::<Vec<_>>()
        })
    });
    assert!(ended.iter().all(|ended| matches!(ended, Ok(0))), "{ended:?}");
    assert_eq!(wrong, 0, "a number of this process was another file, or was closed already");
    assert_eq!((open(), left_over()), (before, 0));
    // Only another process sees the locks of this one.
    let me = std::process::id().cast_signed();
    let pid = unsafe { libc::fork() };
    if pid == 0 {
        let is_kept = |at| {
            let mut one = byte(at);
            let asked = unsafe { libc::fcntl(held.as_raw_fd(), libc::F_GETLK, &raw mut one) };
            asked == 0 && one.l_type == libc::F_WRLCK as i16 && one.l_pid == me
        };
        unsafe { libc::_exit(i32::from(!(0..LOCKS).all(is_kept))) };
    }
    let mut status = 0;
    assert_eq!(unsafe { libc::waitpid(pid, &raw mut status, 0) }, pid);
    assert_eq!(status, 0, "a lock of this process is gone");
}

/// The kernel gives a process no second filter with a listener. So it is where a recorder runs in work that another one records, and
/// the work shares the recorder's descriptors when it hears that.
#[test]
fn a_start_that_can_have_no_filter_says_so_and_closes_nothing_twice() {
    if !observer::can_notify() {
        return;
    }
    let _alone = alone();
    let scratch = Scratch::new("listens");
    scratch.write("held.txt", "one\n");
    let before = open();
    let all = || {
        let mut allow =
            libc::sock_filter { code: (libc::BPF_RET | libc::BPF_K) as u16, jt: 0, jf: 0, k: libc::SECCOMP_RET_ALLOW };
        let program = libc::sock_fprog { len: 1, filter: &raw mut allow };
        assert_eq!(unsafe { libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) }, 0);
        let (does, listens) = (libc::SECCOMP_SET_MODE_FILTER, libc::SECCOMP_FILTER_FLAG_NEW_LISTENER);
        let listener = unsafe { libc::syscall(libc::SYS_seccomp, does, listens, &raw const program) };
        assert!(listener >= 0, "{}", std::io::Error::last_os_error());
        assert!(threads() > 1, "those that this test made have its name");
        let one = |n: u32| {
            let begin = Instant::now();
            let said = run(&scratch.at, n.is_multiple_of(2)).map_err(|error| (error.kind(), error.to_string()));
            assert!(begin.elapsed() < Duration::from_secs(5), "it took {:?}", begin.elapsed());
            said
        };
        let failed: Vec<_> = (0..300).map(one).collect();
        assert_eq!(unsafe { libc::close(listener as i32) }, 0);
        failed
    };
    // Only that thread has the filter, and what it starts.
    let (failed, wrong) = beside_others(&scratch.at, || std::thread::scope(|scope| scope.spawn(all).join().unwrap()));
    for one in failed {
        let (kind, text) = one.unwrap_err();
        assert_eq!(kind, ErrorKind::ResourceBusy, "{text}");
        assert!(text.starts_with("the work can not be watched: "), "{text}");
    }
    assert_eq!(wrong, 0, "a number of this process was another file, or was closed already");
    assert_eq!((open(), left_over()), (before, 0));
}

/// Where this process can open so many files more and no other one, the start fails at one place after the other.
#[test]
fn a_start_at_the_limit_of_open_files_closes_nothing_twice() {
    let _alone = alone();
    let scratch = Scratch::new("limit");
    scratch.write("held.txt", "one\n");
    let before = open();
    let mut was: libc::rlimit = unsafe { std::mem::zeroed() };
    assert_eq!(unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut was) }, 0);
    let (came, wrong) = beside_others(&scratch.at, || {
        let mut came = Vec::new();
        for more in 0..24 {
            for _ in 0..10 {
                let now = libc::rlimit { rlim_cur: before.len() as u64 + more, ..was };
                assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &raw const now) }, 0);
                came.push((more, run(&scratch.at, more.is_multiple_of(2)).map_err(|error| error.to_string())));
            }
        }
        assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &raw const was) }, 0);
        came
    });
    let failed = came.iter().filter(|(_, one)| one.is_err()).count();
    println!("{failed} of {} failed: {:?}", came.len(), came.iter().step_by(17).collect::<Vec<_>>());
    assert!(failed > 0 && failed < came.len(), "{came:?}");
    assert_eq!(wrong, 0, "a number of this process was another file, or was closed already");
    assert_eq!((open(), left_over()), (before, 0));
}

/// The system gives a user or a container only so many threads.
#[test]
fn a_start_that_gets_no_thread_says_so_and_leaves_none() {
    let _alone = alone();
    let scratch = Scratch::new("no-thread");
    for way in [Way::Trace, Way::Notify] {
        if way == Way::Notify && !observer::can_notify() {
            continue;
        }
        let settings = Settings { way, ..common::settings(&scratch.at) };
        let before = open();
        let mut refused = 0;
        loop {
            BEFORE_NONE.set(refused);
            let started = observer::start(&["/bin/true".into()], &scratch.at, &[], &settings, true);
            let was_refused = BEFORE_NONE.replace(-1) < 0;
            let ended = started.and_then(|mut watched| watched.wait());
            assert_eq!((open(), left_over()), (before.clone(), 0), "{way:?}, where thread {refused} is refused");
            if !was_refused {
                assert_eq!(ended.unwrap(), 0);
                break;
            }
            assert_eq!(ended.unwrap_err().kind(), ErrorKind::WouldBlock);
            refused += 1;
        }
        assert!(refused > i32::from(way == Way::Notify), "{way:?}: {refused}");
    }
}
