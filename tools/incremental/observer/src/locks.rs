//! For measuring only, and never to publish: how long each place waits for the state of the recorder and how long it holds it. With
//! `INCREMENTAL_LOCKS=<file>` it adds its lines to that file when the program ends.

use std::io::Write;
use std::ops::{Deref, DerefMut};
use std::panic::Location;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::sync::{MutexGuard, OnceLock};
use std::time::Instant;

const PLACES: usize = 8192;
const CALLS: usize = 512;

/// Count, waited, longest wait, held, longest hold; all times in nanoseconds.
struct Sum([AtomicU64; 5]);

impl Sum {
    #[allow(clippy::declare_interior_mutable_const)]
    const NEW: Self = Self([const { AtomicU64::new(0) }; 5]);

    fn add(&self, waited: u64, held: u64) {
        self.0[0].fetch_add(1, Relaxed);
        self.0[1].fetch_add(waited, Relaxed);
        self.0[2].fetch_max(waited, Relaxed);
        self.0[3].fetch_add(held, Relaxed);
        self.0[4].fetch_max(held, Relaxed);
    }

    fn says(&self, what: &str, at: usize) -> Option<String> {
        let [count, waited, longest_wait, held, longest] = [0, 1, 2, 3, 4].map(|at| self.0[at].load(Relaxed));
        let (s, ms) = (|ns: u64| ns as f64 / 1e9, |ns: u64| ns as f64 / 1e6);
        (count != 0).then(|| {
            format!(
                "{{\"{what}\": {at}, \"count\": {count}, \"waited_s\": {:.3}, \"longest_wait_ms\": {:.3}, \"held_s\": {:.3}, \"longest_ms\": {:.3}}}\n",
                s(waited), ms(longest_wait), s(held), ms(longest)
            )
        })
    }
}

static BY_PLACE: [Sum; PLACES] = [Sum::NEW; PLACES];
static BY_CALL: [Sum; CALLS] = [Sum::NEW; CALLS];
static SINCE: OnceLock<Option<(Instant, std::path::PathBuf)>> = OnceLock::new();

/// Whether it measures at all.
pub fn is_on() -> bool {
    SINCE
        .get_or_init(|| {
            let to = std::env::var_os("INCREMENTAL_LOCKS")?;
            unsafe { libc::atexit(says) };
            Some((Instant::now(), to.into()))
        })
        .is_some()
}

extern "C" fn says() {
    let Some(Some((since, to))) = SINCE.get() else { return };
    let mut text = format!("{{\"pid\": {}, \"wall_s\": {:.3}}}\n", std::process::id(), since.elapsed().as_secs_f64());
    text.extend(BY_PLACE.iter().enumerate().filter_map(|(at, one)| one.says("line", at)));
    text.extend(BY_CALL.iter().enumerate().filter_map(|(at, one)| one.says("call", at)));
    if let Ok(mut file) = std::fs::File::options().append(true).create(true).open(to) {
        let _ = file.write_all(text.as_bytes());
    }
}

/// The state, held by the place that asked for it.
pub struct Held<'a, T> {
    guard: Option<MutexGuard<'a, T>>,
    at: Option<(&'static Location<'static>, u64, Instant)>,
}

#[track_caller]
pub fn hold<'a, T>(lock: impl FnOnce() -> MutexGuard<'a, T>) -> Held<'a, T> {
    if !is_on() {
        return Held { guard: Some(lock()), at: None };
    }
    let begin = Instant::now();
    let guard = lock();
    let now = Instant::now();
    Held { guard: Some(guard), at: Some((Location::caller(), (now - begin).as_nanos() as u64, now)) }
}

impl<T> Deref for Held<'_, T> {
    type Target = T;
    fn deref(&self) -> &T {
        self.guard.as_ref().unwrap()
    }
}

impl<T> DerefMut for Held<'_, T> {
    fn deref_mut(&mut self) -> &mut T {
        self.guard.as_mut().unwrap()
    }
}

impl<T> Drop for Held<'_, T> {
    fn drop(&mut self) {
        let held = self.at.map(|(at, waited, since)| (at, waited, since.elapsed().as_nanos() as u64));
        drop(self.guard.take());
        if let Some((at, waited, held)) = held {
            BY_PLACE[(at.line() as usize).min(PLACES - 1)].add(waited, held);
        }
    }
}

/// How long the recorder had this call, from its take to the answer.
pub fn served(call: i32, since: Option<Instant>) {
    if let Some(since) = since {
        BY_CALL[(call.max(0) as usize).min(CALLS - 1)].add(0, since.elapsed().as_nanos() as u64);
    }
}
