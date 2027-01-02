//! What a person saves at a path in the moment between the engine's last look at it and the call that takes away or replaces what is
//! there. Whatever the engine looked at before, what is saved then has to stay, at its place or under a name that a line says.
//!
//! This program takes the place of the calls that take a name from a file or give it one. So it can do at that moment what a person
//! does, and right after it kill the process or refuse all that the engine still wants to do. Each other call goes on unchanged. A scene
//! whose text was not saved at that moment says UNKNOWN: it shows nothing.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside;
use incremental::away::{self, Expect};
use incremental::clock;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::kit::change_what_the_plug_in_read;
use incremental::message::{Asked, Output, PutAnswer, Question, Ran, Unit};
use incremental::place::Below;
use incremental::plugin::Program;
use incremental::start::{PLUG_IN, Watch, recorder};
use incremental::store::{Maker, Store, tell_beside};
use incremental::world::{self, World};
use std::cell::Cell;
use std::ffi::{CStr, OsStr, c_char, c_int, c_long, c_uint};
use std::fmt::Write as _;
use std::fs::{self, FileTimes, Permissions};
use std::io::Write as _;
use std::os::unix::ffi::OsStrExt as _;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::os::unix::process::ExitStatusExt as _;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::time::{Duration, SystemTime};

/// What each unit makes. All texts have the same length, so that no size tells them apart.
const MADE: &str = "the same";
/// What is at the place of an output as the engine decides to put it back. That may go.
const EARLIER: &str = "between!";
/// What a person saves at the moment.
const MINE: &str = "my words";
/// What a person saves after that.
const LATER: &str = "my later";
/// How the name of each file begins that the engine makes for itself beside another one.
const OWN: &str = ".incremental-";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Save {
    /// Into the file that is there.
    InPlace,
    /// Into a file beside it, which then gets its name, as most editors do.
    ByRename,
    /// Into a new file in the directory.
    NewFile,
    /// As many bytes into the file that is there, whose last write then gets its old time, as a tool that copies the times does.
    KeepsTimes,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Moment {
    /// As the plug-in is asked about the output: after the look with which the engine decided, and before all that it does.
    Asks,
    /// Right before the first call that takes away what is at the place, or puts something else there.
    Takes,
    /// As the engine begins to make a directory beside the place, which it will put there.
    Builds,
    /// Right after the first such call.
    Took,
}

/// What becomes of the engine right after that call.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Then {
    GoesOn,
    IsKilled,
    /// The system refuses each later call that takes a name from something in the project or gives it one.
    IsRefused,
}

/// What this program waits for, and what came of it.
struct Plan {
    root: PathBuf,
    /// What the engine takes away or replaces.
    area: PathBuf,
    /// The file there that the person saves.
    file: PathBuf,
    save: Save,
    text: &'static str,
    moment: Moment,
    /// What the file holds that comes to the place in the call that is waited for, where another call does the same before.
    comes: Option<&'static str>,
    then: Then,
    /// How the person saves once more at the place, right before the first text comes back there.
    again: Option<Save>,
    is_saved: bool,
    is_saved_again: bool,
    is_taken: bool,
    refused: usize,
    calls: Vec<String>,
}

static PLAN: Mutex<Option<Plan>> = Mutex::new(None);
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The scenes share [`PLAN`] and [`TOLD`].
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

thread_local! {
    /// Whether this thread is in a hook already: what a person does here is no call of the engine.
    static INSIDE: Cell<bool> = const { Cell::new(false) };
}

fn lock<T>(of: &'static Mutex<T>) -> MutexGuard<'static, T> {
    of.lock().unwrap_or_else(PoisonError::into_inner)
}

/// A path as the kernel has it, but for a link at its end.
fn real(path: &Path) -> PathBuf {
    match (path.parent().and_then(|dir| dir.canonicalize().ok()), path.file_name()) {
        (Some(dir), Some(name)) => dir.join(name),
        _ => path.to_owned(),
    }
}

/// The path that a call names.
fn named(dir: c_int, path: *const c_char) -> PathBuf {
    // SAFETY: as each call that comes here, it is a string that ends with a zero.
    let path = Path::new(OsStr::from_bytes(unsafe { CStr::from_ptr(path) }.to_bytes()));
    if path.is_absolute() || dir == libc::AT_FDCWD {
        return real(path);
    }
    fs::read_link(format!("/proc/self/fd/{dir}")).unwrap_or_default().join(path)
}

/// Saves the text, and says whether it is there.
fn save(how: Save, area: &Path, file: &Path, text: &str) -> bool {
    let (at, done) = match how {
        Save::InPlace => {
            let open = fs::OpenOptions::new().write(true).create(true).truncate(true).open(file);
            (file.to_owned(), open.and_then(|mut file| file.write_all(text.as_bytes())))
        }
        Save::ByRename => {
            let beside = file.with_file_name("save.tmp");
            (file.to_owned(), fs::write(&beside, text).and_then(|()| fs::rename(&beside, file)))
        }
        Save::KeepsTimes => (file.to_owned(), writes_and_sets_back(file, text)),
        Save::NewFile => (area.join("new"), fs::write(area.join("new"), text)),
    };
    done.is_ok() && fs::read_to_string(at).is_ok_and(|now| now == text)
}

fn writes_and_sets_back(file: &Path, text: &str) -> std::io::Result<()> {
    let before = fs::metadata(file)?;
    let mut open = fs::OpenOptions::new().write(true).open(file)?;
    open.write_all(text.as_bytes())?;
    open.set_times(FileTimes::new().set_modified(before.modified()?))?;
    let after = fs::metadata(file)?;
    let is_as_before = (after.len(), after.modified()?) == (before.len(), before.modified()?);
    is_as_before.then_some(()).ok_or_else(|| std::io::Error::other("its size or its time is another one"))
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Call {
    /// It takes the name `from`, and puts what had it to `to`, over what is there.
    Moves,
    /// The same, where nothing is at `to`.
    MovesToFree,
    Swaps,
    /// It gives what is at `from` the name `to` too.
    Links,
    Removes,
    Makes,
}

/// Each call that comes here. There is no panic in it, since a call can not unwind.
fn around(name: &str, call: Call, from: &Path, to: Option<&Path>, really: &dyn Fn() -> c_long) -> c_int {
    let answer = |found: c_long| c_int::try_from(found).unwrap_or(-1);
    if INSIDE.with(|inside| inside.replace(true)) {
        return answer(really());
    }
    let mut plan = lock(&PLAN);
    let found = match plan.as_mut() {
        Some(plan) => plan.around(name, call, from, to, really),
        None => really(),
    };
    drop(plan);
    INSIDE.with(|inside| inside.set(false));
    answer(found)
}

impl Plan {
    /// The plug-in is asked.
    fn asks(&mut self) {
        if self.moment == Moment::Asks && !self.is_saved {
            INSIDE.with(|inside| inside.set(true));
            self.is_saved = save(self.save, &self.area, &self.file, self.text);
            INSIDE.with(|inside| inside.set(false));
            self.calls.push(if self.is_saved { "SAVED" } else { "NOT SAVED" }.to_owned() + " as the plug-in was asked");
        }
    }

    fn around(
        &mut self,
        name: &str,
        call: Call,
        from: &Path,
        to: Option<&Path>,
        really: &dyn Fn() -> c_long,
    ) -> c_long {
        let shown = |path: &Path| path.strip_prefix(&self.root).ok().map(|path| path.display().to_string());
        let shown = [Some(from), to].into_iter().flatten().filter_map(shown).collect::<Vec<_>>().join(" -> ");
        let is_here = !shown.is_empty();
        let is_at = |path: Option<&Path>| path.is_some_and(|path| path == self.area);
        let replaces = matches!(call, Call::Moves | Call::Swaps) && is_at(to) && self.area.symlink_metadata().is_ok();
        // Of a directory the call that takes the file which the person saves, or a directory above it: each other file in it may go.
        let saved = if self.save == Save::NewFile { self.area.join("new") } else { self.file.clone() };
        let takes = replaces
            || matches!(call, Call::Moves | Call::MovesToFree | Call::Removes | Call::Swaps)
                && from.starts_with(&self.area)
                && saved.starts_with(from);
        let other = if is_at(to) { Some(from) } else { to };
        let comes = |text: &str| other.and_then(|at| fs::read_to_string(at).ok()).is_some_and(|now| now == text);
        let is_it = takes && self.comes.is_none_or(comes);
        let is_own = |path: &Path| path.file_name().is_some_and(|name| name.to_string_lossy().contains(OWN));
        let builds = call == Call::Makes && from.parent() == self.area.parent() && is_own(from);
        let mut did = Vec::new();
        let is_the_moment = self.moment == Moment::Takes && is_it || self.moment == Moment::Builds && builds;
        if !self.is_saved && is_the_moment {
            self.is_saved = save(self.save, &self.area, &self.file, self.text);
            did.push(if self.is_saved { "SAVED before" } else { "NOT SAVED before" });
        } else if self.is_taken
            && !self.is_saved_again
            && let Some(again) = self.again
            && (is_at(to) || is_at(Some(from)) && call == Call::Swaps)
        {
            self.is_saved_again = save(again, &self.area, &self.area, LATER);
            did.push(if self.is_saved_again { "SAVED AGAIN before" } else { "NOT SAVED AGAIN before" });
        }
        if self.is_taken && self.then == Then::IsRefused && is_here && call != Call::Makes {
            self.refused += 1;
            self.calls.push(format!("REFUSED {name} {shown}"));
            // SAFETY: the number of the last error of this thread.
            unsafe { *libc::__errno_location() = libc::EIO };
            return -1;
        }
        let found = really();
        // SAFETY: as above.
        let error = unsafe { *libc::__errno_location() };
        // The system refuses to remove a directory in which something is, and that ends it too.
        let is_done = found == 0 || error == libc::ENOTEMPTY;
        if is_it && is_done && !self.is_taken && (self.is_saved || self.moment == Moment::Took) {
            self.is_taken = true;
            if self.then == Then::IsKilled {
                // SAFETY: it ends this process.
                unsafe { libc::kill(libc::getpid(), libc::SIGKILL) };
            }
            if self.moment == Moment::Took {
                self.is_saved = save(self.save, &self.area, &self.file, self.text);
                did.push(if self.is_saved { "SAVED after" } else { "NOT SAVED after" });
            }
        }
        if is_here {
            let end = if found == 0 { String::new() } else { format!(" (error {error})") };
            self.calls
                .push(format!("{}{name} {shown}{end}", did.iter().map(|did| format!("{did} ")).collect::<String>()));
        }
        // SAFETY: as above, as the real call left it.
        unsafe { *libc::__errno_location() = error };
        found
    }
}

/// # Safety
///
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    // SAFETY: the arguments of `rename`, as given.
    unsafe { renameat2(libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) }
}

/// # Safety
///
/// As `renameat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn renameat(from_dir: c_int, from: *const c_char, to_dir: c_int, to: *const c_char) -> c_int {
    // SAFETY: the arguments of `renameat`, as given.
    unsafe { renameat2(from_dir, from, to_dir, to, 0) }
}

/// # Safety
///
/// As `renameat2`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn renameat2(
    from_dir: c_int,
    from: *const c_char,
    to_dir: c_int,
    to: *const c_char,
    flags: c_uint,
) -> c_int {
    let call = match flags {
        libc::RENAME_EXCHANGE => Call::Swaps,
        libc::RENAME_NOREPLACE => Call::MovesToFree,
        _ => Call::Moves,
    };
    let name = ["rename", "rename to a free name", "swap"][flags.min(2) as usize];
    // SAFETY: the arguments of `renameat2`, as given.
    let really = || unsafe { libc::syscall(libc::SYS_renameat2, from_dir, from, to_dir, to, flags) };
    around(name, call, &named(from_dir, from), Some(&named(to_dir, to)), &really)
}

/// # Safety
///
/// As `link`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn link(from: *const c_char, to: *const c_char) -> c_int {
    // SAFETY: the arguments of `link`, as given.
    unsafe { linkat(libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) }
}

/// # Safety
///
/// As `linkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn linkat(
    from_dir: c_int,
    from: *const c_char,
    to_dir: c_int,
    to: *const c_char,
    flags: c_int,
) -> c_int {
    // SAFETY: the arguments of `linkat`, as given.
    let really = || unsafe { libc::syscall(libc::SYS_linkat, from_dir, from, to_dir, to, flags) };
    around("link", Call::Links, &named(from_dir, from), Some(&named(to_dir, to)), &really)
}

/// # Safety
///
/// As `unlink`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    // SAFETY: the argument of `unlink`, as given.
    unsafe { unlinkat(libc::AT_FDCWD, path, 0) }
}

/// # Safety
///
/// As `rmdir`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rmdir(path: *const c_char) -> c_int {
    // SAFETY: the argument of `rmdir`, as given.
    unsafe { unlinkat(libc::AT_FDCWD, path, libc::AT_REMOVEDIR) }
}

/// # Safety
///
/// As `unlinkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlinkat(dir: c_int, path: *const c_char, flags: c_int) -> c_int {
    // SAFETY: the arguments of `unlinkat`, as given.
    let really = || unsafe { libc::syscall(libc::SYS_unlinkat, dir, path, flags) };
    around("remove", Call::Removes, &named(dir, path), None, &really)
}

/// # Safety
///
/// As `mkdir`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn mkdir(path: *const c_char, mode: libc::mode_t) -> c_int {
    // SAFETY: the arguments of `mkdir`, as given.
    let really = || unsafe { libc::syscall(libc::SYS_mkdirat, libc::AT_FDCWD, path, mode) };
    around("make", Call::Makes, &named(libc::AT_FDCWD, path), None, &really)
}

/// A unit says in `says/<unit>` what it makes, more than one thing separated by `, `: `path` is a file, `path/` a directory with files
/// in it, and `path -> to` a link. A unit whose word is `lists <dir>` makes a text of the names in that directory.
fn makes(scratch: &Scratch, name: &str) -> Ran {
    let says = scratch.read(&format!("says/{name}"));
    let mut asked = vec![Asked::Alone(file(&format!("says/{name}")))];
    let mut outputs = Vec::new();
    for one in says.split(", ") {
        if let Some(dir) = one.strip_prefix("lists ") {
            asked.push(Asked::Alone(Question::Dir(dir.to_owned())));
            outputs.push(Output::Text(names(&scratch.path(dir)).join(" ")));
            continue;
        }
        let path = if let Some((path, to)) = one.split_once(" -> ") {
            let _ = fs::remove_file(scratch.path(path));
            fs::create_dir_all(scratch.path(path).parent().unwrap()).unwrap();
            symlink(to, scratch.path(path)).unwrap();
            path
        } else if let Some(dir) = one.strip_suffix('/') {
            ["a", "b", "deep/c"].iter().for_each(|file| scratch.write(&format!("{dir}/{file}"), MADE));
            dir
        } else {
            scratch.write(one, MADE);
            one
        };
        outputs.push(Output::Path(Below { place: String::new(), path: path.to_owned() }));
    }
    let mut ran = done(name, asked);
    ran.outputs = outputs.into_iter().enumerate().map(|(at, output)| (format!("output {at}"), output)).collect();
    ran
}

fn words(end: &End) -> String {
    match end {
        End::Kept(_) => "kept".to_owned(),
        End::Restored(_) => "restored".to_owned(),
        End::Ran(..) => "ran".to_owned(),
        other => format!("ended otherwise ({other:?})"),
    }
}

fn hears() {
    aside::tell_by(|line| lock(&TOLD).push(line.to_owned()));
}

/// One run of units that say this. What results of the units `gone` left goes first. `puts` is the word of a plug-in that has an output
/// put back whatever stands at its place.
fn settle(scratch: &Scratch, says: &[(&str, &str)], gone: &[&str], puts: bool) -> Result<String, String> {
    hears();
    says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
    let units: Vec<Unit> = says.iter().map(|(name, _)| unit(name)).collect();
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| makes(scratch, name));
    plugin.root = Some(scratch.path(""));
    if puts || lock(&PLAN).as_ref().is_some_and(|plan| plan.moment == Moment::Asks) {
        plugin.before_put = Some(Box::new(|_, puts| {
            lock(&PLAN).as_mut().into_iter().for_each(Plan::asks);
            puts.iter().map(|_| PutAnswer::Put).collect()
        }));
    }
    let store = Store::open_to_run(&scratch.store_dir()).map_err(|error| error.to_string())?;
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let world = World::new(scratch.path(""));
    let mut engine = Engine::new(world, store, Some(&mut plugin), maker).map_err(|error| error.to_string())?;
    engine.clear_gone(&gone.iter().map(|unit| (*unit).to_owned()).collect()).map_err(|error| error.to_string())?;
    let ends = drive(&mut engine, &[], 1).map_err(|error| error.to_string())?;
    Ok(ends.iter().map(|(unit, end)| format!("{unit} {}", words(end))).collect::<Vec<_>>().join(", "))
}

/// The same, in the preparation of a scene.
fn made(scratch: &Scratch, says: &[(&str, &str)]) {
    let ends = settle(scratch, says, &[], false).unwrap();
    assert!(ends.split(", ").all(|end| end.ends_with(" ran")), "UNKNOWN: {ends}");
}

/// The check that changes files which only the plug-in itself read. The plug-in reads `plan.txt` for itself.
fn check_beside(scratch: &Scratch) -> Result<String, String> {
    hears();
    assert!(std::env::var_os("HAND_OUT").is_some(), "UNKNOWN: the plug-in reads no file for itself");
    let mut open = || Ok((World::new(scratch.path("")), Store::open_to_run(&scratch.store_dir())?));
    let mut start = |world: &World, store: &mut Store| {
        let watch = Watch {
            given: vec!["HAND_OUT".to_owned()],
            accepted: vec![PLUG_IN.to_owned()],
            stamps: store.stamps()?,
            ..Watch::default()
        };
        let command = [program_at(env!("CARGO_BIN_EXE_marked-plugin")), "one=read:a.txt", "told=told:"].map(Into::into);
        Program::start_with(recorder(watch)?, command.to_vec(), world.place(""))
    };
    let report = change_what_the_plug_in_read(&mut open, &mut start, &Maker::default(), 10, 2);
    let report = report.map_err(|error| error.to_string())?;
    Ok(format!("changed {:?}", report.files))
}

/// Puts back what a check changed that was killed, and says what the program says of each file that somebody edited since.
fn put_back(scratch: &Scratch) -> Result<String, String> {
    hears();
    let edited = scratch.store().put_back(&scratch.path("")).map_err(|error| error.to_string())?;
    let said = |(path, was): &(PathBuf, PathBuf)| format!("{} is left, {}", path.display(), was.display());
    lock(&TOLD).extend(edited.iter().map(said));
    Ok(format!("{} edited", edited.len()))
}

/// Long enough ago that no test writes a file with this time.
fn long_ago() -> SystemTime {
    SystemTime::UNIX_EPOCH + Duration::from_secs(1_000_000_000)
}

fn plan_txt(scratch: &Scratch, text: &str) {
    scratch.write("a.txt", "one");
    scratch.write("plan.txt", text);
    let plan = fs::File::options().write(true).open(scratch.path("plan.txt")).unwrap();
    plan.set_times(FileTimes::new().set_modified(long_ago())).unwrap();
}

/// A place in the engine where something in the project is taken away or replaced.
struct Place {
    name: &'static str,
    area: &'static str,
    file: &'static str,
    saves: &'static [Save],
    /// Whether an output comes there. What was there as the engine decided may go, and what is saved later lies beside it.
    is_output: bool,
    comes: Option<&'static str>,
    prepare: fn(&Scratch),
    run: fn(&Scratch) -> Result<String, String>,
    /// The run after it.
    next: fn(&Scratch) -> Result<String, String>,
}

const FILE: &[Save] = &[Save::InPlace, Save::ByRename];
const WHOLE: &[Save] = &[Save::InPlace, Save::ByRename, Save::NewFile];

/// What another result of a unit left.
const LEFT_FILE: Place = Place {
    name: "a file that another result left",
    area: "left/q",
    file: "left/q",
    saves: FILE,
    is_output: false,
    comes: None,
    prepare: |scratch| {
        made(scratch, &[("u", "out/p")]);
        made(scratch, &[("u", "left/q")]);
        fs::remove_file(scratch.path("out/p")).unwrap();
    },
    run: |scratch| settle(scratch, &[("u", "out/p")], &[], false),
    next: |scratch| settle(scratch, &[("u", "out/p")], &[], false),
};

const LEFT_WHOLE: Place = Place {
    name: "a directory that another result left",
    area: "left/d",
    file: "left/d/b",
    saves: WHOLE,
    prepare: |scratch| {
        made(scratch, &[("u", "out/p")]);
        made(scratch, &[("u", "left/d/")]);
        fs::remove_file(scratch.path("out/p")).unwrap();
    },
    ..LEFT_FILE
};

const GONE_FILE: Place = Place {
    name: "a file of a unit that is gone",
    area: "left/v",
    file: "left/v",
    prepare: |scratch| made(scratch, &[("u", "out/p"), ("v", "left/v")]),
    run: |scratch| settle(scratch, &[("u", "out/p")], &["v"], false),
    next: |scratch| settle(scratch, &[("u", "out/p")], &["v"], false),
    ..LEFT_FILE
};

const GONE_WHOLE: Place = Place {
    name: "a directory of a unit that is gone",
    area: "left/v",
    file: "left/v/b",
    saves: WHOLE,
    prepare: |scratch| made(scratch, &[("u", "out/p"), ("v", "left/v/")]),
    ..GONE_FILE
};

const FILE_OVER_FILE: Place = Place {
    name: "a file over a file",
    area: "out/p",
    file: "out/p",
    is_output: true,
    prepare: |scratch| {
        made(scratch, &[("u", "out/p")]);
        scratch.write("out/p", EARLIER);
    },
    ..LEFT_FILE
};

const LINK_OVER_FILE: Place = Place {
    name: "a link over a file",
    area: "out/l",
    file: "out/l",
    prepare: |scratch| {
        // An output that leads nowhere is none.
        scratch.write("out/far", "far away");
        made(scratch, &[("u", "out/l -> far")]);
        fs::remove_file(scratch.path("out/l")).unwrap();
        scratch.write("out/l", EARLIER);
    },
    run: |scratch| settle(scratch, &[("u", "out/l -> far")], &[], false),
    next: |scratch| settle(scratch, &[("u", "out/l -> far")], &[], false),
    ..FILE_OVER_FILE
};

const FILE_OVER_WHOLE: Place = Place {
    name: "a file over a directory that the unit had there",
    area: "out/p",
    file: "out/p/b",
    saves: WHOLE,
    prepare: |scratch| {
        made(scratch, &[("u", "out/p")]);
        fs::remove_file(scratch.path("out/p")).unwrap();
        made(scratch, &[("u", "out/p/")]);
    },
    ..FILE_OVER_FILE
};

const WHOLE_OVER_WHOLE: Place = Place {
    name: "a directory over a directory",
    area: "out/d",
    file: "out/d/b",
    saves: WHOLE,
    prepare: |scratch| {
        made(scratch, &[("u", "out/d/")]);
        scratch.write("out/d/b", EARLIER);
    },
    run: |scratch| settle(scratch, &[("u", "out/d/")], &[], false),
    next: |scratch| settle(scratch, &[("u", "out/d/")], &[], false),
    ..FILE_OVER_FILE
};

const WHOLE_OVER_FILE: Place = Place {
    name: "a directory over a file",
    file: "out/d",
    saves: FILE,
    prepare: |scratch| {
        made(scratch, &[("u", "out/d/")]);
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        scratch.write("out/d", EARLIER);
    },
    ..WHOLE_OVER_WHOLE
};

const WHOLE_OVER_LINK: Place = Place {
    name: "a directory over a link",
    file: "out/d",
    // Into the file that is there would be into another one, to which the link leads.
    saves: &[Save::ByRename],
    prepare: |scratch| {
        made(scratch, &[("u", "out/d/")]);
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        symlink("far", scratch.path("out/d")).unwrap();
    },
    run: |scratch| settle(scratch, &[("u", "out/d/")], &[], true),
    next: |scratch| settle(scratch, &[("u", "out/d/")], &[], true),
    ..WHOLE_OVER_WHOLE
};

const CHECK_CHANGES: Place = Place {
    name: "a file that a check changes",
    area: "plan.txt",
    file: "plan.txt",
    saves: FILE,
    is_output: false,
    comes: Some("level 2"),
    prepare: |scratch| plan_txt(scratch, "level 1"),
    run: check_beside,
    next: put_back,
};

const CHECK_PUTS_BACK: Place =
    Place { name: "a file that a check puts back at its end", comes: Some("level 1"), ..CHECK_CHANGES };

const KILLED_CHECK: Place = Place {
    name: "a file that a killed check had changed",
    prepare: |scratch| {
        plan_txt(scratch, "level 2");
        scratch.store().keep_original(&scratch.path("plan.txt"), b"level 1", b"level 2").unwrap();
    },
    run: put_back,
    ..CHECK_PUTS_BACK
};

const LEFT: [&Place; 4] = [&LEFT_FILE, &LEFT_WHOLE, &GONE_FILE, &GONE_WHOLE];
const OUTPUTS: [&Place; 6] =
    [&FILE_OVER_FILE, &LINK_OVER_FILE, &FILE_OVER_WHOLE, &WHOLE_OVER_WHOLE, &WHOLE_OVER_FILE, &WHOLE_OVER_LINK];
const CHECKS: [&Place; 3] = [&CHECK_CHANGES, &CHECK_PUTS_BACK, &KILLED_CHECK];

fn all() -> impl Iterator<Item = &'static Place> {
    LEFT.into_iter().chain(OUTPUTS).chain(CHECKS)
}

/// Each file and link below a directory, with what it holds or where it leads. A link is not followed.
fn each(dir: &Path, all: &mut Vec<(PathBuf, String)>) {
    for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
        let at = entry.path();
        let kind = entry.file_type().unwrap();
        if kind.is_dir() {
            each(&at, all);
        } else if kind.is_symlink() {
            all.push((at.clone(), fs::read_link(&at).unwrap().display().to_string()));
        } else {
            all.push((at.clone(), fs::read_to_string(&at).unwrap_or_default()));
        }
    }
}

/// What is wrong once the engine is done: where the texts are that a person saved, and which lines say it.
fn faults(scratch: &Scratch, place: &Place, texts: &[&str]) -> Vec<String> {
    let (root, told) = (scratch.path(""), lock(&TOLD).clone());
    let (mut there, mut faults) = (Vec::new(), Vec::new());
    each(&root, &mut there);
    let shown = |at: &Path| at.strip_prefix(&root).unwrap_or(at).display().to_string();
    for text in texts {
        let at: Vec<&PathBuf> = there.iter().filter(|(_, has)| has == text).map(|(at, _)| at).collect();
        if at.is_empty() {
            faults.push(format!("LOST: {text:?} is nowhere"));
        }
        for at in at {
            let shown = shown(at);
            if shown == place.file || shown == place.area || shown == format!("{}/new", place.area) {
                continue;
            }
            // The file, or a directory above it that is not one of before.
            let above = at.ancestors().map(shown_name).take_while(|name| *name != "project");
            let is_said = |line: &&String| {
                above.clone().any(|name| !["left", "out", "b", "new", "deep"].contains(&&*name) && line.contains(&name))
            };
            let line = told.iter().find(is_said);
            match line {
                None => faults.push(format!("SILENT: {text:?} lies at {shown}, and no line says it")),
                // A name of the engine's own has nothing of the output's.
                Some(line)
                    if place.is_output
                        && line.matches(place.area).count() < if shown.contains(OWN) { 1 } else { 2 } =>
                {
                    faults.push(format!("HALF A LINE: it does not name {} and {shown}: {line}", place.area));
                }
                Some(_) => {}
            }
            if shown.contains(OWN) {
                faults.push(format!("NO LASTING NAME: {text:?} lies at {shown}, which the engine makes for itself"));
            }
        }
    }
    // Under a name of the engine nothing stays but what a person wrote, which has its own fault above.
    let is_half = |(at, has): &&(PathBuf, String)| shown(at).contains(OWN) && !texts.contains(&has.as_str());
    let halves: Vec<String> = there.iter().filter(is_half).map(|(at, _)| shown(at)).collect();
    if !halves.is_empty() && !told.iter().any(|line| line.contains(OWN)) {
        faults.push(format!("A HALF STAYS: {halves:?}"));
    }
    if CHECKS.iter().any(|check| check.area == place.area) {
        let at = scratch.path(place.file);
        let is_theirs = fs::read_to_string(&at).is_ok_and(|now| texts.contains(&now.as_str()));
        if is_theirs && fs::metadata(&at).unwrap().modified().unwrap() == long_ago() {
            faults.push("AN OLD TIME: what the person saved has the time of the file before it".to_owned());
        }
    }
    faults
}

fn shown_name(at: &Path) -> String {
    at.file_name().unwrap_or_default().to_string_lossy().into_owned()
}

/// What a scene does beside its place and how the person saves.
#[derive(Clone, Copy)]
struct How {
    moment: Moment,
    then: Then,
    again: Option<Save>,
    text: &'static str,
}

const PLAIN: How = How { moment: Moment::Takes, then: Then::GoesOn, again: None, text: MINE };

/// The files are older than the run, as they nearly always are: so the engine knows each by its stamp.
fn waits_for(scratch: &Scratch, place: &Place, save: Save, how: How) {
    clock::settle(&[scratch.path("")]);
    lock(&TOLD).clear();
    *lock(&PLAN) = Some(Plan {
        root: real(&scratch.path("")).canonicalize().unwrap(),
        area: real(&scratch.path(place.area)),
        file: real(&scratch.path(place.file)),
        save,
        text: how.text,
        moment: how.moment,
        comes: place.comes,
        then: how.then,
        again: how.again,
        is_saved: false,
        is_saved_again: false,
        is_taken: false,
        refused: 0,
        calls: Vec::new(),
    });
}

/// Runs what is prepared, with this person beside it, and says what is wrong after it.
fn meets(scratch: &Scratch, place: &Place, save: Save, how: How, before: &[&str]) -> Vec<String> {
    waits_for(scratch, place, save, how);
    let ended = (place.run)(scratch);
    let plan = lock(&PLAN).take().unwrap();
    let mut texts = before.to_vec();
    texts.push(how.text);
    texts.extend(plan.is_saved_again.then_some(LATER));
    let mut found = Vec::new();
    if !plan.is_saved || !plan.is_taken {
        found.push("UNKNOWN: the text was not saved at that moment, or nothing was taken after it".to_owned());
    }
    if how.then == Then::IsRefused && plan.refused == 0 && plan.is_taken {
        found.push("UNKNOWN: nothing was refused".to_owned());
    }
    found.extend(faults(scratch, place, &texts));
    match &ended {
        Ok(ends) if place.is_output && how.then == Then::GoesOn && ends != "u restored" => {
            found.push(format!("NOT RESTORED: {ends}"));
        }
        Err(error) if how.then != Then::IsRefused => found.push(format!("THE RUN ENDED: {error}")),
        _ => {}
    }
    // Something came to the place before the first text came back, so that one can only lie beside it.
    if how.again.is_some() && !plan.is_saved_again && found.is_empty() {
        found.push("UNKNOWN: nothing came back to the place, so nobody was in the way".to_owned());
    }
    tells(place, save, how, found, &format!("{ended:?}"), &plan.calls)
}

/// Each fault with the scene in which it is, and with all that was seen after the last.
fn tells(place: &Place, save: Save, how: How, found: Vec<String>, ended: &str, calls: &[String]) -> Vec<String> {
    let scene = format!("{}, {save:?}, {:?}, {:?}, again {:?}", place.name, how.moment, how.then, how.again);
    let mut told: Vec<String> = found.into_iter().map(|fault| format!("--> {scene}: {fault}")).collect();
    if let Some(last) = told.last_mut() {
        let _ = write!(last, "\n      run: {ended}\n      told: {:?}\n      calls: {calls:#?}", *lock(&TOLD));
    }
    told
}

fn one_scene(place: &Place, save: Save, how: How) -> Vec<String> {
    let scratch = Scratch::new();
    (place.prepare)(&scratch);
    meets(&scratch, place, save, how, &[])
}

fn none(found: impl IntoIterator<Item = String>) {
    let found: Vec<String> = found.into_iter().collect();
    assert!(found.is_empty(), "{} faults\n{}", found.len(), found.join("\n"));
}

/// Each way to save at this place, right before it is taken.
fn stays(place: &Place) {
    let _alone = lock(&ONE_AT_A_TIME);
    none(place.saves.iter().flat_map(|save| one_scene(place, *save, PLAIN)));
}

/// Runs this test once more in a process where the plug-in reads a file for itself. Gives whether this is that process.
fn hands_out(this: &str) -> bool {
    if std::env::var_os("HAND_OUT").is_some() {
        return true;
    }
    let mut again = program(std::env::current_exe().unwrap());
    let done = again.args(["--exact", this, "--nocapture"]).env("HAND_OUT", "1").output().unwrap();
    let said = |bytes: &[u8]| String::from_utf8_lossy(bytes).into_owned();
    let (out, errors) = (said(&done.stdout), said(&done.stderr));
    assert!(done.status.success() && out.contains("1 passed"), "{out}{errors}");
    false
}

#[test]
fn what_is_saved_into_a_file_that_another_result_left_stays() {
    stays(&LEFT_FILE);
}

#[test]
fn what_is_saved_into_a_directory_that_another_result_left_stays() {
    stays(&LEFT_WHOLE);
}

#[test]
fn what_is_saved_into_a_file_of_a_unit_that_is_gone_stays() {
    stays(&GONE_FILE);
}

#[test]
fn what_is_saved_into_a_directory_of_a_unit_that_is_gone_stays() {
    stays(&GONE_WHOLE);
}

#[test]
fn what_is_saved_over_a_file_that_is_put_back_lies_beside_it() {
    stays(&FILE_OVER_FILE);
}

#[test]
fn what_is_saved_over_a_link_that_is_put_back_lies_beside_it() {
    stays(&LINK_OVER_FILE);
}

#[test]
fn what_is_saved_into_a_directory_in_whose_place_a_file_is_put_back_lies_beside_it() {
    stays(&FILE_OVER_WHOLE);
}

#[test]
fn what_is_saved_into_a_directory_that_is_put_back_lies_beside_it() {
    stays(&WHOLE_OVER_WHOLE);
}

/// The new file comes while the engine makes the directory that it will put there, and so before it lists what is in the old one.
#[test]
fn what_is_added_to_a_directory_while_the_new_one_is_made_lies_beside_it() {
    let _alone = lock(&ONE_AT_A_TIME);
    let how = How { moment: Moment::Builds, ..PLAIN };
    none(WHOLE.iter().flat_map(|save| one_scene(&WHOLE_OVER_WHOLE, *save, how)));
}

/// Only the time of a change says that a tool wrote there, and the rename that takes the file from its place moves that one too.
#[test]
fn what_a_tool_writes_that_sets_the_time_back_lies_beside_the_output() {
    let _alone = lock(&ONE_AT_A_TIME);
    let how = How { moment: Moment::Asks, ..PLAIN };
    // A directory in whose place a file comes is looked at after the question, and stays where it is not as the unit left it.
    let places = [&FILE_OVER_FILE, &WHOLE_OVER_WHOLE, &WHOLE_OVER_FILE];
    none(places.into_iter().flat_map(|place| one_scene(place, Save::KeepsTimes, how)));
}

#[test]
fn what_is_saved_over_a_file_in_whose_place_a_directory_is_put_back_lies_beside_it() {
    stays(&WHOLE_OVER_FILE);
}

#[test]
fn what_is_saved_over_a_link_in_whose_place_a_directory_is_put_back_lies_beside_it() {
    stays(&WHOLE_OVER_LINK);
}

#[test]
fn what_is_saved_into_a_file_right_before_a_check_changes_it_stays() {
    if hands_out("what_is_saved_into_a_file_right_before_a_check_changes_it_stays") {
        stays(&CHECK_CHANGES);
    }
}

#[test]
fn what_is_saved_into_a_file_right_before_a_check_puts_it_back_stays() {
    if hands_out("what_is_saved_into_a_file_right_before_a_check_puts_it_back_stays") {
        stays(&CHECK_PUTS_BACK);
    }
}

/// The check gives the file its old time too. What a person saves after the old text is back and before that keeps its own.
#[test]
fn what_is_saved_into_a_file_right_after_a_check_put_it_back_keeps_its_time() {
    if hands_out("what_is_saved_into_a_file_right_after_a_check_put_it_back_keeps_its_time") {
        let _alone = lock(&ONE_AT_A_TIME);
        let how = How { moment: Moment::Took, ..PLAIN };
        none(FILE.iter().flat_map(|save| one_scene(&CHECK_PUTS_BACK, *save, how)));
    }
}

#[test]
fn what_is_saved_into_a_file_right_before_the_next_run_puts_it_back_after_a_killed_check_stays() {
    stays(&KILLED_CHECK);
}

/// The file at the end of a link is changed, and only one of the project. The link stays one.
#[test]
fn a_check_changes_the_file_at_the_end_of_a_link_and_not_the_link() {
    if !hands_out("a_check_changes_the_file_at_the_end_of_a_link_and_not_the_link") {
        return;
    }
    let _alone = lock(&ONE_AT_A_TIME);
    let cases = [("kept/plan.txt", true, false), ("../elsewhere.txt", false, false), ("kept/plan.txt", true, true)];
    for (end, is_ours, is_linked) in cases {
        let scratch = Scratch::new();
        plan_txt(&scratch, "a plan");
        fs::create_dir(scratch.path("kept")).unwrap();
        fs::rename(scratch.path("plan.txt"), scratch.path(end)).unwrap();
        symlink(end, scratch.path("plan.txt")).unwrap();
        if is_linked {
            // The project itself is reached by a link.
            let project = scratch.store_dir().with_file_name("project");
            fs::rename(&project, project.with_file_name("real")).unwrap();
            symlink("real", &project).unwrap();
        }
        lock(&TOLD).clear();
        let ended = check_beside(&scratch).unwrap();
        assert_eq!(ended.contains("plan.txt"), is_ours, "{end}, {is_linked}: {ended}");
        assert_eq!(fs::read_link(scratch.path("plan.txt")).unwrap(), Path::new(end), "the link is no link any more");
        assert_eq!(fs::read_to_string(scratch.path(end)).unwrap(), "a plan", "{end}");
        let told = lock(&TOLD).clone();
        assert_eq!(told.iter().any(|line| line.starts_with("plan.txt: this link leads out")), !is_ours, "{told:?}");
    }
}

/// The first text can not come back to its place, as the person saved something else there meanwhile. Both stay.
#[test]
fn what_comes_to_the_place_before_the_first_text_is_back_stays_beside_it() {
    if !hands_out("what_comes_to_the_place_before_the_first_text_is_back_stays_beside_it") {
        return;
    }
    let _alone = lock(&ONE_AT_A_TIME);
    // An output is never taken out again, so nothing comes back to its place.
    let places = LEFT.into_iter().chain(CHECKS);
    none(places.flat_map(|place| {
        FILE.iter().flat_map(|again| one_scene(place, Save::InPlace, How { again: Some(*again), ..PLAIN }))
    }));
}

/// The system refuses all that comes after the first call. The text is there after that run and after the next one.
#[test]
fn what_is_saved_stays_where_the_engine_can_do_nothing_more() {
    if !hands_out("what_is_saved_stays_where_the_engine_can_do_nothing_more") {
        return;
    }
    let _alone = lock(&ONE_AT_A_TIME);
    none(all().flat_map(|place| {
        let (save, how) = (place.saves[0], How { then: Then::IsRefused, ..PLAIN });
        let scratch = Scratch::new();
        (place.prepare)(&scratch);
        // It could give the text no other name than its own, and remove nothing that it had built. The next run can.
        let mut found = meets(&scratch, place, save, how, &[]);
        found.retain(|fault| !fault.contains("NO LASTING NAME") && !fault.contains("A HALF STAYS"));
        lock(&TOLD).clear();
        let ended = (place.next)(&scratch);
        let mut after = faults(&scratch, place, &[MINE]);
        let is_check = CHECKS.iter().any(|check| check.area == place.area);
        let at_place = fs::read_to_string(scratch.path(place.file)).unwrap_or_default();
        if is_check && ![MINE, "level 1"].contains(&at_place.as_str()) {
            after.push(format!(
                "STAYS CHANGED: the check's own {at_place:?} is at the place, and nothing puts the old text back"
            ));
        }
        let after = after.into_iter().map(|fault| format!("in the next run: {fault}")).collect();
        found.extend(tells(place, save, how, after, &format!("{ended:?}"), &[]));
        found
    }));
}

/// Ends with its process, which the test below starts.
#[test]
fn a_scene_that_ends_with_its_process() {
    let Some(which) = std::env::var_os("SCENE") else { return };
    let which: Vec<usize> = which.to_str().unwrap().split(' ').map(|one| one.parse().unwrap()).collect();
    let place = all().nth(which[0]).unwrap();
    let scratch = Scratch::new();
    (place.prepare)(&scratch);
    waits_for(&scratch, place, place.saves[which[1]], How { then: Then::IsKilled, ..PLAIN });
    let ended = (place.run)(&scratch);
    panic!("nothing killed it: {ended:?}, {:#?}", lock(&PLAN).take().unwrap().calls);
}

/// The engine is killed right after the first call, when the text of the person has no name that he knows. The next run says where it is,
/// or puts it back.
#[test]
fn what_is_saved_is_found_in_the_next_run_where_the_engine_was_killed() {
    let _alone = lock(&ONE_AT_A_TIME);
    let how = How { then: Then::IsKilled, ..PLAIN };
    none(all().enumerate().flat_map(|(number, place)| {
        place.saves.iter().enumerate().flat_map(move |(at, save)| {
            let dir = Scratch::new();
            let mut child = program(std::env::current_exe().unwrap());
            child.args(["--exact", "a_scene_that_ends_with_its_process", "--nocapture"]).env("TMPDIR", dir.path(""));
            let done = child.env("SCENE", format!("{number} {at}")).env("HAND_OUT", "1").output().unwrap();
            if done.status.signal() != Some(libc::SIGKILL) {
                let said = String::from_utf8_lossy(&done.stderr).into_owned();
                return tells(place, *save, how, vec![format!("UNKNOWN: it was not killed: {said}")], "", &[]);
            }
            let left = fs::read_dir(dir.path("")).unwrap().next().unwrap().unwrap().path();
            let scratch = Scratch::at(left);
            lock(&TOLD).clear();
            let ended = (place.next)(&scratch);
            tells(place, *save, how, faults(&scratch, place, &[MINE]), &format!("{ended:?}"), &[])
        })
    }));
}

/// What a killed engine left can be an output of another result, which comes to the place where that is free. No decision takes it for the
/// right one.
#[test]
fn an_output_of_another_result_that_comes_back_after_a_kill_is_not_taken_for_the_right_one() {
    let _alone = lock(&ONE_AT_A_TIME);
    for (left, ends) in [(EARLIER, "u restored"), (MADE, "u kept")] {
        let scratch = Scratch::new();
        made(&scratch, &[("u", "out/p")]);
        fs::remove_file(scratch.path("out/p")).unwrap();
        scratch.write("out/.incremental-1-2-3", left);
        let (private, at) = (scratch.path("out/.incremental-1-2-3"), scratch.path("out/p"));
        let says = [private.as_os_str().as_bytes(), b"\0", at.as_os_str().as_bytes(), b"\0\0"].concat();
        fs::write(scratch.store().halves().join(world::digest(private.as_os_str().as_bytes())), says).unwrap();
        lock(&TOLD).clear();
        assert_eq!(settle(&scratch, &[("u", "out/p")], &[], false).unwrap(), ends, "{left}");
        assert_eq!(fs::read_to_string(&at).unwrap(), MADE, "{left}");
        assert_eq!(names(&scratch.path("out")), ["p"], "{left}");
        let told = lock(&TOLD).clone();
        assert!(told.len() == 1 && told[0].starts_with("out/p: a run was stopped while "), "{left}: {told:?}");
    }
}

/// The directory around it gets another name after the move, so nothing is where the note says. The run says what to look for, and the
/// next one says it once more.
#[test]
fn what_moved_on_with_its_directory_is_told_by_the_name_it_has_there() {
    let _alone = lock(&ONE_AT_A_TIME);
    hears();
    let scratch = Scratch::new();
    let (root, at, store) = (scratch.path(""), scratch.path("out/p"), scratch.store());
    scratch.write("out/p", MINE);
    let aside = away::set_aside(&at, &store.halves(), Expect::default()).unwrap();
    fs::rename(scratch.path("out"), scratch.path("moved")).unwrap();
    lock(&TOLD).clear();
    let outcome = aside.take_away().unwrap();
    tell_beside(&root, &at, &outcome.beside.expect("it is not at its place"));
    store.clean(&root).unwrap();
    store.clean(&root).unwrap();
    let told = lock(&TOLD).clone();
    let there = names(&scratch.path("moved"));
    assert_eq!((there.len(), scratch.read(&format!("moved/{}", there[0]))), (1, MINE.to_owned()), "{there:?}");
    assert_eq!(told.len(), 2, "{told:?}");
    let is_said = |line: &String| line.starts_with("out/p: ") && line.contains(&there[0]) && line.contains("renamed");
    assert!(told.iter().all(is_said), "LOST: {there:?} has a name that no line says: {told:?}");
}

/// Twice in a row somebody saves over an output as it comes back. Each text has a name of its own.
#[test]
fn two_texts_that_were_saved_over_the_same_output_lie_beside_each_other() {
    let _alone = lock(&ONE_AT_A_TIME);
    none([&FILE_OVER_FILE, &WHOLE_OVER_WHOLE].into_iter().flat_map(|place| {
        let scratch = Scratch::new();
        (place.prepare)(&scratch);
        let mut found = meets(&scratch, place, Save::InPlace, PLAIN, &[]);
        let first = lock(&TOLD).clone();
        scratch.write(place.file, EARLIER);
        let second = meets(&scratch, place, Save::InPlace, How { text: LATER, ..PLAIN }, &[]);
        found.extend(second);
        lock(&TOLD).extend(first);
        found.extend(tells(place, Save::InPlace, PLAIN, faults(&scratch, place, &[MINE, LATER]), "both", &[]));
        found
    }));
}

/// A unit that lists the directory sees the name of what lies beside the output, so its answer is another one, and it runs once. Then all
/// is kept, and the text is still there.
#[test]
fn a_unit_that_lists_the_directory_runs_once_for_the_new_name() {
    let _alone = lock(&ONE_AT_A_TIME);
    let place = Place {
        name: "a listed directory",
        prepare: |scratch| {
            made(scratch, &[("u", "out/p")]);
            assert_eq!(run_listed(scratch).unwrap(), "u kept, w ran", "UNKNOWN");
            assert_eq!(run_listed(scratch).unwrap(), "u kept, w kept", "UNKNOWN");
            scratch.write("out/p", EARLIER);
        },
        run: |scratch| run_listed(scratch).map(|ends| ends.split(", ").next().unwrap().to_owned()),
        next: run_listed,
        ..FILE_OVER_FILE
    };
    let scratch = Scratch::new();
    (place.prepare)(&scratch);
    let mut found = meets(&scratch, &place, Save::InPlace, PLAIN, &[]);
    let runs: Vec<String> = [(); 3].iter().map(|()| run_listed(&scratch).unwrap()).collect();
    if runs[1..] != ["u kept, w kept", "u kept, w kept"] || !runs[0].starts_with("u kept, ") {
        found.push(format!("NO REST: {runs:?}"));
    }
    found.extend(faults(&scratch, &place, &[MINE]).into_iter().filter(|fault| !fault.starts_with("SILENT")));
    none(found);
}

fn run_listed(scratch: &Scratch) -> Result<String, String> {
    settle(scratch, &[("u", "out/p"), ("w", "lists out")], &[], false)
}

/// Where the directory lets nobody take a name from it, what another result left stays, a line says so or the run ends with that error, and
/// nothing is lost.
#[test]
fn what_can_not_be_moved_stays() {
    // SAFETY: it reads the id of this process.
    assert!(unsafe { libc::geteuid() } != 0, "UNKNOWN: root may write whatever the mode is");
    let _alone = lock(&ONE_AT_A_TIME);
    let mode = |at: &Path, mode| fs::set_permissions(at, Permissions::from_mode(mode)).unwrap();
    none(LEFT.into_iter().flat_map(|place| {
        let scratch = Scratch::new();
        (place.prepare)(&scratch);
        lock(&TOLD).clear();
        mode(&scratch.path("left"), 0o555);
        let ended = (place.run)(&scratch);
        mode(&scratch.path("left"), 0o755);
        let mut found = Vec::new();
        if !fs::read_to_string(scratch.path(place.file)).is_ok_and(|now| now == MADE) {
            found.push("LOST: it is not there any more".to_owned());
        }
        let is_said = lock(&TOLD).iter().any(|line| line.contains(place.area))
            || ended.as_ref().is_err_and(|error| error.contains(place.area));
        if !is_said {
            found.push("SILENT: it stays, and no line says it".to_owned());
        }
        found.extend(faults(&scratch, place, &[]));
        tells(place, Save::InPlace, PLAIN, found, &format!("{ended:?}"), &[])
    }));
}
