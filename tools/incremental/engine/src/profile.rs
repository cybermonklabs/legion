//! Where the time of the engine goes. Each class counts its calls and its time on the thread that calls it; a call within a
//! call of the same class counts once. Where `INCREMENTAL_PROFILE` is set, the engine writes one line at its end:
//! `{"profile": …}`, on standard error where it is `1` and else at the end of the file that it names, with the time of the whole process, its CPU time and that of the processes that it
//! waited for (the plug-in and what that started), its largest memory, and counts that the engine notes.

use serde_json::{Map, Value, json};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::sync::Mutex;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::time::{Duration, Instant};

/// What the engine does.
#[derive(Clone, Copy, Debug)]
pub enum Class {
    /// Looks at a file, a directory, a link, a program or a variable: what it is now, or whether it changed since a moment.
    Look,
    /// Reads the bytes of a file for their digest. This is part of [`Class::Look`] where a look does it.
    Hash,
    /// Reads the records of the store and makes them its own.
    Records,
    /// Reads the layers and the stamps of the store.
    Layers,
    /// Waits for a line of the plug-in.
    Plugin,
    /// Writes records, layers and stamps to the store.
    Write,
    /// Starts the plug-in, until its first line (trial).
    Start,
    /// Turns a request into text, or into the values of a host's language (trial).
    Text,
    /// Decides about units (trial).
    Compare,
    /// Lets the plug-in end (trial).
    End,
    /// Opens the store and the project, but for the records (trial).
    Open,
    /// Gives out a result that holds, and writes what a run ends with (trial).
    Give,
    /// Frees the memory of the engine (trial).
    Free,
    /// Works out which unit reads what another one made (trial).
    Reads,
    /// Asks which units there are (trial).
    Units,
    /// Compares what kept looks gave with what is so now, after an output was put back (trial).
    Confirm,
    /// All else on the thread of the engine (trial).
    Rest,
}

const COUNT: usize = 17;
const CLASSES: [Class; COUNT] = [
    Class::Look,
    Class::Hash,
    Class::Records,
    Class::Layers,
    Class::Plugin,
    Class::Write,
    Class::Start,
    Class::Text,
    Class::Compare,
    Class::End,
    Class::Open,
    Class::Give,
    Class::Free,
    Class::Reads,
    Class::Units,
    Class::Confirm,
    Class::Rest,
];
static NS: [AtomicU64; COUNT] = [const { AtomicU64::new(0) }; COUNT];
static CALLS: [AtomicU64; COUNT] = [const { AtomicU64::new(0) }; COUNT];
static BYTES: [AtomicU64; COUNT] = [const { AtomicU64::new(0) }; COUNT];
/// The time of each class on the thread of the engine without what other classes took within it, so that these add up to the
/// whole (trial).
static OWN: [AtomicU64; COUNT] = [const { AtomicU64::new(0) }; COUNT];

/// The time of `CLOCK_MONOTONIC`, which is the same for all processes of the machine (trial).
pub fn clock_ns() -> u64 {
    let mut now = libc::timespec { tv_sec: 0, tv_nsec: 0 };
    // SAFETY: it writes one timespec.
    unsafe { libc::clock_gettime(libc::CLOCK_MONOTONIC, &raw mut now) };
    now.tv_sec.cast_unsigned() * 1_000_000_000 + now.tv_nsec.cast_unsigned()
}

thread_local! {
    static LAST: Cell<Option<u64>> = const { Cell::new(None) };
    static STACK: std::cell::RefCell<Vec<Class>> = const { std::cell::RefCell::new(Vec::new()) };
}

/// Gives the time since the last change of class to the class that was on top (trial).
fn turn() {
    let Some(last) = LAST.get() else { return };
    let now = clock_ns();
    let top = STACK.with(|stack| stack.borrow().last().copied().unwrap_or(Class::Rest));
    OWN[top as usize].fetch_add(now - last, Relaxed);
    LAST.set(Some(now));
}

/// From now on the time of this thread is split among the classes (trial).
pub fn begin() {
    if is_on() {
        LAST.set(Some(clock_ns()));
        event_at("begin");
    }
}

/// Keeps when this was (trial).
pub fn event_at(what: &str) {
    if is_on()
        && let Ok(mut events) = EVENTS.lock()
    {
        events.push(json!(["at", what, clock_ns()]));
    }
}
static NOTES: Mutex<BTreeMap<&'static str, u64>> = Mutex::new(BTreeMap::new());
static EVENTS: Mutex<Vec<Value>> = Mutex::new(Vec::new());

thread_local! {
    static DEPTH: [Cell<u32>; COUNT] = const { [const { Cell::new(0) }; COUNT] };
}

impl Class {
    fn name(self) -> &'static str {
        match self {
            Self::Look => "look",
            Self::Hash => "hash",
            Self::Records => "records",
            Self::Layers => "layers",
            Self::Plugin => "plugin",
            Self::Write => "write",
            Self::Start => "start",
            Self::Text => "text",
            Self::Compare => "compare",
            Self::End => "end",
            Self::Open => "open",
            Self::Give => "give",
            Self::Free => "free",
            Self::Reads => "reads",
            Self::Units => "units",
            Self::Confirm => "confirm",
            Self::Rest => "rest",
        }
    }
}

/// Counts the time from now until it goes away for its class.
pub struct Span(Class, Option<Instant>);

impl Span {
    /// Begins a call.
    pub fn new(class: Class) -> Self {
        turn();
        STACK.with(|stack| stack.borrow_mut().push(class));
        let depth = DEPTH.with(|depth| depth[class as usize].replace(depth[class as usize].get() + 1));
        if depth > 0 {
            return Self(class, None);
        }
        CALLS[class as usize].fetch_add(1, Relaxed);
        Self(class, Some(Instant::now()))
    }
}

impl Drop for Span {
    fn drop(&mut self) {
        turn();
        STACK.with(|stack| stack.borrow_mut().pop());
        DEPTH.with(|depth| depth[self.0 as usize].set(depth[self.0 as usize].get() - 1));
        if let Some(began) = self.1 {
            let ns = u64::try_from(began.elapsed().as_nanos()).unwrap_or(u64::MAX);
            NS[self.0 as usize].fetch_add(ns, Relaxed);
        }
    }
}

/// Counts bytes that a class read.
pub fn bytes(class: Class, count: usize) {
    BYTES[class as usize].fetch_add(count as u64, Relaxed);
}

/// Adds to a count of its own name.
pub fn note(name: &'static str, count: u64) {
    if let Ok(mut notes) = NOTES.lock() {
        *notes.entry(name).or_default() += count;
    }
}

/// Keeps what took a while once, such as a request to the plug-in, where the line is asked for.
pub fn event(what: &str, count: usize, took: Duration) {
    if is_on()
        && let Ok(mut events) = EVENTS.lock()
    {
        events.push(json!([what, count, seconds(took)]));
    }
}

/// Whether the line is asked for.
pub fn is_on() -> bool {
    static ON: std::sync::OnceLock<bool> = std::sync::OnceLock::new();
    *ON.get_or_init(|| std::env::var_os("INCREMENTAL_PROFILE").is_some())
}

fn seconds(duration: Duration) -> f64 {
    (duration.as_secs_f64() * 1000.0).round() / 1000.0
}

/// What the kernel says of this process. The name of its program is in it, which the kernel cuts after 15 bytes, in the
/// middle of a letter too.
fn said_of_itself(what: &str) -> String {
    let said = std::fs::read(format!("/proc/self/{what}")).unwrap_or_default();
    String::from_utf8_lossy(&said).into_owned()
}

/// User and system CPU seconds of this process, and of the children that it waited for, from `/proc/self/stat` (in ticks
/// of 1/100 s, as Linux gives them to every program), and its largest memory in MB from `/proc/self/status`. Zero where
/// these files are not there.
fn usage() -> ([f64; 4], f64) {
    let stat = said_of_itself("stat");
    // The name of the program is in brackets and may hold spaces; the fields after it are the 3rd on.
    let fields: Vec<&str> = stat.rsplit_once(')').map_or("", |(_, rest)| rest).split_whitespace().collect();
    let ticks = |at: usize| {
        fields.get(at - 3).and_then(|one| one.parse::<u32>().ok()).map_or(0.0, |one| f64::from(one) / 100.0)
    };
    let status = said_of_itself("status");
    let kb = |line: &str| line.strip_prefix("VmHWM:")?.trim().strip_suffix("kB")?.trim().parse::<u32>().ok();
    let max_mb = status.lines().find_map(kb).map_or(0.0, |kb| f64::from(kb) / 1024.0);
    ([ticks(14), ticks(15), ticks(16), ticks(17)], max_mb)
}

/// The user and system CPU milliseconds of the children that this process waited for so far, from `/proc/self/stat`. Zero
/// where that file is not there.
pub fn children_cpu_ms() -> u64 {
    let stat = said_of_itself("stat");
    let fields: Vec<&str> = stat.rsplit_once(')').map_or("", |(_, rest)| rest).split_whitespace().collect();
    let ticks = |at: usize| fields.get(at - 3).and_then(|one| one.parse::<u64>().ok()).unwrap_or(0);
    (ticks(16) + ticks(17)) * 10
}

/// The line, for a process that began at `began`.
pub fn line(began: Instant) -> Value {
    turn();
    event_at("end");
    let mut classes = Map::new();
    for class in CLASSES {
        let at = class as usize;
        let ns = NS[at].load(Relaxed);
        let mut one = json!({"s": seconds(Duration::from_nanos(ns)), "calls": CALLS[at].load(Relaxed), "own_ns": OWN[at].load(Relaxed)});
        let bytes = BYTES[at].load(Relaxed);
        if bytes > 0 {
            one["bytes"] = json!(bytes);
        }
        classes.insert(class.name().to_owned(), one);
    }
    let (cpu, max_mb) = usage();
    json!({"profile": {
        "wall_s": seconds(began.elapsed()),
        "cpu_s": {"user": cpu[0], "system": cpu[1]},
        "children_cpu_s": {"user": cpu[2], "system": cpu[3]},
        "max_rss_mb": (max_mb * 10.0).round() / 10.0,
        "classes": classes,
        "counts": NOTES.lock().map(|notes| notes.clone()).unwrap_or_default(),
        "events": EVENTS.lock().map(|events| events.clone()).unwrap_or_default(),
    }})
}

/// Writes the line on standard error where `INCREMENTAL_PROFILE` is `1`, and else adds it to the file that it names.
pub fn write(began: Instant) {
    let line = line(began);
    let path = std::env::var_os("INCREMENTAL_PROFILE").unwrap_or_default();
    LAST.set(None);
    if path == "1" {
        return crate::out::warn(line);
    }
    let file = std::fs::OpenOptions::new().create(true).append(true).open(path);
    let _ = file.and_then(|mut file| std::io::Write::write_all(&mut file, format!("{line}\n").as_bytes()));
}

#[cfg(test)]
mod tests {
    use super::{Class, Span};

    #[test]
    fn a_call_within_a_call_of_its_class_counts_once() {
        let outer = Span::new(Class::Write);
        let inner = Span::new(Class::Write);
        let other = Span::new(Class::Look);
        assert!(outer.1.is_some() && inner.1.is_none() && other.1.is_some());
        drop((inner, other, outer));
        assert!(Span::new(Class::Write).1.is_some(), "the outer one ended");
    }
}
