//! The files that the code of a stage opens to read and does nothing else with, kept without a call into Python for each.
//!
//! A stage can read 20,000 files from one line of its code. Who asks is the same for each of them, and that is what the
//! watch spends its time on. So Python says once who stands behind a place in the code ([`Reads::new_places`]), and the next
//! file that is read from there is put down here, with how it looked. Everything else Python hears as before, and what it
//! hears of it first takes out of here ([`Reads::take`]): a path is either here alone, or there alone.
//!
//! What is here is a name that leads to a regular file and is no link, was read from known places only, always looked the
//! same, and is not below anything that the stage changed.
//!
//! Python itself looks at each file that it opened, right after the open. With the library that look is the one that is put
//! down ([`Slot`]), since one more would cost more than all else here. So a file waits from before its open until then. Where
//! it is none to be put down after all, as a link, a directory or what is not there, the library says so at once, and Python
//! hears of it as of any other.

use pyo3::ffi;
use pyo3::prelude::*;
use pyo3::types::{PyBytes, PyDict, PyString, PyTuple};
use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use std::ffi::{CStr, CString, c_char, c_int, c_ulong, c_void};
use std::fs;
use std::hash::{BuildHasherDefault, Hasher};
use std::mem::MaybeUninit;
use std::os::fd::AsRawFd;
use std::os::unix::fs::OpenOptionsExt;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicI64, AtomicPtr, Ordering};
use std::sync::{Mutex, MutexGuard, PoisonError};

// Not among those of `pyo3` for the stable ABI. Each is there since 3.11 or longer, and this crate asks for 3.13.
unsafe extern "C" {
    fn PyEval_GetFrame() -> *mut ffi::PyObject; // borrowed, as the others are not
    fn PyFrame_GetBack(frame: *mut ffi::PyObject) -> *mut ffi::PyObject;
    fn PyFrame_GetCode(frame: *mut ffi::PyObject) -> *mut ffi::PyObject;
    fn PyFrame_GetGlobals(frame: *mut ffi::PyObject) -> *mut ffi::PyObject;
    fn PyFrame_GetLasti(frame: *mut ffi::PyObject) -> c_int;
    fn PyFrame_GetLineNumber(frame: *mut ffi::PyObject) -> c_int;
    fn PyInterpreterState_ThreadHead(of: *mut ffi::PyInterpreterState) -> *mut ffi::PyThreadState;
    fn PyThreadState_Next(one: *mut ffi::PyThreadState) -> *mut ffi::PyThreadState;
    fn PyThreadState_GetFrame(one: *mut ffi::PyThreadState) -> *mut ffi::PyObject;
    fn PyThread_get_thread_ident() -> c_ulong;
}

/// How a file looked: its inode, size, both times and its device, in the order of `_stage._stamp`.
type Look = [u64; 5];
type LookInPython = (u64, u64, u64, u64, u64);
/// A path that is taken out, how it looked, and the numbers of the places that read it. Python has to look where there is no
/// look.
type Taken = (String, Option<LookInPython>, Vec<u32>);
/// Of a place that is new, in another thread: its number and its calls, the outermost last, each as its code, the names of its
/// module and the line.
type Beside = (u32, Vec<(Py<PyAny>, Py<PyAny>, c_int)>);
/// `watch_look` of the library that hears C code: looks past that library, and tells it that the next open of this name which
/// Python announces is one of which nothing more has to be found out. 0 where no regular file is at the name itself.
type LookAt = unsafe extern "C" fn(*const c_char, *mut i64) -> c_int;
/// `watch_moves` of that library: another number each time that the directory of this process can be another one than before,
/// and 0 where nobody can tell.
type Moves = unsafe extern "C" fn() -> u64;
/// `watch_waits` of that library: as `watch_look`, but the look is the one that Python makes of what it opens then. 0 where
/// nobody could hear that.
type Waits = unsafe extern "C" fn(*const c_char, *const Slot) -> c_int;

#[derive(Clone, Copy)]
struct Library {
    look: LookAt,
    moves: Moves,
    waits: Waits,
}

/// Where the library puts the look at what a thread opens, as `struct waited` in watch.c has it. A thread has one until it
/// ends, and then another thread gets it: nobody drops one, since the library can still have it.
#[repr(C)]
pub struct Slot {
    has_look: AtomicI32,
    asks: unsafe extern "C" fn(*const c_char, *mut c_void),
    hook: AtomicPtr<c_void>,
    look: [AtomicI64; 5],
}

struct OwnSlot(&'static Slot);

static FREE: Mutex<Vec<&'static Slot>> = Mutex::new(Vec::new());

impl Drop for OwnSlot {
    fn drop(&mut self) {
        if let Ok(mut free) = FREE.try_lock() {
            free.push(self.0);
        }
    }
}

/// A file that is put down and has no look yet.
struct Opening {
    slot: &'static Slot,
    path: String,
    group: u32,
    before: u32,
}

/// A short and even hash of numbers and names, which takes a tenth of the time of the usual one.
#[derive(Default)]
pub struct Quick(u64);

impl Quick {
    fn add(&mut self, part: u64) {
        self.0 = (self.0.rotate_left(5) ^ part).wrapping_mul(0x517c_c1b7_2722_0a95);
    }
}

impl Hasher for Quick {
    fn write(&mut self, bytes: &[u8]) {
        let (parts, rest) = bytes.as_chunks::<8>();
        for part in parts {
            self.add(u64::from_ne_bytes(*part));
        }
        let mut last = [0; 8];
        last[..rest.len()].copy_from_slice(rest);
        self.add(u64::from_ne_bytes(last) ^ (rest.len() as u64) << 56);
    }

    fn finish(&self) -> u64 {
        self.0 ^ self.0 >> 32
    }
}

type Map<K, V> = HashMap<K, V, BuildHasherDefault<Quick>>;
pub type Set<K> = HashSet<K, BuildHasherDefault<Quick>>;

/// The calls on the way to a place in the code, as numbers: for each the address of its code, that of the names of its
/// module, and the instruction. Before them the thread, or 0 for one of a thread that was somewhere else meanwhile. The last
/// one can be a call of `Table::outer`, with its own address and a 0: what is around that is no code of the stage.
type Way = Box<[usize]>;

/// A place in the code that is not known yet.
pub struct New {
    number: u32,
    way: Way,
    /// While they are here nothing else gets their addresses.
    holds: Vec<Py<PyAny>>,
    lines: Vec<c_int>,
}

thread_local! {
    /// The places of the open that Python hears of now and that are not known yet.
    static NEW: RefCell<Vec<New>> = const { RefCell::new(Vec::new()) };

    static SLOT: OwnSlot = OwnSlot({
        let known = FREE.try_lock().ok().and_then(|mut free| free.pop());
        known.unwrap_or_else(|| Box::leak(Box::new(Slot {
            has_look: AtomicI32::new(0),
            asks: crate::hear::asks,
            hook: AtomicPtr::new(std::ptr::null_mut()),
            look: Default::default(),
        })))
    });
}

fn own_slot() -> Option<&'static Slot> {
    SLOT.try_with(|one| one.0).ok()
}

#[derive(Clone, Copy)]
struct File {
    look: Look,
    /// Which places read it, as a number of `Table::groups`.
    group: u32,
    /// How many files were put down before it.
    before: u32,
}

#[derive(Default)]
struct Table {
    /// By directory and name.
    folders: Map<Box<str>, Map<Box<str>, File>>,
    /// Each of these directories and those above them.
    above: Set<Box<str>>,
    /// What Python has heard of.
    heard: Set<Box<str>>,
    /// Those of them that the stage changed: what is below them is for Python too.
    changed: Set<Box<str>>,
    places: Map<Way, u32>,
    holds: Vec<Py<PyAny>>,
    groups: Vec<Box<[u32]>>,
    numbers: Map<Box<[u32]>, u32>,
    /// The calls in which the host began the stage. While they are here nothing else gets their addresses.
    outer: Vec<Py<PyAny>>,
    next: u32,
    count: u32,
    /// At most one of each thread.
    opening: Vec<Opening>,
    /// What Python has to put down with the next of which it hears: what is no file for here after all, and what one thread
    /// opened as another one did something else with it.
    late: Vec<Taken>,
    way: Vec<usize>,
    path: String,
    /// The directory of this process with a slash behind it, and what `Moves` said as it was asked for.
    here: (u64, String),
}

impl Table {
    fn group(&mut self, places: &[u32]) -> u32 {
        if let Some(known) = self.numbers.get(places) {
            return *known;
        }
        let number = self.groups.len() as u32;
        self.groups.push(places.into());
        self.numbers.insert(places.into(), number);
        number
    }

    fn joined(&mut self, one: u32, other: u32) -> u32 {
        if one == other {
            return one;
        }
        let mut places = [&*self.groups[one as usize], &*self.groups[other as usize]].concat();
        places.sort_unstable();
        places.dedup();
        self.group(&places)
    }

    fn is_changed(&self, mut path: &str) -> bool {
        while !self.changed.is_empty() && !path.is_empty() {
            if self.changed.contains(path) {
                return true;
            }
            path = folder_of(path).0;
        }
        false
    }

    fn told(&self, path: String, file: File) -> Taken {
        (path, Some(file.look.into()), self.places_of(file.group))
    }

    fn places_of(&self, group: u32) -> Vec<u32> {
        self.groups[group as usize].to_vec()
    }

    fn is_for_python(&self, path: &str) -> bool {
        self.heard.contains(path) || self.is_changed(path)
    }

    fn known(&self, path: &str) -> Option<File> {
        let (folder, name) = folder_of(path);
        self.folders.get(folder)?.get(name).copied()
    }

    fn puts(&mut self, path: &str, file: File) {
        let (folder, name) = folder_of(path);
        if let Some(files) = self.folders.get_mut(folder) {
            files.insert(name.into(), file);
            return;
        }
        let mut above = folder;
        while self.above.insert(above.into()) && !above.is_empty() {
            above = folder_of(above).0;
        }
        let files = self.folders.entry(folder.into()).or_default();
        files.insert(name.into(), file);
    }

    /// Puts down what waited for this look.
    fn has_look(&mut self, one: Opening, look: Look) {
        let Opening {
            path,
            group,
            before,
            ..
        } = one;
        let known = self.known(&path);
        if self.is_for_python(&path) || known.is_some_and(|known| known.look != look) {
            self.tells_late(path, Some(look), group);
            return;
        }
        let file = match known {
            Some(known) => File {
                group: self.joined(known.group, group),
                ..known
            },
            None => File {
                look,
                group,
                before,
            },
        };
        self.puts(&path, file);
    }

    fn tells_late(&mut self, path: String, look: Option<Look>, group: u32) {
        let known = self.take(&path);
        self.late.extend(known);
        self.heard.insert(path.as_str().into());
        let places = self.places_of(group);
        self.late.push((path, look.map(Look::into), places));
    }

    /// Puts down each file that has its look by now.
    fn takes_looks(&mut self) {
        let has_look = |one: &Opening| one.slot.has_look.load(Ordering::Acquire) != 0;
        while let Some(at) = self.opening.iter().position(has_look) {
            let one = self.opening.swap_remove(at);
            let look = std::array::from_fn(|at| one.slot.look[at].load(Ordering::Relaxed) as u64);
            self.has_look(one, look);
        }
    }

    fn take_own_opening(&mut self) -> Option<Opening> {
        let slot = own_slot()?;
        let is_own = |one: &Opening| std::ptr::eq(one.slot, slot);
        let at = self.opening.iter().position(is_own)?;
        Some(self.opening.swap_remove(at))
    }

    /// In the order in which they were read first.
    fn told_all(&self, mut found: Vec<(String, File)>) -> Vec<Taken> {
        found.sort_unstable_by_key(|(_, file)| file.before);
        let all = found.into_iter();
        all.map(|(path, file)| self.told(path, file)).collect()
    }

    fn take(&mut self, path: &str) -> Option<Taken> {
        let (folder, name) = folder_of(path);
        let file = self.folders.get_mut(folder)?.remove(name)?;
        Some(self.told(path.to_owned(), file))
    }

    fn take_where(&mut self, folder: &str, is_it: impl Fn(&File) -> bool) -> Vec<(String, File)> {
        let Some(files) = self.folders.get_mut(folder) else {
            return Vec::new();
        };
        files
            .extract_if(|_, file| is_it(file))
            .map(|(name, file)| (format!("{folder}/{name}"), file))
            .collect()
    }

    fn take_everywhere(&mut self, is_it: impl Fn(&File) -> bool) -> Vec<Taken> {
        let folders: Vec<_> = self.folders.keys().cloned().collect();
        let mut found = Vec::new();
        for folder in folders {
            found.extend(self.take_where(&folder, &is_it));
        }
        self.told_all(found)
    }
}

/// How the regular file looks that is at this name itself, from `folder` on. None where it cannot be read, as then an open
/// fails.
fn plain_look(folder: c_int, name: &CStr) -> Option<Look> {
    let mut at = MaybeUninit::<libc::stat>::uninit();
    // SAFETY: it reads a text with a zero at its end, and fills `at` where its answer is 0. `geteuid` cannot fail.
    let (at, own) = unsafe {
        let no_link = libc::AT_SYMLINK_NOFOLLOW;
        if libc::fstatat(folder, name.as_ptr(), at.as_mut_ptr(), no_link) != 0 {
            return None;
        }
        let at = at.assume_init();
        let is_for_all = at.st_mode & 0o404 == 0o404;
        (at, is_for_all || at.st_uid == libc::geteuid())
    };
    let right = if own { 0o400 } else { 0o004 };
    if at.st_mode & libc::S_IFMT != libc::S_IFREG || at.st_mode & right == 0 {
        return None;
    }
    let of = |seconds: i64, rest: i64| (seconds * 1_000_000_000 + rest) as u64;
    Some([
        at.st_ino as u64,
        at.st_size as u64,
        of(at.st_mtime, at.st_mtime_nsec),
        of(at.st_ctime, at.st_ctime_nsec),
        at.st_dev as u64,
    ])
}

/// To open a directory only to find what is in it, for which nobody has to have the right to read it.
#[cfg(target_os = "linux")]
const OF_A_DIRECTORY: c_int = libc::O_PATH | libc::O_DIRECTORY;
#[cfg(not(target_os = "linux"))]
const OF_A_DIRECTORY: c_int = libc::O_DIRECTORY;

/// How the files `names` of `folder`, with a slash between two, look now, in the form of [`Reads::finish`]. Zeros for one that
/// is no regular file itself or that this process may not read.
#[pyfunction]
pub fn looks_of<'py>(py: Python<'py>, folder: PathBuf, names: &str) -> Bound<'py, PyBytes> {
    let look_in = |folder: &fs::File, name: &str| {
        let name = CString::new(name).ok()?;
        plain_look(folder.as_raw_fd(), &name)
    };
    let looks: Vec<u8> = py.detach(|| {
        // By way of the open directory, so that the kernel goes the way to it once and not for each file.
        let folder = fs::File::options()
            .read(true)
            .custom_flags(OF_A_DIRECTORY)
            .open(folder);
        names
            .split('/')
            .flat_map(|name| {
                folder
                    .as_ref()
                    .ok()
                    .and_then(|at| look_in(at, name))
                    .unwrap_or_default()
            })
            .flat_map(u64::to_le_bytes)
            .collect()
    });
    PyBytes::new(py, &looks)
}

/// None for a path that is no text. Python writes the bytes of its name as halves of letters, and nothing at or below such a
/// path is ever put down (`Reads::plain_name`).
fn text_of<'a>(path: &'a Bound<PyString>) -> Option<&'a str> {
    path.to_str().ok()
}

/// The directory and the name of a whole path; the directory is empty for what is at the top.
fn folder_of(path: &str) -> (&str, &str) {
    path.rsplit_once('/').unwrap_or(("", path))
}

/// Whether the path has to be written in another way: it has an empty part or a dot for one.
fn is_odd(path: &[u8]) -> bool {
    let is_end = |at: usize| path.get(at).is_none_or(|one| *one == b'/');
    path.iter().enumerate().any(|(at, one)| {
        *one == b'/'
            && (is_end(at + 1)
                || path[at + 1] == b'.'
                    && (is_end(at + 2) || path[at + 2] == b'.' && is_end(at + 3)))
    })
}

/// The directory of this process, with a slash behind it.
fn directory() -> Option<String> {
    let mut room = [0u8; 4096];
    // SAFETY: it writes no more than it is told that there is room for, with a zero at the end.
    let at = unsafe { libc::getcwd(room.as_mut_ptr().cast(), room.len()) };
    if at.is_null() || room[0] != b'/' {
        return None;
    }
    let path = CStr::from_bytes_until_nul(&room).ok()?.to_str().ok()?;
    Some(format!("{path}/"))
}

/// Puts the whole path of `name` into `path`, as `_places.whole` gives it, where `here` is the directory of this process, with
/// `moves` as the library has it now. Not where that takes a look at what is on the way, or where the name cannot be one of a
/// file.
fn whole(name: &str, path: &mut String, here: &mut (u64, String), moves: u64) -> Option<()> {
    path.clear();
    if !name.starts_with('/') {
        if moves == 0 || here.0 != moves {
            *here = (moves, directory()?);
        }
        path.push_str(&here.1);
    }
    path.push_str(name);
    if is_odd(path.as_bytes()) {
        if path.starts_with("//")
            || path.ends_with('/')
            || path.ends_with("/.")
            || path.split('/').any(|part| part == "..")
        {
            return None;
        }
        let parts: Vec<_> = path
            .split('/')
            .filter(|part| !part.is_empty() && *part != ".")
            .collect();
        *path = format!("/{}", parts.join("/"));
    }
    let is_of_system = path.starts_with("/proc/") || path.starts_with("/dev/");
    let is_code = [".py", ".pyc", ".so"].iter().any(|end| path.ends_with(end));
    (!is_of_system && !is_code).then_some(())
}

/// The files that plain reads asked for, for the hook that [`crate::hear::hear_events`] makes.
#[pyclass(frozen)]
pub struct Reads {
    is_on: AtomicBool,
    /// Says for each thread by `is_quiet` whether what it does is the host's own.
    here: Py<PyAny>,
    quiet: Py<PyString>,
    /// The flags of `os.open` of which a plain read has none.
    others: i64,
    is_utf8: bool,
    library: Mutex<Option<Library>>,
    table: Mutex<Table>,
}

fn locked<T>(one: &Mutex<T>) -> MutexGuard<'_, T> {
    one.lock().unwrap_or_else(PoisonError::into_inner)
}

/// Goes from `frame`, which it lets go of, outwards, and puts down where each call is, as long as `puts` says so.
///
/// # Safety
///
/// The thread is attached, and `frame` is null or a frame that the caller owns.
unsafe fn go_outwards(
    mut frame: *mut ffi::PyObject,
    mut puts: impl FnMut(*mut ffi::PyObject, *mut ffi::PyObject, *mut ffi::PyObject) -> bool,
) {
    while !frame.is_null() {
        // SAFETY: `frame` is one that this owns, and it has its code and its names as long as it is there.
        unsafe {
            let (code, names) = (PyFrame_GetCode(frame), PyFrame_GetGlobals(frame));
            let goes_on = puts(frame, code, names);
            ffi::Py_DECREF(code);
            ffi::Py_DECREF(names);
            let back = if goes_on {
                PyFrame_GetBack(frame)
            } else {
                std::ptr::null_mut()
            };
            ffi::Py_DECREF(frame);
            frame = back;
        }
    }
}

impl Reads {
    /// Whether this open is one that is put down here, so that Python need not hear of it. Else `new` has the places from
    /// which it came that are not known yet, where they can become known.
    ///
    /// # Safety
    ///
    /// The thread is attached, `given` has what Python tells of an `open`, and `hook` is what [`crate::hear::asks`] takes.
    pub unsafe fn hears(
        &self,
        py: Python,
        given: *mut ffi::PyObject,
        new: &mut Vec<New>,
        hook: *mut c_void,
    ) -> bool {
        // Where Python asked for something here and a hook is called for that, it is for Python.
        let Some(mut table) = self
            .is_on
            .load(Ordering::Relaxed)
            .then(|| self.table.try_lock().ok())
            .flatten()
        else {
            return false;
        };
        let table = &mut *table;
        if unsafe { self.is_quiet(py) } {
            return false;
        }
        table.takes_looks();
        self.gives_up(table);
        if !table.late.is_empty() {
            return false;
        }
        // SAFETY: as above; what is borrowed from `given` is there as long as that.
        unsafe { self.hears_in(table, py, given, new, hook) }.unwrap_or(false)
    }

    /// This thread does something else before the open that it was about to make, as an opener of somebody's own can, or
    /// somebody refused it. What is at the name now is put down.
    fn gives_up(&self, table: &mut Table) {
        let Some(one) = table.take_own_opening() else {
            return;
        };
        let name = CString::new(&*one.path).ok();
        match name.and_then(|name| self.look_at(name.as_ptr())) {
            Some(look) => table.has_look(one, look),
            None => table.tells_late(one.path, None, one.group),
        }
    }

    /// The library found out that what this thread opens is none to be put down.
    pub fn is_none_to_put_down(&self) {
        drop(locked(&self.table).take_own_opening());
    }

    /// The table, for somebody who takes something out of it: with what waited until now.
    fn with_looks(&self) -> MutexGuard<'_, Table> {
        let mut table = locked(&self.table);
        table.takes_looks();
        table
    }

    unsafe fn is_quiet(&self, py: Python) -> bool {
        // SAFETY: the thread is attached, as `py` shows.
        unsafe {
            let quiet = ffi::PyObject_GetAttr(self.here.as_ptr(), self.quiet.bind(py).as_ptr());
            ffi::Py_XDECREF(quiet);
            if quiet.is_null() {
                ffi::PyErr_Clear();
            }
            quiet != ffi::Py_False()
        }
    }

    unsafe fn hears_in(
        &self,
        table: &mut Table,
        py: Python,
        given: *mut ffi::PyObject,
        new: &mut Vec<New>,
        hook: *mut c_void,
    ) -> Option<bool> {
        let (text, name) = unsafe { self.plain_name(given)? };
        // SAFETY: it takes nothing and cannot fail.
        let moves = locked(&self.library).map_or(0, |library| unsafe { (library.moves)() });
        whole(name, &mut table.path, &mut table.here, moves)?;
        let path = std::mem::take(&mut table.path);
        let is_heard = unsafe { self.puts_down(table, py, &path, text, new, hook) };
        table.path = path;
        is_heard
    }

    /// The path of an open that only reads, by a name: as C has it, and as text.
    unsafe fn plain_name<'a>(&self, given: *mut ffi::PyObject) -> Option<(*const c_char, &'a str)> {
        unsafe {
            let of = |at| ffi::PyTuple_GetItem(given, at);
            let (path, mode, flags) = (of(0), of(1), of(2));
            if path.is_null() || mode.is_null() || flags.is_null() {
                ffi::PyErr_Clear();
                return None;
            }
            if ffi::PyUnicode_CheckExact(path) == 0 || mode == ffi::Py_None() {
                return None;
            }
            let flags = ffi::PyLong_AsLongLong(flags);
            let mut size = 0;
            let text = if flags == -1 || flags & self.others != 0 {
                std::ptr::null()
            } else {
                ffi::PyUnicode_AsUTF8AndSize(path, &mut size)
            };
            if text.is_null() {
                ffi::PyErr_Clear(); // it has no such text, or the flags are no number
                return None;
            }
            let name = std::slice::from_raw_parts(text.cast::<u8>(), size as usize);
            let is_name =
                !name.is_empty() && !name.contains(&0) && (self.is_utf8 || name.is_ascii());
            is_name.then(|| (text, std::str::from_utf8_unchecked(name)))
        }
    }

    /// How the regular file looks that is at this name itself.
    fn look_at(&self, name: *const c_char) -> Option<Look> {
        if let Some(library) = *locked(&self.library) {
            let mut found = [0i64; 5];
            // SAFETY: it reads a text with a zero at its end, and writes five numbers.
            return (unsafe { (library.look)(name, found.as_mut_ptr()) } != 0)
                .then(|| found.map(|one| one as u64));
        }
        // SAFETY: the name is Python's own text, with a zero at its end.
        plain_look(libc::AT_FDCWD, unsafe { CStr::from_ptr(name) })
    }

    /// Lets the file wait for the look that Python makes of it. Not where nobody would hear that.
    fn waits(&self, name: *const c_char, hook: *mut c_void) -> Option<&'static Slot> {
        let (library, slot) = ((*locked(&self.library))?, own_slot()?);
        slot.hook.store(hook, Ordering::Relaxed);
        slot.has_look.store(0, Ordering::Relaxed);
        // SAFETY: it reads a text with a zero at its end, and the slot is there for good.
        (unsafe { (library.waits)(name, slot) } != 0).then_some(slot)
    }

    unsafe fn puts_down(
        &self,
        table: &mut Table,
        py: Python,
        path: &str,
        name: *const c_char,
        new: &mut Vec<New>,
        hook: *mut c_void,
    ) -> Option<bool> {
        if table.is_for_python(path) {
            return None;
        }
        // One that was read before gets a look of its own, to be compared with the first. So does one that another thread is
        // about to open.
        let known = table.known(path);
        let is_first = known.is_none() && !table.opening.iter().any(|one| one.path == path);
        let has_library = locked(&self.library).is_some();
        let look = if is_first && has_library {
            None
        } else {
            Some(self.look_at(name)?)
        };
        // SAFETY: as of this function.
        let group = unsafe { self.group(table, py, new) }?;
        table.count += 1;
        let before = table.count;
        if look.is_none() {
            if let Some(slot) = self.waits(name, hook) {
                table.opening.push(Opening {
                    slot,
                    path: path.to_owned(),
                    group,
                    before,
                });
                return Some(true);
            }
        }
        let look = look.or_else(|| self.look_at(name))?;
        let file = match known {
            Some(known) if known.look != look => return None, // Python has one look beside the other
            Some(known) => File {
                group: table.joined(known.group, group),
                ..known
            },
            None => File {
                look,
                group,
                before,
            },
        };
        table.puts(path, file);
        Some(true)
    }

    /// The group of the places where all threads are now. None where one of them is new.
    unsafe fn group(&self, table: &mut Table, _: Python, new: &mut Vec<New>) -> Option<u32> {
        let mut places = Vec::with_capacity(8);
        // SAFETY: the thread is attached, so no thread of Python goes on meanwhile, and none ends.
        unsafe {
            let own = PyEval_GetFrame();
            ffi::Py_XINCREF(own);
            self.place(
                table,
                own,
                PyThread_get_thread_ident() as usize,
                &mut places,
                new,
            );
            let me = ffi::PyThreadState_Get();
            let mut one = PyInterpreterState_ThreadHead(ffi::PyInterpreterState_Get());
            while !one.is_null() {
                if one != me {
                    self.place(table, PyThreadState_GetFrame(one), 0, &mut places, new);
                }
                one = PyThreadState_Next(one);
            }
        }
        if !new.is_empty() {
            return None;
        }
        places.sort_unstable();
        places.dedup();
        Some(table.group(&places))
    }

    /// Adds the number of the place where `frame` is, or puts it among the new ones.
    unsafe fn place(
        &self,
        table: &mut Table,
        frame: *mut ffi::PyObject,
        thread: usize,
        places: &mut Vec<u32>,
        new: &mut Vec<New>,
    ) {
        if frame.is_null() {
            return; // a thread that is in no code of Python
        }
        let mut way = std::mem::take(&mut table.way);
        way.clear();
        way.push(thread);
        unsafe {
            ffi::Py_INCREF(frame);
            go_outwards(frame, |frame, code, names| {
                let at = PyFrame_GetLasti(frame) as usize;
                let is_outer = table.outer.iter().any(|one| one.as_ptr() == frame);
                way.extend(if is_outer {
                    [frame as usize, 0, at]
                } else {
                    [code as usize, names as usize, at]
                });
                !is_outer
            });
        }
        if let Some(known) = table.places.get(&*way) {
            places.push(*known);
            unsafe { ffi::Py_DECREF(frame) };
        } else if new.iter().any(|one| *one.way == *way) {
            unsafe { ffi::Py_DECREF(frame) };
        } else {
            table.next += 1;
            let mut one = New {
                number: table.next,
                way: way.as_slice().into(),
                holds: Vec::new(),
                lines: Vec::new(),
            };
            unsafe {
                let py = Python::assume_attached();
                go_outwards(frame, |frame, code, names| {
                    one.holds.extend(
                        [code, names].map(|of| Borrowed::from_ptr(py, of).to_owned().unbind()),
                    );
                    one.lines.push(PyFrame_GetLineNumber(frame));
                    true
                });
            }
            new.push(one);
        }
        table.way = way;
    }
}

/// The calls that this thread is in.
fn outer(py: Python) -> Vec<Py<PyAny>> {
    let mut found = Vec::new();
    // SAFETY: the thread is attached, and a frame is there as long as `go_outwards` gives it.
    unsafe {
        let frame = PyEval_GetFrame();
        ffi::Py_XINCREF(frame);
        go_outwards(frame, |frame, _, _| {
            found.push(Borrowed::from_ptr(py, frame).to_owned().unbind());
            true
        });
    }
    found
}

/// Lets Python ask for the new places while `f` runs, and for none afterwards.
pub fn with_new<T>(new: Vec<New>, f: impl FnOnce() -> T) -> T {
    let before = NEW.with(|one| one.replace(new));
    let given = f();
    drop(NEW.with(|one| one.replace(before)));
    given
}

#[pymethods]
impl Reads {
    /// `here` has the attribute `is_quiet` for each thread. `others`: the flags of an open that is no plain read.
    #[new]
    fn new(py: Python, here: Py<PyAny>, others: i64) -> PyResult<Self> {
        let encoding: String = py
            .import("sys")?
            .call_method0("getfilesystemencoding")?
            .extract()?;
        Ok(Self {
            is_on: AtomicBool::new(false),
            here,
            quiet: PyString::intern(py, "is_quiet").unbind(),
            others,
            is_utf8: encoding == "utf-8",
            library: Mutex::new(None),
            table: Mutex::new(Table::default()),
        })
    }

    /// From now on, with nothing known, for a stage that the callers of this start. `library` has the addresses of the library's
    /// `watch_look`, `watch_moves` and `watch_waits`, None where there is none.
    fn begins(&self, py: Python, library: Option<(usize, usize, usize)>) {
        let table = Table {
            outer: outer(py),
            ..Table::default()
        };
        let before = std::mem::replace(&mut *locked(&self.table), table);
        // SAFETY: the host gives the addresses of these functions, and the library stays loaded.
        *locked(&self.library) = library.map(|(look, moves, waits)| unsafe {
            Library {
                look: std::mem::transmute::<usize, LookAt>(look),
                moves: std::mem::transmute::<usize, Moves>(moves),
                waits: std::mem::transmute::<usize, Waits>(waits),
            }
        });
        self.is_on.store(true, Ordering::Relaxed);
        drop(before); // it can have the last of somebody's code, and what goes with that
    }

    /// Nothing is put down from here on. What is here stays.
    fn stops(&self) {
        self.is_on.store(false, Ordering::Relaxed);
        let outer = std::mem::take(&mut locked(&self.table).outer);
        drop(outer); // with what the calls of the host have
    }

    /// What is here, in a table of its own. Nothing is here afterwards.
    fn settled(&self, py: Python) -> Self {
        let mut table = self.with_looks();
        // That is what this thread did not open after all, and what others are about to open.
        for one in std::mem::take(&mut table.opening) {
            table.tells_late(one.path, None, one.group);
        }
        let table = std::mem::take(&mut *table);
        Self {
            is_on: AtomicBool::new(false),
            here: self.here.clone_ref(py),
            quiet: self.quiet.clone_ref(py),
            others: self.others,
            is_utf8: self.is_utf8,
            library: Mutex::new(None),
            table: Mutex::new(table),
        }
    }

    /// What Python has to put down besides what it has heard.
    fn late(&self) -> Vec<Taken> {
        std::mem::take(&mut locked(&self.table).late)
    }

    /// The places of the read that Python hears of now: whether the one where the code itself is has to become known, with its
    /// number, and those of other threads. None where all are known, or where that read is none for here.
    fn new_places(&self, py: Python) -> Option<(Option<u32>, Vec<Beside>)> {
        NEW.with_borrow(|new| {
            let (mut own, mut beside) = (None, Vec::new());
            for one in new {
                if one.way[0] != 0 {
                    own = Some(one.number);
                    continue;
                }
                let calls = one.holds.chunks_exact(2).zip(&one.lines);
                beside.push((
                    one.number,
                    calls
                        .map(|(of, line)| (of[0].clone_ref(py), of[1].clone_ref(py), *line))
                        .collect(),
                ));
            }
            (!new.is_empty()).then_some((own, beside))
        })
    }

    /// Python knows who stands behind these of the new places.
    fn knows(&self, numbers: Vec<u32>) {
        let new = NEW.with(|one| std::mem::take(&mut *one.borrow_mut()));
        let mut table = locked(&self.table);
        let (known, others): (Vec<_>, Vec<_>) = new
            .into_iter()
            .partition(|one| numbers.contains(&one.number));
        for one in known {
            table.places.insert(one.way, one.number);
            table.holds.extend(one.holds);
        }
        drop(table);
        drop(others);
    }

    /// Who stands behind a place can be another one from here on. What was put down stays.
    fn forgets_places(&self) {
        locked(&self.table).places.clear();
    }

    /// Python hears of `path`: what is known of it here, which is for Python from now on, after what is late.
    fn take(&self, path: &Bound<PyString>) -> Vec<Taken> {
        let Some(path) = text_of(path) else {
            return Vec::new();
        };
        let mut table = self.with_looks();
        self.gives_up(&mut table);
        if !table.heard.contains(path) {
            table.heard.insert(path.into());
        }
        let known = table.take(path);
        let mut found = std::mem::take(&mut table.late);
        found.extend(known);
        found
    }

    /// The same before the stage changes `path`, with all that is below it.
    fn take_below(&self, path: &Bound<PyString>) -> Vec<Taken> {
        let Some(path) = text_of(path) else {
            return Vec::new();
        };
        let mut table = self.with_looks();
        self.gives_up(&mut table);
        if !table.changed.contains(path) {
            table.heard.insert(path.into());
            table.changed.insert(path.into());
        }
        let mut found = Vec::new();
        let own = table.take(path);
        if table.above.contains(path) {
            let is_below = |folder: &str| {
                folder
                    .strip_prefix(path)
                    .is_some_and(|rest| rest.is_empty() || rest.starts_with('/'))
            };
            let folders: Vec<_> = table
                .folders
                .keys()
                .filter(|folder| is_below(folder))
                .cloned()
                .collect();
            for folder in folders {
                found.extend(table.take_where(&folder, |_| true));
            }
        }
        let found = table.told_all(found);
        let late = std::mem::take(&mut table.late);
        late.into_iter().chain(own).chain(found).collect()
    }

    /// Those of `paths` that are here.
    fn take_each(&self, paths: Vec<Bound<PyString>>) -> Vec<Taken> {
        let mut table = locked(&self.table);
        let paths = paths.iter().filter_map(text_of);
        paths.filter_map(|path| table.take(path)).collect()
    }

    /// Those that one of these groups of places read, that looked as they did only since `since`, in nanoseconds, or that had
    /// nothing in them: such a file can be told apart from none.
    fn take_of(&self, groups: HashSet<u32>, since: u64) -> Vec<Taken> {
        locked(&self.table).take_everywhere(|file| {
            file.look[3] >= since || file.look[1] == 0 || groups.contains(&file.group)
        })
    }

    /// All in this directory itself.
    fn take_in(&self, folder: &Bound<PyString>) -> Vec<Taken> {
        let Some(folder) = text_of(folder) else {
            return Vec::new();
        };
        let mut table = locked(&self.table);
        let found = table.take_where(folder, |_| true);
        table.told_all(found)
    }

    /// The directories in which something is, without what is known of them.
    fn folders(&self) -> Vec<String> {
        locked(&self.table)
            .folders
            .iter()
            .filter(|(_, files)| !files.is_empty())
            .map(|(folder, _)| String::from(&**folder))
            .collect()
    }

    /// The groups of places that read what is here, each with the numbers of its places.
    fn groups(&self) -> Vec<(u32, Vec<u32>)> {
        let table = locked(&self.table);
        let found: Set<u32> = table
            .folders
            .values()
            .flat_map(|files| files.values().map(|file| file.group))
            .collect();
        found
            .into_iter()
            .map(|group| (group, table.groups[group as usize].to_vec()))
            .collect()
    }

    /// All that is here, by directory: the names in their order with a slash between two, and for each the five numbers of its
    /// look, eight bytes for each number, the least first. Nothing is here afterwards.
    fn finish<'py>(&self, py: Python<'py>) -> PyResult<Bound<'py, PyDict>> {
        let folders = std::mem::take(&mut locked(&self.table).folders);
        let mut folders: Vec<_> = folders.into_iter().collect();
        folders.sort_unstable_by(|one, other| one.0.cmp(&other.0));
        let found = PyDict::new(py);
        for (folder, files) in folders {
            if files.is_empty() {
                continue;
            }
            let mut files: Vec<_> = files.into_iter().collect();
            files.sort_unstable_by(|one, other| one.0.cmp(&other.0));
            let (mut names, mut looks) = (
                String::new(),
                Vec::with_capacity(files.len() * size_of::<Look>()),
            );
            for (name, file) in &files {
                if !looks.is_empty() {
                    names.push('/');
                }
                names.push_str(name);
                looks.extend(file.look.iter().flat_map(|one| one.to_le_bytes()));
            }
            found.set_item(
                &*folder,
                PyTuple::new(
                    py,
                    [
                        PyString::new(py, &names).into_any(),
                        PyBytes::new(py, &looks).into_any(),
                    ],
                )?,
            )?;
        }
        Ok(found)
    }
}
