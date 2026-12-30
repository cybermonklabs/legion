//! The result first and the record afterwards: `run --then-record`.
//!
//! The recorder makes a run slower, and nobody should wait for it. So such a run gives its results without a recorder, and then
//! starts itself once more under it, behind the user and behind all else that the machine does. That second run makes the records.
//! The next engine in this project ends it at once: what was recorded by then stays, and all else runs again. No result of the
//! first run is ever kept for itself.
//!
//! A unit that asks how far behind it runs has another answer there than in a run of the user. So these few are recorded once more, as
//! a run of the user goes, when all others are done.
//!
//! The two runs can end differently. The next run says so for each such unit, and one that failed first is not kept as good.

use crate::engine::Engine;
use crate::message::{Complete, Ended, Question};
use crate::store::Store;
use crate::world::digest;
use crate::{Error, On as _, Result, start};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

/// What the first run leaves for whoever comes next.
#[derive(Debug, Serialize, Deserialize)]
struct Left {
    recorder: Process,
    /// When the first run ended, in milliseconds since 1970.
    since_ms: u64,
    /// Each unit of the first run that has no record that may be used, and whether it had a result.
    units: BTreeMap<String, bool>,
}

/// A process, so that no other one with the same number is taken for it.
#[derive(Debug, PartialEq, Eq, Serialize, Deserialize)]
struct Process {
    number: u32,
    /// When it began, as the kernel counts.
    began: u64,
    /// The numbers of which boot and which container these are.
    space: String,
}

impl Process {
    /// The process that has this number now.
    fn of(number: u32) -> Option<Self> {
        let stat = String::from_utf8_lossy(&fs::read(format!("/proc/{number}/stat")).ok()?).into_owned();
        // The name of the program stands in brackets and may hold anything.
        let mut fields = stat.rsplit_once(')')?.1.split_whitespace();
        let is_over = fields.next().is_none_or(|state| state == "Z" || state == "X");
        let began = fields.nth(18)?.parse().ok()?;
        let boot = fs::read_to_string("/proc/sys/kernel/random/boot_id").ok()?;
        let space = format!("{} {}", boot.trim(), fs::read_link("/proc/self/ns/pid").ok()?.display());
        (!is_over).then_some(Self { number, began, space })
    }
}

/// The directory of these files in a store, and the name for this project in it. The root is whole and leads through no link, and a
/// slash at its end is no other root.
fn at(store: &Path, root: &Path) -> (PathBuf, String) {
    let root: PathBuf = root.components().collect();
    (store.join("recordings"), digest(root.as_os_str().as_encoded_bytes()))
}

fn read(store: &Path, root: &Path) -> Result<Option<(PathBuf, Left)>> {
    let (dir, name) = at(store, root);
    let path = dir.join(name + ".json");
    match fs::read(&path) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
        // It only says what to end and what to tell. A part of it, as after a crash, says nothing.
        bytes => Ok(serde_json::from_slice(&bytes.on(path.display())?).ok().map(|left| (path, left))),
    }
}

/// Ends the recording that goes on in this project, if one does, with all that it started, and waits until it is gone. This comes
/// before the lock of the project is taken, which that recording holds.
pub fn stop(store: &Path, root: &Path) -> Result<()> {
    let Some((_, left)) = read(store, root)? else { return Ok(()) };
    if left.recorder.number != std::process::id() {
        end(&left.recorder)?;
    }
    Ok(())
}

/// One process, held by a descriptor that stands for it alone, whoever gets its number later.
#[cfg(target_os = "linux")]
struct Held {
    number: u32,
    descriptor: std::os::fd::OwnedFd,
}

#[cfg(target_os = "linux")]
impl Held {
    /// The process that has this number now, if it is not over.
    fn of(number: u32) -> Option<(Self, Process)> {
        use std::os::fd::FromRawFd as _;
        let descriptor = unsafe { libc::syscall(libc::SYS_pidfd_open, libc::pid_t::try_from(number).ok()?, 0) };
        let descriptor = libc::c_int::try_from(descriptor).ok().filter(|descriptor| *descriptor >= 0)?;
        let descriptor = unsafe { std::os::fd::OwnedFd::from_raw_fd(descriptor) };
        Some((Self { number, descriptor }, Process::of(number)?))
    }

    fn signal(&self, signal: libc::c_int) {
        use std::os::fd::AsRawFd as _;
        let none = std::ptr::null::<libc::siginfo_t>();
        unsafe { libc::syscall(libc::SYS_pidfd_send_signal, self.descriptor.as_raw_fd(), signal, none, 0) };
    }

    /// Waits until it is over, no longer than to this moment. Says whether it is.
    fn is_over_by(&self, latest: Instant) -> bool {
        use std::os::fd::AsRawFd as _;
        let mut ends = libc::pollfd { fd: self.descriptor.as_raw_fd(), events: libc::POLLIN, revents: 0 };
        let left = latest.saturating_duration_since(Instant::now()).as_millis();
        unsafe { libc::poll(&raw mut ends, 1, i32::try_from(left).unwrap_or(i32::MAX)) == 1 }
    }
}

/// Each process below the recorder is ended by itself: the kernel ends with the recorder only what that traces at the moment, and
/// a program that sleeps can be none of these. All are stopped first, so that none starts another one meanwhile. What lost its
/// parent is below the recorder too, since that takes it in.
#[cfg(target_os = "linux")]
fn end(recorder: &Process) -> Result<()> {
    let Some((top, _)) = Held::of(recorder.number).filter(|(_, now)| now == recorder) else { return Ok(()) };
    top.signal(libc::SIGSTOP);
    let mut all = vec![top];
    loop {
        let new =
            start::below(recorder.number).into_iter().filter(|number| all.iter().all(|one| one.number != *number));
        let new: Vec<Held> = new.filter_map(Held::of).map(|(one, _)| one).collect();
        if new.is_empty() {
            break;
        }
        new.iter().for_each(|one| one.signal(libc::SIGSTOP));
        all.extend(new);
    }
    all.iter().for_each(|one| one.signal(libc::SIGKILL));
    let latest = Instant::now() + Duration::from_secs(10);
    match all.iter().find(|one| !one.is_over_by(latest)) {
        Some(one) => Err(Error::new(format!("process {} of the recording of an earlier run does not end", one.number))),
        None => Ok(()),
    }
}

#[cfg(not(target_os = "linux"))]
fn end(_: &Process) -> Result<()> {
    Ok(())
}

/// Compares how the units ended without a recorder and then under it, says where the two differ, and withdraws the record of each
/// unit that failed first. The engine has the records by now.
pub fn tell(engine: &mut Engine, store: &Path, root: &Path) -> Result<()> {
    let Some((path, left)) = read(store, root)? else { return Ok(()) };
    for (unit, was_good) in &left.units {
        let newer = engine.store().records(unit).iter().filter(|record| record.at_ms >= left.since_ms);
        let mut recorded = newer.filter(|record| record.complete == Complete::Yes && record.observed_by.is_some());
        let Some(record) = recorded.next().cloned() else { continue };
        match (was_good, record.ended == Ended::Done) {
            (true, false) => crate::aside::tell(&format!(
                "{unit}: it had a result when it ran without the recorder, and failed as it was recorded. It is not kept, and runs \
                 again. What the recorder saw is in {}",
                path.with_extension("log").display()
            )),
            (false, true) => {
                let why = "it failed without the recorder, and had a result as it was recorded";
                engine.withdraw(&record, why)?;
                crate::aside::tell(&format!("{unit}: {why}. So that result is not kept, and it runs again"));
            }
            _ => {}
        }
    }
    fs::remove_file(&path).on(path.display())
}

/// Starts this program once more, with the words that it was given, to record these units: each that has no record that may be
/// used, and whether it had a result. The lock of the project has to be held until this returns, so that nobody else comes in
/// before they can know of the recording. Gives where what it says goes.
pub fn begin(store: &Path, root: &Path, units: BTreeMap<String, bool>) -> Result<PathBuf> {
    let (dir, name) = at(store, root);
    fs::create_dir_all(&dir).on(dir.display())?;
    let log = dir.join(name.clone() + ".log");
    let out = fs::File::create(&log).on(log.display())?;
    let mut words: Vec<_> = std::env::args_os().skip(1).collect();
    let own = words.iter().position(|word| word == "--").unwrap_or(words.len());
    let of_plugin = words.split_off(own);
    // What ran because it was asked for needs its record once.
    words.retain(|word| word != "--force");
    words.iter_mut().filter(|word| *word == THEN_RECORD).for_each(|word| *word = RECORDING.into());
    let mut recorder = Command::new(std::env::current_exe().on("this program")?);
    recorder.args(words).args(of_plugin).env_remove("INCREMENTAL_PROFILE");
    recorder.stdin(Stdio::null()).stdout(out.try_clone().on(log.display())?).stderr(out);
    let number = recorder.spawn().on("the recording")?.id();
    let since = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default();
    let since_ms = u64::try_from(since.as_millis()).unwrap_or(u64::MAX);
    // One that is gone already has nothing to end.
    let gone = || Process { number, began: 0, space: String::new() };
    let left = Left { recorder: Process::of(number).unwrap_or_else(gone), since_ms, units };
    let (path, scratch) = (dir.join(name.clone() + ".json"), dir.join(name + ".new"));
    fs::write(&scratch, serde_json::to_vec(&left).on("what the next run is told")?).on(scratch.display())?;
    fs::rename(&scratch, &path).on(path.display())?;
    Ok(log)
}

/// The option of the first run, and the one that it gives to the second. That one gives the last one to the run that does the work
/// behind the user, and waits for it: no process can come forward again.
pub const THEN_RECORD: &str = "--then-record";
/// See [`THEN_RECORD`].
pub const RECORDING: &str = "--recording";
/// See [`THEN_RECORD`].
pub const BEHIND: &str = "--recording-behind";

/// Records all of it behind the user, by a process of its own. Then gives the units whose new record says how far behind that was: it
/// can hold in no run of the user.
pub fn behind(store: &Path, root: &Path) -> Result<Vec<String>> {
    // No key at the terminal ends it, and no test can open that.
    #[cfg(target_os = "linux")]
    unsafe {
        libc::setsid();
    }
    let mut words: Vec<_> = std::env::args_os().skip(1).collect();
    // The plug-in's own words come after this one.
    words.iter_mut().find(|word| *word == RECORDING).into_iter().for_each(|word| *word = BEHIND.into());
    Command::new(std::env::current_exe().on("this program")?).args(words).status().on("the recording")?;
    let Some((_, left)) = read(store, root)? else { return Ok(Vec::new()) };
    let store = Store::open(store)?;
    let asked = |unit: &String| {
        let newest = store.records(unit).iter().find(|record| record.at_ms >= left.since_ms);
        let mut notes = newest.into_iter().flat_map(|record| &record.notes).flat_map(|list| list.iter());
        notes.any(|note| *store.facts.question(*note) == Question::Host("nice".to_owned()))
    };
    Ok(left.units.into_keys().filter(asked).collect())
}

/// Puts this process and all that it starts after all else for the processor and the disk.
pub fn step_back() {
    #[cfg(target_os = "linux")]
    unsafe {
        /// The class for what works while nothing else wants the disk, for this process.
        const IDLE: libc::c_int = 3 << 13;
        libc::setpriority(libc::PRIO_PROCESS, 0, 19);
        libc::syscall(libc::SYS_ioprio_set, 1, 0, IDLE);
    }
}
