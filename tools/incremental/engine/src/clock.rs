//! The time of the file systems that hold the outputs of a unit, when the line comes that says that the unit ended.
//!
//! What changes a file gives it the time of the clock of its file system, which moves in ticks. When a `ran` line comes,
//! the engine takes the time of each file system that holds an output of that unit ([`Clock::take`]), and then keeps the
//! outputs. What has the time of the line or a later one is no write of the unit: the writer of the line waits until the
//! clock moved after its last write ([`settle`]). So the record of a unit whose output somebody changed after its line is
//! incomplete ([`Said::changed`]). A change while the unit runs, before its line, is taken as its result.

use crate::message::Output;
use crate::place::Places;
use crate::reason::Gap;
use crate::store::moment_in;
use crate::world::Stamp;
use std::cmp::Ordering;
use std::collections::{BTreeMap, HashMap};
use std::fs::{self, Metadata};
use std::io;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant, SystemTime};

/// The longest tick of a kernel's clock. A file system whose clock moves in steps as long or longer gives an output a time
/// that does not tell the unit's own writes from a change after it ended, so a record with an output there is incomplete.
pub const TICK: Duration = Duration::from_millis(10);

/// [`TICK`] in nanoseconds.
const TICK_NANOS: i64 = 10_000_000;

/// What the engine says of an output that has the time of the line of its unit. Somebody changed it right after the line,
/// or the plug-in did not wait for the clock: `incremental-engine check` lists the units whose records say this.
pub const UNWAITED: &str = "has the time of the line that says that its unit ended: the plug-in did not wait until the clock \
                            of its file system moved after its last write, or it changed right after the line";

/// A time of a file system: seconds and nanoseconds since 1970.
type Time = (i64, i64);

/// This moment, as a file system says it.
pub(crate) fn time_of(time: SystemTime) -> Time {
    let since = time.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    (since.as_secs().cast_signed(), i64::from(since.subsec_nanos()))
}

/// When this changed last, as its file system says it.
pub(crate) fn changed(there: &Metadata) -> Time {
    (there.ctime(), there.ctime_nsec())
}

/// Whether what has this time of its file system can have changed at `since` or later. A time without nanoseconds is of a file
/// system that keeps whole seconds, or steps of two: what has it can have changed at any moment in them.
pub fn is_since((seconds, nanos): (i64, i64), since: SystemTime) -> bool {
    let step = if nanos == 0 { 2 } else { 0 };
    (seconds + step, nanos) >= time_of(since)
}

/// Whether what had this time at a look before `now` can change again and keep the time, where the system does not say it
/// ([`crate::start::tells`]).
pub(crate) fn is_young(changed: (i64, i64), now: SystemTime) -> bool {
    is_since(changed, now - 5 * TICK)
}

/// Reads something of a file, and says beside it whether that may be kept for the file's stamp: a later change moves the stamp
/// then, also one behind the reader. `changed` is the time that the file had at a look before the read. Whatever is kept for a
/// stamp is read by this, so the look can't come after it.
pub fn read_for<T>(path: &Path, changed: (i64, i64), read: impl FnOnce() -> T) -> (T, bool) {
    let tells = crate::start::tells(path, changed).unwrap_or_else(|| !is_young(changed, SystemTime::now()));
    (read(), tells)
}

/// The time right before `written`, at which a file was written. A file whose content gets it tells each later write by it, also one in
/// the same tick of the clock, which leaves the time of the last change as it is. It is the smallest step, so nobody else who compares
/// the times of files finds another order.
pub fn right_before(written: SystemTime) -> SystemTime {
    written - Duration::from_nanos(1)
}

/// Whether each write from now on gives another time of the content than this file has, if nothing but [`right_before`] can have made that
/// one the smaller one.
pub fn is_right_before(modified: (i64, i64), changed: (i64, i64)) -> bool {
    modified < changed
}

/// Whether the `write` that gave a file of this size this time can still go on at `looked`. A file gets its time as a write
/// begins. One call writes 2 GiB at most, and here it gets ten seconds and one more for each 4 MB of the file.
pub fn can_go_on(changed: (i64, i64), size: u64, looked: SystemTime) -> bool {
    is_since(changed, looked - Duration::from_secs(10) - Duration::from_millis(size.min(1 << 31) / 4000))
}

/// Where the times of file systems can be had.
#[derive(Clone, Debug)]
pub struct Clock {
    /// A directory of the store, where a named file can be written for a moment.
    store: PathBuf,
    /// Where the places are that the outputs are below.
    places: Places,
}

impl Clock {
    /// The clock of a store's directory and of the places of a project.
    pub fn new(store: PathBuf, places: Places) -> Self {
        Self { store, places }
    }

    /// Where these outputs are, as far as their places are known.
    pub fn paths<'o>(&self, outputs: impl IntoIterator<Item = &'o Output>) -> Vec<PathBuf> {
        let path = |output: &Output| match output {
            Output::Path(below) => self.places.at(below),
            Output::Text(_) => None,
        };
        outputs.into_iter().filter_map(path).collect()
    }

    /// The time now of each file system that holds one of these outputs. Of an output that is a link, that is the file
    /// system of the link: where it leads is no part of the output. The look at each file of them that nobody may write
    /// comes first, so that it is from before that time ([`Said::only_named`]).
    pub fn take<'o>(&self, outputs: impl IntoIterator<Item = &'o Output>) -> Said {
        let mut said = Said::default();
        let paths = self.paths(outputs);
        for path in &paths {
            let _ = first::<()>(path, &mut |at, there| {
                if there.is_file() && there.mode() & 0o222 == 0 {
                    said.1.insert(at.to_owned(), (Stamp::of(there), there.nlink()));
                }
                None
            });
        }
        for path in paths {
            for (device, dir) in devices(&path) {
                said.0.entry(device).or_insert_with(|| self.time(&dir, device));
            }
        }
        said
    }

    /// The time of the file system of this directory, from a file without a name there, or from one of the store where that
    /// is on the same file system.
    fn time(&self, dir: &Path, device: u64) -> Result<Time, String> {
        let is_the_stores = || fs::metadata(&self.store).is_ok_and(|there| there.dev() == device);
        judged(
            unnamed(dir)
                .or_else(|error| if is_the_stores() { moment_in(&self.store).map(time_of) } else { Err(error) }),
            dir,
        )
    }
}

/// A time of the file system of this directory, or why it does not serve: there is none, or the clock moves in steps of
/// [`TICK`] or more, which a time whose nanoseconds are a multiple of that shows.
fn judged(time: io::Result<Time>, dir: &Path) -> Result<Time, String> {
    match time {
        Ok((_, nanos)) if nanos % TICK_NANOS == 0 => Err(format!(
            "the clock of the file system of {} moves in steps of {} ms or more",
            dir.display(),
            TICK.as_millis()
        )),
        Ok(time) => Ok(time),
        Err(error) => Err(format!(
            "the file system of {} gives no time to a file without a name, and the store is on another one ({error})",
            dir.display()
        )),
    }
}

/// The time of each file system that holds an output of a unit when its `ran` line came, or why there is none, and the
/// stamp and the links of each file there that nobody may write, from a look right before ([`Clock::take`]).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Said(BTreeMap<u64, Result<Time, String>>, HashMap<PathBuf, (Stamp, u64)>);

/// Says of a file whose time of a change alone moved since the look before the line whether it holds what it held then, by
/// its path, its stamp in that look and its stamp now ([`Said::changed_holding`]).
pub type Holds<'a> = dyn Fn(&Path, &Stamp, &Stamp) -> bool + 'a;

/// What is so of an output that may not be what its unit made.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    /// It changed after its unit had ended.
    Changed,
    /// It is not there any more.
    Gone,
    /// Nobody can read it.
    Unread,
    /// Nobody can tell whether it changed.
    Unsure,
}

impl Kind {
    /// What the record then misses, for the output of this name.
    pub fn gap(self, output: String) -> Gap {
        match self {
            Self::Changed => Gap::OutputChanged { output },
            Self::Gone => Gap::OutputGone { output },
            Self::Unread => Gap::OutputUnread { output },
            Self::Unsure => Gap::OutputUnsure { output },
        }
    }
}

/// Why an output may not be what its unit made.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Doubt {
    /// What is so of the output, said after its name.
    pub why: String,
    /// The same as a kind.
    pub kind: Kind,
    /// The file system whose clock is to blame, where it is, and what is so of it: then nothing there can be kept.
    pub clock: Option<(u64, String)>,
}

impl Said {
    /// Why what is at this path may not be what the unit made: it, or anything below it where it is a directory, has the time
    /// of the line or a later one, or its file system gave no time then, or it is gone. A link counts as the link alone. Any
    /// move of a time of a change after the look before the line is a doubt here ([`Said::changed_holding`]).
    pub fn changed(&self, path: &Path) -> Option<Doubt> {
        self.changed_holding(path, &|_, _, _| false)
    }

    /// [`Said::changed`], where a file whose time of a change alone moved since the look before the line is in no doubt for
    /// that where `holds` says, for its path, its stamp in that look and its stamp now, that it holds what it held then
    /// ([`Said::only_named`]).
    pub fn changed_holding(&self, path: &Path, holds: &Holds<'_>) -> Option<Doubt> {
        let doubt = |why, kind| Some(Doubt { why, kind, clock: None });
        let mut look = |at: &Path, there: &Metadata| {
            let (why, clock) = match self.0.get(&there.dev()) {
                None => (format!("the file system of {} gave no time when the line came", at.display()), None),
                Some(Err(why)) => (why.clone(), Some((there.dev(), why.clone()))),
                Some(Ok(time)) => match changed(there).cmp(time) {
                    Ordering::Less => return None,
                    _ if self.only_named(at, there, *time, holds) => return None,
                    Ordering::Equal => return doubt(UNWAITED.to_owned(), Kind::Unsure),
                    Ordering::Greater => {
                        let why = "changed after the line that says that its unit ended".to_owned();
                        return doubt(why, Kind::Changed);
                    }
                },
            };
            Some(Doubt { why: format!("cannot be told from a later change: {why}"), kind: Kind::Unsure, clock })
        };
        match first(path, &mut look) {
            Ok(doubt) => doubt,
            Err(error) if error.kind() == io::ErrorKind::NotFound => doubt("is gone".to_owned(), Kind::Gone),
            Err(error) => doubt(format!("cannot be read ({error})"), Kind::Unread),
        }
    }

    /// Whether what has this look at this path has not changed since the line came: its file system gave a time then, and
    /// its time of a change is earlier, or nothing but that time moved since the look before and `holds` says that it holds
    /// what it held then ([`Said::only_named`]).
    pub fn is_kept(&self, at: &Path, there: &Metadata, holds: &Holds<'_>) -> bool {
        matches!(self.0.get(&there.dev()), Some(Ok(time)) if changed(there) < *time || self.only_named(at, there, *time, holds))
    }

    /// Whether the look before the line found the file at this path written before it, only its time of a change moved since,
    /// and `holds` says that it holds what it held then: the store moved it with a name of its own, or a read finds the bytes
    /// that the store kept of it. Any other name, made or removed elsewhere, moves that time as an edit does that puts the
    /// times back. A write after the line gives it a later time of its last write than the look found.
    fn only_named(&self, at: &Path, there: &Metadata, line: Time, holds: &Holds<'_>) -> bool {
        self.1.get(at).is_some_and(|(was, links)| {
            let now = Stamp::of(there);
            was.modified < line && was.may_hold(&now, (*links).max(there.nlink())) && holds(at, was, &now)
        })
    }

    /// The latest of these times, where nothing of the unit at these paths can have it: then a look from that time on needs
    /// no wait to come after the unit's writes. The paths are those of the unit's outputs, of which [`Said::changed`] found
    /// none in doubt. What it may have written after them is the directory that holds each, as where it took a file away
    /// there, and a unit that lists that directory reads it.
    ///
    /// `None` where that is not known: there is no path, a file system gave no time or has a coarse clock, or a directory
    /// changed as late as that.
    pub fn after(&self, paths: &[PathBuf]) -> Option<SystemTime> {
        let is_older = |path: &PathBuf| {
            let above = fs::metadata(path.parent()?).ok()?;
            (changed(&above) < *self.0.get(&above.dev())?.as_ref().ok()?).then_some(())
        };
        paths.iter().try_for_each(is_older)?;
        let times: Option<Vec<&Time>> = self.0.values().map(|time| time.as_ref().ok()).collect();
        let (seconds, nanos) = times?.into_iter().max()?;
        Some(SystemTime::UNIX_EPOCH + Duration::new(u64::try_from(*seconds).ok()?, u32::try_from(*nanos).ok()?))
    }
}

/// Waits until the clock of each file system that holds what is at one of these paths, or below it, moved after the last
/// change there. A plug-in does this before it says that a unit ended, so that what has the time of that line is no write of
/// the unit ([`UNWAITED`]). Where no file without a name can be made, it waits [`TICK`]. A link is waited for as the link.
pub fn settle(paths: &[PathBuf]) {
    let mut latest: BTreeMap<u64, (Time, PathBuf)> = BTreeMap::new();
    for path in paths {
        let _ = first::<()>(path, &mut |at, there| {
            let dir = if there.is_dir() { at } else { at.parent().unwrap_or(at) };
            let one = latest.entry(there.dev()).or_insert_with(|| (changed(there), dir.to_owned()));
            one.0 = one.0.max(changed(there));
            None
        });
    }
    for (time, dir) in latest.values() {
        // A clock with steps of seconds still moves in this time.
        let until = Instant::now() + 300 * TICK;
        loop {
            match unnamed(dir) {
                Ok(now) if now > *time => break,
                Ok(_) if Instant::now() < until => std::thread::sleep(TICK / 20),
                _ => {
                    std::thread::sleep(TICK);
                    break;
                }
            }
        }
    }
}

/// The file system of what is at this path, with a directory there. Of a link that is the link's.
fn devices(path: &Path) -> Vec<(u64, PathBuf)> {
    let dir =
        |path: &Path, there: &Metadata| if there.is_dir() { path } else { path.parent().unwrap_or(path) }.to_owned();
    // Links on the way lead to what is there itself: the same file on the same file system. A link at the end is the link.
    fs::symlink_metadata(path).map(|there| vec![(there.dev(), dir(path, &there))]).unwrap_or_default()
}

/// The first answer of `look` for what is at this path, and then for each entry below it where it is a directory. A link
/// is looked at itself, and not where it leads: an output that is a link is kept as the link.
///
/// Each file is looked at once. A second look right after the first would see a write only where it came in between, and
/// none that comes later. Who asks whether an output changed has taken its content before ([`Said::changed`]), so one look
/// sees each write that this content can hold; and who waits for the clock has done its writes ([`settle`]).
fn first<T>(path: &Path, look: &mut dyn FnMut(&Path, &Metadata) -> Option<T>) -> io::Result<Option<T>> {
    let there = fs::symlink_metadata(path)?;
    if let Some(why) = look(path, &there) {
        return Ok(Some(why));
    }
    if there.is_dir() {
        for entry in fs::read_dir(path)? {
            if let Some(why) = first(&entry?.path(), look)? {
                return Ok(Some(why));
            }
        }
    }
    Ok(None)
}

/// The time that the file system of this directory gives now to a new file without a name, which nobody sees.
#[cfg(target_os = "linux")]
fn unnamed(dir: &Path) -> io::Result<Time> {
    use std::os::unix::fs::OpenOptionsExt;
    let file = fs::OpenOptions::new().write(true).mode(0o600).custom_flags(libc::O_TMPFILE).open(dir)?;
    Ok(changed(&file.metadata()?))
}

#[cfg(not(target_os = "linux"))]
fn unnamed(_: &Path) -> io::Result<Time> {
    Err(io::ErrorKind::Unsupported.into())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::place::Below;
    use std::io::Write;

    fn scratch(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("incremental-clock-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(dir.join("store")).unwrap();
        dir
    }

    /// The unit writes its output and the plug-in waits for the clock. A change right after the line, in the same tick, has
    /// the time of the line; one later has a later time. Only a waited write has an earlier one.
    #[test]
    fn a_change_right_after_the_line_has_its_time_or_a_later_one() {
        let dir = scratch("tick");
        let clock = Clock::new(dir.join("store"), Places::new(dir.clone()));
        let output = Output::Path(Below::from("out"));
        let mut seen = BTreeMap::new();
        for number in 0..200 {
            fs::write(dir.join("out"), "made").unwrap();
            settle(&[dir.join("out")]);
            let said = clock.take([&output]);
            let waited = said.changed(&dir.join("out"));
            if number % 2 == 1 {
                std::thread::sleep(Duration::from_millis(20)); // a tick can be 10 ms long
            }
            fs::write(dir.join("out"), "edited").unwrap();
            let edited = said.changed(&dir.join("out")).map(|doubt| doubt.why).unwrap_or_default();
            let same = edited == UNWAITED;
            assert!(waited.is_none(), "{waited:?}");
            seen.insert(same, edited);
            if seen.len() == 2 && number >= 40 {
                break;
            }
        }
        fs::remove_dir_all(&dir).unwrap();
        // Both cases came: an edit in the tick of the line, and one in a later tick.
        assert!(seen.contains_key(&true), "no edit came in the tick of the line, in half of 200 tries: {seen:?}");
        assert!(seen.contains_key(&false), "no edit came after the tick of the line, though 100 waited: {seen:?}");
        assert!(seen.values().all(|edited| !edited.is_empty()), "{seen:?}");
    }

    /// A file that nobody may write and that has another name gets one more after the line, by the store as it keeps it or by
    /// another project that shares it: that moves its time of a change alone. It is no change only where what holds says so,
    /// as a read of the same bytes does; else, without the look before the line, and after a write, it is one.
    #[test]
    fn a_name_made_after_the_line_is_no_change_only_where_it_holds_what_it_held() {
        use std::os::unix::fs::PermissionsExt;
        let dir = scratch("named");
        let clock = Clock::new(dir.join("store"), Places::new(dir.clone()));
        let out = dir.join("out");
        fs::write(&out, "made").unwrap();
        fs::set_permissions(&out, fs::Permissions::from_mode(0o444)).unwrap();
        fs::hard_link(&out, dir.join("cache")).unwrap();
        settle(std::slice::from_ref(&out));
        let said = clock.take([&Output::Path(Below::from("out"))]);
        std::thread::sleep(Duration::from_millis(20)); // a tick can be 10 ms long
        fs::hard_link(&out, dir.join("object")).unwrap();
        let same = |at: &Path, _: &Stamp, _: &Stamp| fs::read(at).is_ok_and(|bytes| bytes == b"made");
        let kind = |said: &Said, holds: &Holds<'_>| said.changed_holding(&out, holds).map(|doubt| doubt.kind);
        assert_eq!(kind(&said, &same), None, "a name made after the line, and the same bytes");
        assert!(said.is_kept(&out, &fs::metadata(&out).unwrap(), &same));
        assert_eq!(
            kind(&said, &|_, _, _| false),
            Some(Kind::Changed),
            "the control: the same name, and nothing holds it"
        );
        assert!(!said.is_kept(&out, &fs::metadata(&out).unwrap(), &|_, _, _| false));
        let unlooked = Said(said.0.clone(), HashMap::new());
        assert_eq!(kind(&unlooked, &same), Some(Kind::Changed), "the control: the same name, without the look");
        assert!(!unlooked.is_kept(&out, &fs::metadata(&out).unwrap(), &same));
        std::thread::sleep(Duration::from_millis(20));
        fs::set_permissions(&out, fs::Permissions::from_mode(0o644)).unwrap();
        fs::write(&out, "edited").unwrap();
        fs::set_permissions(&out, fs::Permissions::from_mode(0o444)).unwrap();
        assert_eq!(kind(&said, &|_, _, _| true), Some(Kind::Changed), "a write after the line");
        fs::remove_dir_all(&dir).unwrap();
    }

    /// The plug-in does not wait, and writes the line in the tick of its last write: that is no keep.
    #[test]
    fn a_line_in_the_tick_of_the_last_write_makes_the_output_doubtful() {
        let dir = scratch("unwaited");
        let clock = Clock::new(dir.join("store"), Places::new(dir.clone()));
        let output = Output::Path(Below::from("out"));
        let mut is_seen = false;
        for _ in 0..200 {
            fs::write(dir.join("out"), "made").unwrap();
            let said = clock.take([&output]);
            if let Some(doubt) = said.changed(&dir.join("out")) {
                is_seen = doubt.why == UNWAITED;
                break;
            }
        }
        fs::remove_dir_all(&dir).unwrap();
        assert!(is_seen, "no line came in the tick of the last write, in 200 tries");
    }

    /// An output on another file system than the store is compared with the time of that one, and one on a file system that
    /// gave no time is doubtful.
    #[test]
    fn each_file_system_has_its_own_time() {
        let dir = scratch("devices");
        let other = PathBuf::from("/dev/shm");
        let elsewhere = other.join(format!("incremental-clock-{}", std::process::id()));
        // The test needs another file system than that of the temporary directory.
        assert_ne!(fs::metadata(&other).unwrap().dev(), fs::metadata(&dir).unwrap().dev());
        fs::create_dir_all(elsewhere.join("out")).unwrap();
        fs::write(elsewhere.join("out/made"), "made").unwrap();
        settle(&[elsewhere.join("out")]);
        let clock = Clock::new(dir.join("store"), Places::new(elsewhere.clone()));
        let said = clock.take([&Output::Path(Below::from("out"))]);
        let (waited, devices) = (said.changed(&elsewhere.join("out")), said.0.len());
        let device = fs::metadata(&elsewhere).unwrap().dev();
        let mut without = said.clone();
        without.0.remove(&device);
        let unknown = without.changed(&elsewhere.join("out")).map(|doubt| doubt.why);
        let mut coarse = said.clone();
        coarse.0.insert(device, Err("its clock is coarse".to_owned()));
        let blamed = coarse.changed(&elsewhere.join("out")).and_then(|doubt| doubt.clock);
        fs::remove_dir_all(&elsewhere).unwrap();
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!((waited, devices), (None, 1));
        assert_eq!(blamed, Some((device, "its clock is coarse".to_owned())));
        let at = elsewhere.join("out");
        assert_eq!(
            unknown,
            Some(format!(
                "cannot be told from a later change: the file system of {} gave no time when the line came",
                at.display()
            ))
        );
    }

    /// Each path, whatever links it goes through, has the file system of what is at its end, and a link at its end that of
    /// the link: an output that is a link is kept as the link.
    #[test]
    fn the_file_system_is_that_of_what_is_at_the_end_of_a_path() {
        let dir = scratch("leads");
        let elsewhere = PathBuf::from("/dev/shm").join(format!("incremental-clock-leads-{}", std::process::id()));
        let [here, there] = [dir.as_path(), Path::new("/dev/shm")].map(|dir| fs::metadata(dir).unwrap().dev());
        assert_ne!(here, there);
        fs::create_dir_all(elsewhere.join("deep")).unwrap();
        fs::write(elsewhere.join("deep/file"), "made").unwrap();
        fs::write(dir.join("plain"), "made").unwrap();
        let links =
            [("to_dir", elsewhere.clone()), ("to_link", dir.join("to_dir")), ("to_file", dir.join("to_dir/deep/file"))];
        for (name, to) in links {
            std::os::unix::fs::symlink(to, dir.join(name)).unwrap();
        }
        std::os::unix::fs::symlink("nothing", dir.join("to_nothing")).unwrap();
        let of = |name: &str| devices(&dir.join(name)).into_iter().map(|(device, _)| device).collect::<Vec<_>>();
        let found =
            ["plain", "to_dir/deep", "to_link/deep/file", "to_dir", "to_link", "to_file", "to_nothing", "no"].map(of);
        fs::remove_dir_all(&elsewhere).unwrap();
        fs::remove_dir_all(&dir).unwrap();
        let is = [vec![here], vec![there], vec![there], vec![here], vec![here], vec![here], vec![here], vec![]];
        assert_eq!(found, is);
    }

    /// An output that is a link is the link: what it leads to changes after the line and makes no doubt, and its file
    /// system counts for nothing. A link that leads nowhere is no doubt either.
    #[test]
    fn an_output_that_is_a_link_is_judged_as_the_link() {
        let dir = scratch("link");
        let elsewhere = PathBuf::from("/dev/shm").join(format!("incremental-clock-link-{}", std::process::id()));
        fs::create_dir_all(&elsewhere).unwrap();
        fs::write(elsewhere.join("a"), "one").unwrap();
        std::os::unix::fs::symlink(elsewhere.join("a"), dir.join("out")).unwrap();
        std::os::unix::fs::symlink("nowhere", dir.join("nowhere")).unwrap();
        let outputs = [Output::Path(Below::from("out")), Output::Path(Below::from("nowhere"))];
        settle(&[dir.join("out"), dir.join("nowhere")]);
        let said = Clock::new(dir.join("store"), Places::new(dir.clone())).take(&outputs);
        std::thread::sleep(Duration::from_millis(20)); // a tick can be 10 ms long
        fs::write(elsewhere.join("a"), "two").unwrap();
        let found = (said.changed(&dir.join("out")), said.changed(&dir.join("nowhere")), said.0.len());
        fs::remove_dir_all(&elsewhere).unwrap();
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!(found, (None, None, 1));
    }

    /// The time comes from the file system of the output, and not from the store, which here cannot give one.
    #[test]
    fn the_time_comes_from_the_file_system_of_the_output() {
        let dir = scratch("own");
        fs::write(dir.join("out"), "made").unwrap();
        settle(&[dir.join("out")]);
        let clock = Clock::new(dir.join("no store"), Places::new(dir.clone()));
        let doubt = clock.take([&Output::Path(Below::from("out"))]).changed(&dir.join("out"));
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!(doubt, None);
    }

    /// An entry below an output that is a directory counts: one that changed after the line makes it doubtful.
    #[test]
    fn an_entry_below_a_directory_that_is_an_output_counts() {
        let dir = scratch("below");
        fs::create_dir_all(dir.join("out/deep")).unwrap();
        fs::write(dir.join("out/deep/file"), "made").unwrap();
        settle(&[dir.join("out")]);
        let said = Clock::new(dir.join("store"), Places::new(dir.clone())).take([&Output::Path(Below::from("out"))]);
        let waited = said.changed(&dir.join("out"));
        // The content of the file changes, and the times of the directories above it do not.
        fs::OpenOptions::new().write(true).open(dir.join("out/deep/file")).unwrap().write_all(b"edit").unwrap();
        let edited = said.changed(&dir.join("out"));
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!(waited, None);
        assert!(edited.is_some());
    }

    /// The times of a unit's end say from when on nothing that it made is new: not where there is no path, where the directory of
    /// an output changed as late, or where the clock of a file system does not serve, also of only one of them.
    #[test]
    fn what_a_unit_made_is_older_than_its_end_where_each_time_is_known() {
        let dir = scratch("after");
        let clock = Clock::new(dir.join("store"), Places::new(dir.clone()));
        fs::create_dir(dir.join("out")).unwrap();
        fs::write(dir.join("out/a"), "made").unwrap();
        settle(&[dir.join("out/a"), dir.join("out")]);
        let output = Output::Path(Below::from("out/a"));
        let paths = clock.paths([&output]);
        let said = clock.take([&output]);
        let is_after = said.after(&paths).map(|time| time_of(time) > changed(&fs::metadata(&paths[0]).unwrap()));
        let nowhere = clock.take([]).after(&[]);
        let mut coarse = said.clone();
        let other = said.0.keys().max().unwrap() + 1;
        coarse.0.insert(other, judged(Ok((5, 0)), &dir));
        fs::write(dir.join("out/b"), "late").unwrap();
        fs::remove_file(dir.join("out/b")).unwrap();
        let (coarse, late) = (coarse.after(&paths), said.after(&paths));
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!((is_after, nowhere, coarse, late), (Some(true), None, None, None));
    }

    /// What was read of a young file is kept for no later look. A time in whole seconds says so for as long as its step can last.
    #[test]
    fn a_time_says_whether_the_next_change_can_have_it_too() {
        let at = |nanos: u64| SystemTime::UNIX_EPOCH + Duration::from_secs(100) + Duration::from_nanos(nanos);
        let second = 1_000_000_000;
        assert!(is_young((100, 5), at(5)) && is_young((100, 5), at(10_000_005)), "within the longest tick");
        assert!(!is_young((100, 5), at(60_000_000)), "that tick is over");
        assert!(is_young((100, 0), at(second / 2)) && is_young((100, 0), at(3 * second / 2)), "whole seconds, or two");
        assert!(!is_young((100, 0), at(2 * second + 60_000_000)), "both are over");
        assert!(is_since((100, 0), at(second / 2)), "it can have changed after that half of the second");
        assert!(!is_since((100, 5), at(second / 2)) && !is_since((100, 0), at(2 * second + 1)));
    }

    /// A clock with steps of 10 ms or more gives times whose nanoseconds are a multiple of that, and such a time does not
    /// serve; nor does none.
    #[test]
    fn a_coarse_clock_or_none_gives_no_time() {
        let dir = Path::new("/d");
        assert_eq!(judged(Ok((5, 123_456_789)), dir), Ok((5, 123_456_789)));
        assert!(
            judged(Ok((5, 0)), dir).unwrap_err().contains("the clock of the file system of /d moves in steps of 10 ms")
        );
        assert!(judged(Ok((5, 990_000_000)), dir).unwrap_err().contains("steps of 10 ms"));
        assert!(judged(Err(io::ErrorKind::Unsupported.into()), dir).unwrap_err().contains("gives no time"));
    }
}
