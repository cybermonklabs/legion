//! A process that gives memory back to the kernel for the first time while it starts work, in a program of its own.
//!
//! The C library then opens a file (`/proc/sys/vm/overcommit_memory`), once in the life of a process, and holds the lock of that
//! part of its memory meanwhile. When a thread of the recorder had the filter of the work, that call could stop, and the thread
//! that had to answer it could wait for the same lock. Which thread is the first is chance, and here the allocator decides it.
#![cfg(all(target_os = "linux", target_env = "gnu"))]

mod common;

use common::Scratch;
use std::alloc::{GlobalAlloc, Layout, System};
use std::ffi::OsString;
use std::ptr::null_mut;
use std::sync::atomic::{AtomicI32, AtomicPtr, AtomicUsize, Ordering::SeqCst};
use std::sync::mpsc::channel;
use std::time::Duration;

/// The size of a variable that the work is given.
const LARGE: usize = 100_000;
const SMALL: Layout = Layout::new::<[u8; 5000]>();

/// The thread that waits for the end of the test, which has to come to its end in any case.
static WAITS: AtomicI32 = AtomicI32::new(0);
/// The thread that asks for the start, and the first other one that frees what holds such a variable.
static STARTER: AtomicI32 = AtomicI32::new(0);
static GIVES: AtomicI32 = AtomicI32::new(0);
/// Pieces of the starter's memory, and how many of them others gave back.
static PIECES: [AtomicPtr<u8>; 256] = [const { AtomicPtr::new(null_mut()) }; 256];
static TAKEN: AtomicUsize = AtomicUsize::new(0);

/// The allocator of the system. From the moment in which another thread than the starter frees a large piece, all that is free at
/// the end of a thread's memory goes back to the kernel, and each other thread that takes memory first gives a piece back that the
/// starter took. For that it needs the lock of the starter's memory.
struct Gives;

unsafe impl GlobalAlloc for Gives {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        let gives = GIVES.load(SeqCst);
        if gives != 0
            && ![gives, WAITS.load(SeqCst)].contains(&unsafe { libc::syscall(libc::SYS_gettid) as libc::pid_t })
        {
            let piece = PIECES.get(TAKEN.fetch_add(1, SeqCst)).map_or(null_mut(), |one| one.swap(null_mut(), SeqCst));
            if !piece.is_null() {
                unsafe { System.dealloc(piece, SMALL) };
            }
        }
        unsafe { System.alloc(layout) }
    }

    unsafe fn dealloc(&self, at: *mut u8, layout: Layout) {
        if layout.size() >= LARGE && STARTER.load(SeqCst) != 0 {
            let this = unsafe { libc::syscall(libc::SYS_gettid) as libc::pid_t };
            if this != STARTER.load(SeqCst) && GIVES.compare_exchange(0, this, SeqCst, SeqCst).is_ok() {
                unsafe { libc::mallopt(libc::M_TRIM_THRESHOLD, 0) };
            }
        }
        unsafe { System.dealloc(at, layout) };
    }
}

#[global_allocator]
static ALLOCATOR: Gives = Gives;

#[test]
fn a_start_comes_to_its_end_also_where_another_thread_gives_memory_back_for_the_first_time() {
    unsafe {
        // Nothing goes back until then, and each large piece comes from the memory of the thread that takes it.
        libc::mallopt(libc::M_TRIM_THRESHOLD, libc::c_int::MAX);
        libc::mallopt(libc::M_MMAP_THRESHOLD, 32 << 20);
        libc::mallopt(libc::M_TOP_PAD, 0);
    }
    WAITS.store(unsafe { libc::syscall(libc::SYS_gettid) as libc::pid_t }, SeqCst);
    let (say, said) = channel();
    std::thread::spawn(move || {
        PIECES.iter().for_each(|one| one.store(unsafe { System.alloc(SMALL) }, SeqCst));
        // What is free at the end of this thread's memory from now on.
        drop(std::hint::black_box((0..80).map(|_| vec![1u8; LARGE]).collect::<Vec<_>>()));
        STARTER.store(unsafe { libc::syscall(libc::SYS_gettid) as libc::pid_t }, SeqCst);
        let scratch = Scratch::new("gives-back");
        let env: Vec<_> = (0..8).map(|at| (format!("LARGE_{at}"), OsString::from("x".repeat(LARGE)))).collect();
        let settings = common::settings(&scratch.at);
        let mut watched = observer::start(&["/bin/true".into()], &scratch.at, &env, &settings, false).unwrap();
        let ended = watched.wait().unwrap();
        let asked: Vec<String> = common::all(&watched.whole(&[])).iter().map(|one| format!("{:?}", one.0)).collect();
        let _ = say.send((ended, asked));
    });
    let Ok((ended, asked)) = said.recv_timeout(Duration::from_secs(20)) else {
        // Else each thread that says so, and needs memory for that, waits for the same lock.
        GIVES.store(0, SeqCst);
        panic!("the start does not come to its end");
    };
    println!("thread {} gave back first, {} pieces after it", GIVES.load(SeqCst), TAKEN.load(SeqCst));
    assert_eq!(ended, 0);
    let ours: Vec<_> = asked.iter().filter(|one| one.contains("overcommit")).collect();
    assert!(ours.is_empty(), "what the recorder itself opened: {ours:?}");
}
