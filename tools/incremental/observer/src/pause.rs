//! MEASURE only: who holds a lock while another thread waits for it, and which calls are answered late.

use std::fs::File;
use std::io::Write;
use std::panic::Location;
use std::sync::{Mutex, MutexGuard, OnceLock};
use std::time::{Duration, Instant, SystemTime};

/// From when on a wait is written down.
pub const LONG: Duration = Duration::from_millis(200);

fn now() -> f64 {
    SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).map_or(0.0, |since| since.as_secs_f64())
}

/// Writes a line that says when something began that ends now.
pub fn note(what: &str, took: Duration, text: &str) {
    static TO: OnceLock<Option<Mutex<File>>> = OnceLock::new();
    let to = TO.get_or_init(|| {
        let name = format!("/work/evidence/pause/engine-{}.log", std::process::id());
        File::options().create(true).append(true).open(name).ok().map(Mutex::new)
    });
    if let Some(Ok(mut to)) = to.as_ref().map(Mutex::lock) {
        let took = took.as_secs_f64();
        let _ = writeln!(to, "{what} {:.3} {took:.3} {} {text}", now() - took, unsafe { libc::gettid() });
    }
}

/// Which place took a lock last, when, and in which thread.
pub type Holder = Mutex<Option<(&'static Location<'static>, Instant, i32)>>;

/// Takes a lock, and says who had it where that took long.
pub fn taken<'a, T>(lock: &'a Mutex<T>, holder: &Holder, by: &'static Location<'static>, name: &str) -> MutexGuard<'a, T> {
    let tid = unsafe { libc::gettid() };
    let set = || {
        if let Ok(mut holder) = holder.lock() {
            *holder = Some((by, Instant::now(), tid));
        }
    };
    if let Ok(got) = lock.try_lock() {
        set();
        return got;
    }
    let had = holder.lock().ok().and_then(|holder| *holder);
    let began = Instant::now();
    let got = lock.lock().unwrap_or_else(|held| held.into_inner());
    let took = began.elapsed();
    if took > LONG {
        let last = holder.lock().ok().and_then(|holder| *holder);
        let text = |one: Option<(&'static Location<'static>, Instant, i32)>| {
            one.map_or("nobody".to_owned(), |(at, since, tid)| {
                format!("{}:{} thread {tid} {:.3} s ago", at.file().rsplit('/').next().unwrap_or(""), at.line(), since.elapsed().as_secs_f64())
            })
        };
        note("wait", took, &format!("{name} for {}:{}; held at first by {}, last by {}", by.file().rsplit('/').next().unwrap_or(""), by.line(), text(had), text(last)));
    }
    set();
    got
}
