//! Measuring only (INFRA-9656), never to be joined: what the threads that serve do with their time, how many calls a signal took back,
//! who waits for the state and who holds it. All 5 s the sums go as one line of JSON into the directory `METER`.
#![allow(missing_docs, clippy::all)]

use libc::*;
use std::cell::Cell;
use std::io::Write as _;
use std::sync::MutexGuard;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering::*};
use std::time::Instant;

const Z: AtomicU64 = AtomicU64::new(0);

/// By line of `world.rs`: how often taken, how often after a wait, the wait, the longest, how long held, the longest, and the wait
/// of others that began while this line held it.
static SITES: [[AtomicU64; 7]; 4096] = [const { [Z; 7] }; 4096];
/// By number of the call: how many, the time from the take to the answer, the longest, processor of it, wait for the state in it, how
/// many were gone at the answer, and of the time `World::take`.
static CALLS: [[AtomicU64; 7]; 512] = [const { [Z; 7] }; 512];
static HOLDER: AtomicUsize = AtomicUsize::new(0);
static FIRST: AtomicU64 = AtomicU64::new(0);
static LAST: AtomicU64 = AtomicU64::new(0);
static TAKEN: AtomicU64 = AtomicU64::new(0);
static NONE: AtomicU64 = AtomicU64::new(0);
/// The time in the call that waits for the next one.
static IDLE: AtomicU64 = AtomicU64::new(0);

const FRAMES: usize = 24;
const SAMPLES: usize = 1 << 17;
static STACKS: [AtomicU64; FRAMES * SAMPLES] = [const { Z }; FRAMES * SAMPLES];
static SAMPLE: AtomicUsize = AtomicUsize::new(0);

thread_local! { static WAITED: Cell<u64> = const { Cell::new(0) }; static TOP: Cell<u64> = const { Cell::new(0) }; }

fn ns(since: Instant) -> u64 {
    since.elapsed().as_nanos() as u64
}

pub struct Held<'a, T> {
    guard: Option<MutexGuard<'a, T>>,
    line: usize,
    since: Instant,
}

impl<'a, T> Held<'a, T> {
    #[track_caller]
    pub fn new(lock: &'a std::sync::Mutex<T>) -> Self {
        let line = std::panic::Location::caller().line() as usize % SITES.len();
        let site = &SITES[line];
        let guard = match lock.try_lock() {
            Ok(guard) => guard,
            Err(std::sync::TryLockError::Poisoned(held)) => held.into_inner(),
            Err(std::sync::TryLockError::WouldBlock) => {
                let (by, since) = (HOLDER.load(Relaxed), Instant::now());
                let guard = lock.lock().unwrap_or_else(|held| held.into_inner());
                let waited = ns(since);
                site[1].fetch_add(1, Relaxed);
                site[2].fetch_add(waited, Relaxed);
                site[3].fetch_max(waited, Relaxed);
                SITES[by][6].fetch_add(waited, Relaxed);
                WAITED.set(WAITED.get() + waited);
                guard
            }
        };
        site[0].fetch_add(1, Relaxed);
        HOLDER.store(line, Relaxed);
        Self { guard: Some(guard), line, since: Instant::now() }
    }
}

impl<T> std::ops::Deref for Held<'_, T> {
    type Target = T;
    fn deref(&self) -> &T {
        self.guard.as_ref().unwrap()
    }
}

impl<T> std::ops::DerefMut for Held<'_, T> {
    fn deref_mut(&mut self) -> &mut T {
        self.guard.as_mut().unwrap()
    }
}

impl<T> Drop for Held<'_, T> {
    fn drop(&mut self) {
        let held = ns(self.since);
        HOLDER.store(0, Relaxed);
        self.guard = None;
        SITES[self.line][4].fetch_add(held, Relaxed);
        SITES[self.line][5].fetch_max(held, Relaxed);
    }
}

fn cpu() -> u64 {
    let mut at: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_THREAD_CPUTIME_ID, &raw mut at) };
    at.tv_sec as u64 * 1_000_000_000 + at.tv_nsec as u64
}

pub struct One {
    nr: usize,
    since: Instant,
    cpu: u64,
    waited: u64,
}

pub fn idle(since: Instant) {
    IDLE.fetch_add(ns(since), Relaxed);
}

pub fn none() {
    NONE.fetch_add(1, Relaxed);
}

pub fn takes(id: u64, nr: i32) -> One {
    let _ = FIRST.compare_exchange(0, id, Relaxed, Relaxed);
    FIRST.fetch_min(id, Relaxed);
    LAST.fetch_max(id, Relaxed);
    TAKEN.fetch_add(1, Relaxed);
    One { nr: nr as usize % CALLS.len(), since: Instant::now(), cpu: cpu(), waited: WAITED.get() }
}

impl One {
    pub fn seen(&self) {
        CALLS[self.nr][6].fetch_add(ns(self.since), Relaxed);
    }

    pub fn ends(self, is_made: bool) {
        let (call, took) = (&CALLS[self.nr], ns(self.since));
        call[0].fetch_add(1, Relaxed);
        call[1].fetch_add(took, Relaxed);
        call[2].fetch_max(took, Relaxed);
        call[3].fetch_add(cpu() - self.cpu, Relaxed);
        call[4].fetch_add(WAITED.get() - self.waited, Relaxed);
        call[5].fetch_add(u64::from(!is_made), Relaxed);
    }
}

extern "C" fn sampled(_: c_int, _: *mut siginfo_t, context: *mut c_void) {
    let at = SAMPLE.fetch_add(1, Relaxed);
    let top = TOP.get();
    if at >= SAMPLES || top == 0 {
        return;
    }
    let registers = unsafe { &(*context.cast::<ucontext_t>()).uc_mcontext.gregs };
    let (mut frame, low) = (registers[REG_RBP as usize] as u64, registers[REG_RSP as usize] as u64);
    let put = |n: usize, address: u64| STACKS[at * FRAMES + n].store(address, Relaxed);
    put(0, registers[REG_RIP as usize] as u64);
    for n in 1..FRAMES {
        if frame < low || frame + 16 > top || frame % 8 != 0 {
            return;
        }
        put(n, unsafe { *((frame + 8) as *const u64) });
        let next = unsafe { *(frame as *const u64) };
        if next <= frame {
            return;
        }
        frame = next;
    }
}

/// This thread is one of those that serve: its stack is looked at 97 times in each second of processor that it uses.
pub fn samples() {
    let here = 0u64;
    TOP.set((&raw const here) as u64 + 1024);
    unsafe {
        let mut act: sigaction = std::mem::zeroed();
        act.sa_sigaction = sampled as *const () as usize;
        act.sa_flags = SA_SIGINFO | SA_RESTART;
        sigaction(SIGPROF, &raw const act, std::ptr::null_mut());
        let mut event: sigevent = std::mem::zeroed();
        event.sigev_notify = SIGEV_THREAD_ID;
        event.sigev_signo = SIGPROF;
        event.sigev_notify_thread_id = gettid();
        let mut timer: timer_t = std::mem::zeroed();
        let every = timespec { tv_sec: 0, tv_nsec: 1_000_000_000 / 97 };
        if timer_create(CLOCK_THREAD_CPUTIME_ID, &raw mut event, &raw mut timer) == 0 {
            timer_settime(timer, 0, &itimerspec { it_interval: every, it_value: every }, std::ptr::null_mut());
        } else {
            eprintln!("meter: no timer: {}", std::io::Error::last_os_error());
        }
    }
}

pub fn threads(given: usize) -> usize {
    std::env::var("METER_THREADS").ok().and_then(|n| n.parse().ok()).unwrap_or(given)
}

pub fn starts() {
    static ONCE: std::sync::Once = std::sync::Once::new();
    let Ok(dir) = std::env::var("METER") else { return };
    ONCE.call_once(|| {
        let id = std::process::id();
        let maps = std::fs::read_to_string("/proc/self/maps").unwrap_or_default();
        let _ = std::fs::write(format!("{dir}/maps-{id}.txt"), maps);
        let mut sums = std::fs::File::create(format!("{dir}/sums-{id}.json")).unwrap();
        let mut stacks = std::fs::File::create(format!("{dir}/stacks-{id}.txt")).unwrap();
        std::thread::spawn(move || {
            let (began, mut told) = (Instant::now(), 0);
            loop {
                std::thread::sleep(std::time::Duration::from_secs(5));
                let line = |of: &[AtomicU64; 7]| {
                    let all: Vec<_> = of.iter().map(|n| n.load(Relaxed).to_string()).collect();
                    format!("[{}]", all.join(","))
                };
                let used = |all: &[[AtomicU64; 7]]| {
                    let some = all.iter().enumerate().filter(|(_, of)| of.iter().any(|n| n.load(Relaxed) > 0));
                    some.map(|(at, of)| format!("\"{at}\":{}", line(of))).collect::<Vec<_>>().join(",")
                };
                let (first, last, taken) = (FIRST.load(Relaxed), LAST.load(Relaxed), TAKEN.load(Relaxed));
                let asked = if taken == 0 { 0 } else { last - first + 1 };
                let _ = writeln!(
                    sums,
                    "{{\"at\":{:.1},\"asked\":{asked},\"taken\":{taken},\"none\":{},\"idle\":{},\"samples\":{},\"calls\":{{{}}},\"sites\":{{{}}}}}",
                    began.elapsed().as_secs_f64(), NONE.load(Relaxed), IDLE.load(Relaxed), SAMPLE.load(Relaxed), used(&CALLS), used(&SITES),
                );
                let until = SAMPLE.load(Relaxed).min(SAMPLES).saturating_sub(4).max(told);
                let mut text = String::new();
                for at in told..until {
                    let all = STACKS[at * FRAMES..(at + 1) * FRAMES].iter().map(|n| n.load(Relaxed)).take_while(|n| *n != 0);
                    text.push_str(&all.map(|n| format!("{n:x}")).collect::<Vec<_>>().join(" "));
                    text.push('\n');
                }
                told = until;
                let _ = stacks.write_all(text.as_bytes());
            }
        });
    });
}
