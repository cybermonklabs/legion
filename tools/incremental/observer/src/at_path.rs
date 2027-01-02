//! Each call that takes a path, with each thing that can be at a path, against each other thing that can be there later.
//!
//! That each call has a case shows only that the recorder hears of it. What it has to ask goes by what is at the path: of a link to nowhere, the
//! link and that nothing is where it leads. So here each call is made once with each of these trees of files, and the record that it leaves is
//! held against each other tree. Where the call gives something else there, the record may not hold.
//!
//! The recorder's own functions take the calls, as at a stop, and the files are real. So the truth is asked of the kernel, and nothing here
//! says which questions a call should bring.

use crate::filter::ARCH_X86_64;
use crate::guard::gettid;
use crate::looks::tests::REFUSED_BELOW;
use crate::world::{Call, World};
use crate::{Ask, Fact, Got, Settings, answer};
use libc::*;
use std::collections::{BTreeMap, BTreeSet};
use std::ffi::CString;
use std::fs;
use std::os::unix::fs::{DirBuilderExt, MetadataExt, PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::sync::LazyLock;
use std::sync::atomic::{AtomicUsize, Ordering::Relaxed};

/// What is at a name.
#[derive(Clone, Copy, Debug)]
enum Is {
    File(&'static str, u32),
    Dir(u32),
    Link(&'static str),
}

use Is::{Dir, File, Link};

/// What keeps the files from being read, beside their rights.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Rule {
    None,
    /// Each read of the recorder is refused. The program itself is not, so this is for calls that read nothing.
    Planted,
    /// A rule of the kernel for the thread (Landlock), and so for the program and the recorder. Nobody in there can say what a file holds,
    /// so this is for calls that change nothing.
    Landlock,
}

/// The names below the root, each directory before what is in it. The empty name is the root itself.
type Tree = &'static [(&'static str, Is)];

/// Two programs of one size, so that a start says which one was there and a look does not.
const ONE: &str = "#!/bin/true \n";
const TWO: &str = "#!/bin/false\n";

/// What can be at `p`, and what can be on the way to `m/p`.
static TREES: LazyLock<[Vec<Tree>; 2]> = LazyLock::new(|| {
    let (at, on_the_way) = include_str!("at_path.txt").split_once("\n[m/p]\n").expect("both lists");
    let (_, at) = at.split_once("\n[p]\n").expect("the first list");
    let trees = |list: &'static str| {
        let lines = list.lines().filter(|line| !line.is_empty() && !line.starts_with('#'));
        lines.map(|line| &*line.split("; ").filter_map(is).collect::<Vec<_>>().leak()).collect::<Vec<Tree>>()
    };
    let all = [trees(at), trees(on_the_way)];
    assert!(all[0].len() > 40 && all[1].len() > 20, "{} and {} trees", all[0].len(), all[1].len());
    all
});

/// One name of a tree, as the list has it.
fn is(text: &'static str) -> Option<(&'static str, Is)> {
    let rights = |mode: &str| u32::from_str_radix(mode, 8).expect("its rights");
    let words: Vec<_> = text.split(' ').collect();
    let is = match words[..] {
        ["nothing"] => return None,
        [_, "dir", mode] => Dir(rights(mode)),
        [_, "link", to] => Link(to),
        [_, "file", mode, "one"] => File(ONE, rights(mode)),
        [_, "file", mode, "two"] => File(TWO, rights(mode)),
        [_, "file", mode, "empty"] => File("", rights(mode)),
        _ => panic!("{text:?} is no name of a tree"),
    };
    Some((words[0].trim_start_matches('.'), is))
}

/// In each tree, for the calls with two paths: a file and an empty directory that go to the path.
const ALWAYS: Tree = &[("o", File("own", 0o644)), ("e", Dir(0o755))];

/// What a call can get, each at a place that stays while the program runs.
struct Places {
    root: PathBuf,
    path: CString,
    /// A name at which nothing is.
    new: CString,
    file: CString,
    dir: CString,
    text: CString,
    says: Vec<u8>,
    how: [[u64; 3]; 3],
    times: [u64; 4],
    /// The user and the group to which all is given that is theirs already.
    owner: [u32; 2],
    words: [*const c_char; 2],
    address: sockaddr_un,
    /// Two messages to that address: one alone, and one in a row of them.
    message: msghdr,
    row: mmsghdr,
    /// A socket for a stream, one for single messages, and one that hears of changes.
    sockets: [i32; 2],
    hears: i32,
    rule: Rule,
}

fn text(path: impl AsRef<Path>) -> CString {
    CString::new(path.as_ref().as_os_str().as_encoded_bytes()).unwrap()
}

/// A path as [`Path::join`] does not leave it: with what it ends in.
fn below(root: &Path, name: &str) -> CString {
    CString::new(format!("{}/{name}", root.display())).unwrap()
}

const HERE: u64 = AT_FDCWD as u64;

type Args = fn(&Places) -> [u64; 6];

macro_rules! calls {
    ($($name:literal $nr:ident |$at:pat_param| [$($arg:expr),*];)*) => {
        &[$(Makes { name: $name, call: stringify!($nr), nr: $nr, args: |$at: &Places| {
            let mut all = [0; 6];
            let some: &[u64] = &[$($arg as u64),*];
            all[..some.len()].copy_from_slice(some);
            all
        } }),*]
    };
}

/// One call, with its arguments.
struct Makes {
    name: &'static str,
    call: &'static str,
    nr: c_long,
    args: Args,
}

/// Each call of the recorder's table that takes a path, in each form in which it asks for something else.
#[rustfmt::skip]
const CALLS: &[Makes] = calls! {
    "access F_OK" SYS_access |at| [at.path.as_ptr(), F_OK];
    "access R_OK" SYS_access |at| [at.path.as_ptr(), R_OK];
    "access W_OK" SYS_access |at| [at.path.as_ptr(), W_OK];
    "access X_OK" SYS_access |at| [at.path.as_ptr(), X_OK];
    "access R_OK | W_OK" SYS_access |at| [at.path.as_ptr(), R_OK | W_OK];
    "faccessat F_OK" SYS_faccessat |at| [HERE, at.path.as_ptr(), F_OK];
    "faccessat W_OK" SYS_faccessat |at| [HERE, at.path.as_ptr(), W_OK];
    "faccessat2 F_OK" SYS_faccessat2 |at| [HERE, at.path.as_ptr(), F_OK, 0];
    "faccessat2 X_OK" SYS_faccessat2 |at| [HERE, at.path.as_ptr(), X_OK, AT_EACCESS];
    "faccessat2 F_OK, not through" SYS_faccessat2 |at| [HERE, at.path.as_ptr(), F_OK, AT_SYMLINK_NOFOLLOW];
    "faccessat2 W_OK, not through" SYS_faccessat2 |at| [HERE, at.path.as_ptr(), W_OK, AT_SYMLINK_NOFOLLOW];
    "stat" SYS_stat |at| [at.path.as_ptr(), at.says.as_ptr()];
    "lstat" SYS_lstat |at| [at.path.as_ptr(), at.says.as_ptr()];
    "newfstatat" SYS_newfstatat |at| [HERE, at.path.as_ptr(), at.says.as_ptr(), 0];
    "newfstatat, not through" SYS_newfstatat |at| [HERE, at.path.as_ptr(), at.says.as_ptr(), AT_SYMLINK_NOFOLLOW];
    "statx" SYS_statx |at| [HERE, at.path.as_ptr(), 0, STATX_BASIC_STATS, at.says.as_ptr()];
    "statx, not through" SYS_statx |at| [HERE, at.path.as_ptr(), AT_SYMLINK_NOFOLLOW, STATX_BASIC_STATS, at.says.as_ptr()];
    "readlink" SYS_readlink |at| [at.path.as_ptr(), at.says.as_ptr(), at.says.len()];
    "readlinkat" SYS_readlinkat |at| [HERE, at.path.as_ptr(), at.says.as_ptr(), at.says.len()];
    "statfs" SYS_statfs |at| [at.path.as_ptr(), at.says.as_ptr()];
    "getxattr of the system" SYS_getxattr |at| [at.path.as_ptr(), c"security.t".as_ptr(), at.says.as_ptr(), 9];
    "getxattr" SYS_getxattr |at| [at.path.as_ptr(), at.text.as_ptr(), at.says.as_ptr(), 9];
    "lgetxattr" SYS_lgetxattr |at| [at.path.as_ptr(), at.text.as_ptr(), at.says.as_ptr(), 9];
    "listxattr" SYS_listxattr |at| [at.path.as_ptr(), at.says.as_ptr(), 99];
    "llistxattr" SYS_llistxattr |at| [at.path.as_ptr(), at.says.as_ptr(), 99];
    "inotify_add_watch" SYS_inotify_add_watch |at| [at.hears, at.path.as_ptr(), IN_ATTRIB];
    "inotify_add_watch, not through" SYS_inotify_add_watch |at| [at.hears, at.path.as_ptr(), IN_ATTRIB | IN_DONT_FOLLOW];
    "inotify_add_watch, a directory" SYS_inotify_add_watch |at| [at.hears, at.path.as_ptr(), IN_ATTRIB | IN_ONLYDIR];
    "chdir" SYS_chdir |at| [at.path.as_ptr()];
    "open to read" SYS_open |at| [at.path.as_ptr(), O_RDONLY];
    "open to write" SYS_open |at| [at.path.as_ptr(), O_WRONLY];
    "open to read and write" SYS_open |at| [at.path.as_ptr(), O_RDWR];
    "open to append" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_APPEND];
    "open, empty" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_TRUNC];
    "open, make" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_CREAT, 0o644];
    "open, make to read" SYS_open |at| [at.path.as_ptr(), O_RDONLY | O_CREAT, 0o644];
    "open, make and empty" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_CREAT | O_TRUNC, 0o644];
    "open, new" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_CREAT | O_EXCL, 0o644];
    "open, not through" SYS_open |at| [at.path.as_ptr(), O_RDONLY | O_NOFOLLOW];
    "open, make, not through" SYS_open |at| [at.path.as_ptr(), O_WRONLY | O_CREAT | O_NOFOLLOW, 0o644];
    "open, the place" SYS_open |at| [at.path.as_ptr(), O_PATH];
    "open, the place, not through" SYS_open |at| [at.path.as_ptr(), O_PATH | O_NOFOLLOW];
    "open, a directory" SYS_open |at| [at.path.as_ptr(), O_RDONLY | O_DIRECTORY];
    "open, no name" SYS_open |at| [at.path.as_ptr(), O_RDWR | O_TMPFILE, 0o644];
    "creat" SYS_creat |at| [at.path.as_ptr(), 0o644];
    "openat to read" SYS_openat |at| [HERE, at.path.as_ptr(), O_RDONLY];
    "openat, make and empty" SYS_openat |at| [HERE, at.path.as_ptr(), O_WRONLY | O_CREAT | O_TRUNC, 0o644];
    "openat2 to read" SYS_openat2 |at| [HERE, at.path.as_ptr(), at.how[0].as_ptr(), 24];
    "openat2 with no link" SYS_openat2 |at| [HERE, at.path.as_ptr(), at.how[1].as_ptr(), 24];
    "openat2, make" SYS_openat2 |at| [HERE, at.path.as_ptr(), at.how[2].as_ptr(), 24];
    "execve" SYS_execve |at| [at.path.as_ptr(), at.words.as_ptr(), &raw const at.words[1]];
    "execveat" SYS_execveat |at| [HERE, at.path.as_ptr(), at.words.as_ptr(), &raw const at.words[1], 0];
    "execveat, not through" SYS_execveat |at| [HERE, at.path.as_ptr(), at.words.as_ptr(), &raw const at.words[1], AT_SYMLINK_NOFOLLOW];
    "mkdir" SYS_mkdir |at| [at.path.as_ptr(), 0o755];
    "mkdirat" SYS_mkdirat |at| [HERE, at.path.as_ptr(), 0o755];
    "mknod" SYS_mknod |at| [at.path.as_ptr(), S_IFREG | 0o644, 0];
    "mknodat" SYS_mknodat |at| [HERE, at.path.as_ptr(), S_IFIFO | 0o644, 0];
    "symlink there" SYS_symlink |at| [at.text.as_ptr(), at.path.as_ptr()];
    "symlink to t there" SYS_symlink |at| [c"t".as_ptr(), at.path.as_ptr()];
    "symlinkat there" SYS_symlinkat |at| [at.text.as_ptr(), HERE, at.path.as_ptr()];
    "link of it" SYS_link |at| [at.path.as_ptr(), at.new.as_ptr()];
    "link there" SYS_link |at| [at.file.as_ptr(), at.path.as_ptr()];
    "linkat of it" SYS_linkat |at| [HERE, at.path.as_ptr(), HERE, at.new.as_ptr(), 0];
    "linkat of it, through" SYS_linkat |at| [HERE, at.path.as_ptr(), HERE, at.new.as_ptr(), AT_SYMLINK_FOLLOW];
    "linkat there" SYS_linkat |at| [HERE, at.file.as_ptr(), HERE, at.path.as_ptr(), 0];
    "rename of it" SYS_rename |at| [at.path.as_ptr(), at.new.as_ptr()];
    "rename of a file there" SYS_rename |at| [at.file.as_ptr(), at.path.as_ptr()];
    "rename of a directory there" SYS_rename |at| [at.dir.as_ptr(), at.path.as_ptr()];
    "renameat of it" SYS_renameat |at| [HERE, at.path.as_ptr(), HERE, at.new.as_ptr()];
    "renameat of a file there" SYS_renameat |at| [HERE, at.file.as_ptr(), HERE, at.path.as_ptr()];
    "renameat2 of a file there, where nothing is" SYS_renameat2 |at| [HERE, at.file.as_ptr(), HERE, at.path.as_ptr(), RENAME_NOREPLACE];
    "renameat2 of both" SYS_renameat2 |at| [HERE, at.file.as_ptr(), HERE, at.path.as_ptr(), RENAME_EXCHANGE];
    "unlink" SYS_unlink |at| [at.path.as_ptr()];
    "rmdir" SYS_rmdir |at| [at.path.as_ptr()];
    "unlinkat" SYS_unlinkat |at| [HERE, at.path.as_ptr(), 0];
    "unlinkat, a directory" SYS_unlinkat |at| [HERE, at.path.as_ptr(), AT_REMOVEDIR];
    "chmod" SYS_chmod |at| [at.path.as_ptr(), 0o700];
    "fchmodat" SYS_fchmodat |at| [HERE, at.path.as_ptr(), 0o700];
    "fchmodat2" SYS_fchmodat2 |at| [HERE, at.path.as_ptr(), 0o700, 0];
    "fchmodat2, not through" SYS_fchmodat2 |at| [HERE, at.path.as_ptr(), 0o700, AT_SYMLINK_NOFOLLOW];
    "chown" SYS_chown |at| [at.path.as_ptr(), at.owner[0], at.owner[1]];
    "lchown" SYS_lchown |at| [at.path.as_ptr(), at.owner[0], at.owner[1]];
    "fchownat" SYS_fchownat |at| [HERE, at.path.as_ptr(), at.owner[0], at.owner[1], 0];
    "fchownat, not through" SYS_fchownat |at| [HERE, at.path.as_ptr(), at.owner[0], at.owner[1], AT_SYMLINK_NOFOLLOW];
    "truncate" SYS_truncate |at| [at.path.as_ptr(), 7];
    "setxattr" SYS_setxattr |at| [at.path.as_ptr(), at.text.as_ptr(), at.says.as_ptr(), 1, 0];
    "lsetxattr" SYS_lsetxattr |at| [at.path.as_ptr(), at.text.as_ptr(), at.says.as_ptr(), 1, 0];
    "removexattr" SYS_removexattr |at| [at.path.as_ptr(), at.text.as_ptr()];
    "lremovexattr" SYS_lremovexattr |at| [at.path.as_ptr(), at.text.as_ptr()];
    "utime" SYS_utime |at| [at.path.as_ptr(), at.times.as_ptr()];
    "utimes" SYS_utimes |at| [at.path.as_ptr(), at.times.as_ptr()];
    "futimesat" SYS_futimesat |at| [HERE, at.path.as_ptr(), at.times.as_ptr()];
    "utimensat" SYS_utimensat |at| [HERE, at.path.as_ptr(), at.times.as_ptr(), 0];
    "utimensat, now" SYS_utimensat |at| [HERE, at.path.as_ptr(), 0, 0];
    "utimensat, not through" SYS_utimensat |at| [HERE, at.path.as_ptr(), at.times.as_ptr(), AT_SYMLINK_NOFOLLOW];
    "bind" SYS_bind |at| [at.sockets[0], &raw const at.address, size_of::<sockaddr_un>()];
    "connect" SYS_connect |at| [at.sockets[0], &raw const at.address, size_of::<sockaddr_un>()];
    "sendto" SYS_sendto |at| [at.sockets[1], at.text.as_ptr(), 1, MSG_NOSIGNAL, &raw const at.address, size_of::<sockaddr_un>()];
    "sendmsg" SYS_sendmsg |at| [at.sockets[1], &raw const at.message, MSG_NOSIGNAL];
    "sendmmsg" SYS_sendmmsg |at| [at.sockets[1], &raw const at.row, 1, MSG_NOSIGNAL];
};

/// What can come before a call in the same program, so that the recorder has asked something of the path by then, or the program itself has
/// put something there or taken it away.
const BEFORE: &[&str] = &[
    "lstat",
    "stat",
    "access F_OK",
    "access W_OK",
    "open to read",
    "readlink",
    "chdir",
    "open, make",
    "open, empty",
    "symlink to t there",
    "link there",
    "rename of a file there",
    "rename of it",
    "unlink",
    "mkdir",
    "chmod",
];

/// The programs of two calls in which a fault was found that no call alone has. Each run takes them.
const FOUND: &[[&str; 2]] =
    &[["access F_OK", "lstat"], ["access W_OK", "lstat"], ["access F_OK", "open, the place, not through"]];

/// These leave no record that can be kept, whatever is at the path. So the test makes none of them.
#[rustfmt::skip]
const NEVER_KEPT: &[c_long] = &[
    SYS_mount, SYS_umount2, SYS_pivot_root, SYS_chroot, SYS_move_mount, SYS_acct, SYS_quotactl, SYS_swapon, SYS_swapoff, SYS_uselib,
    SYS_name_to_handle_at, SYS_open_by_handle_at, SYS_open_tree, SYS_fspick, SYS_mount_setattr, SYS_fanotify_mark, SYS_bpf, SYS_mq_open,
    463, 464, 465, 466, 467, 468, 469, // setxattrat to file_setattr
];

/// What is at the names that a program uses, as whoever comes after it finds it there. Where a link leads the program to another file, it has
/// changed that one for whoever asks for this name.
type State = BTreeMap<String, There>;

/// What is at one name. Of its rights it is only whether it runs: every record says that it holds no others ([`crate::NEVER_SEEN`]).
#[derive(Clone, Debug, PartialEq)]
struct There {
    /// Where a link points that is there.
    link: Option<String>,
    /// What is where the name leads, with what a file says.
    end: Option<(String, String)>,
}

impl There {
    /// What a call puts there that puts this there. What a link leads to was there before.
    fn itself(mut self) -> Self {
        self.end = self.end.filter(|_| self.link.is_none());
        self
    }
}

fn put(root: &Path, tree: Tree) {
    clear(root);
    let all = || tree.iter().chain(ALWAYS);
    for (name, is) in all().filter(|(name, _)| !name.is_empty()) {
        let at = root.join(name);
        match is {
            File(says, _) => fs::write(&at, says).unwrap(),
            Dir(_) => fs::DirBuilder::new().mode(0o755).create(&at).unwrap(),
            Link(to) => symlink(to, &at).unwrap(),
        }
    }
    for (name, is) in all().collect::<Vec<_>>().into_iter().rev() {
        if let File(_, mode) | Dir(mode) = is {
            fs::set_permissions(root.join(name), PermissionsExt::from_mode(*mode)).unwrap();
        }
    }
}

/// Takes all away that is below this.
fn clear(root: &Path) {
    fs::set_permissions(root, PermissionsExt::from_mode(0o755)).unwrap();
    for entry in fs::read_dir(root).unwrap().map(Result::unwrap) {
        if entry.file_type().unwrap().is_dir() {
            clear(&entry.path());
            fs::remove_dir(entry.path()).unwrap();
        } else {
            fs::remove_file(entry.path()).unwrap();
        }
    }
}

/// What is at these names now. It gives each thing the rights to look, and so comes last.
fn state(root: &Path, names: &[&str]) -> State {
    /// The rights that each thing had, by its number.
    fn opens(at: &Path, rights: &mut BTreeMap<u64, u32>) {
        let there = fs::symlink_metadata(at).unwrap();
        if there.is_symlink() || rights.insert(there.ino(), there.mode() & 0o777).is_some() {
            return;
        }
        fs::set_permissions(at, PermissionsExt::from_mode(0o755)).unwrap();
        if there.is_dir() {
            fs::read_dir(at).unwrap().for_each(|entry| opens(&entry.unwrap().path(), rights));
        }
    }
    fn walk(at: &Path, name: &str, rights: &BTreeMap<u64, u32>, all: &mut State) {
        let Ok(itself) = fs::symlink_metadata(at) else { return };
        let link = fs::read_link(at).ok().map(|to| to.display().to_string());
        let end = fs::metadata(at).ok().map(|there| {
            let mode = there.mode() & S_IFMT | rights[&there.ino()];
            (kind(mode, there.len()), if there.is_file() { fs::read_to_string(at).unwrap() } else { String::new() })
        });
        all.insert(name.to_owned(), There { link, end });
        if itself.is_dir() {
            for entry in fs::read_dir(at).unwrap().map(Result::unwrap) {
                walk(&entry.path(), &format!("{name}/{}", entry.file_name().display()), rights, all);
            }
        }
    }
    let (mut rights, mut all) = (BTreeMap::new(), State::new());
    opens(root, &mut rights);
    names.iter().for_each(|name| walk(&root.join(name), name, &rights, &mut all));
    all
}

/// What the kernel gives for a call, or the error below zero.
fn gave(result: c_long) -> i64 {
    if result < 0 { -i64::from(std::io::Error::last_os_error().raw_os_error().unwrap()) } else { result }
}

fn kind(mode: u32, size: u64) -> String {
    match mode & S_IFMT {
        S_IFREG => format!("a file of {size}{}", if answer::runs(mode) { ", runs" } else { "" }),
        S_IFDIR => "a directory".to_owned(),
        S_IFLNK => "a link".to_owned(),
        other => format!("{other:o}"),
    }
}

impl Places {
    fn new(root: &Path, rule: Rule) -> Self {
        // SAFETY: all of these may be zero.
        let (address, message, row) = unsafe { std::mem::zeroed() };
        let read = O_RDONLY as u64;
        let make = (O_WRONLY | O_CREAT) as u64;
        Self {
            root: root.to_owned(),
            path: CString::default(),
            new: below(root, "new"),
            file: below(root, "o"),
            dir: below(root, "e"),
            text: text("user.t"),
            says: vec![0; 4096],
            how: [[read, 0, 0], [read, 0, RESOLVE_NO_SYMLINKS], [make, 0o644, 0]],
            times: [1_000_000_000, 0, 1_000_000_000, 0],
            owner: unsafe { [geteuid(), getegid()] },
            words: [c"p".as_ptr(), std::ptr::null()],
            address,
            message,
            row,
            sockets: [-1; 2],
            hears: unsafe { inotify_init1(IN_CLOEXEC) },
            rule,
        }
    }

    /// See [`state`]. Where nobody can read, nothing says what the files hold, and nothing changes them.
    fn state(&self, names: &[&str]) -> State {
        if self.rule == Rule::Landlock { State::new() } else { state(&self.root, names) }
    }

    /// The next program asks for this path.
    fn asks_for(&mut self, name: &str) {
        self.path = below(&self.root, name);
        self.address.sun_family = AF_UNIX as u16;
        self.address.sun_path = [0; 108];
        let bytes = self.path.as_bytes();
        assert!(bytes.len() < 108, "{:?}", self.path);
        self.address.sun_path.iter_mut().zip(bytes).for_each(|(to, from)| *to = *from as c_char);
        self.message.msg_name = (&raw mut self.address).cast();
        self.message.msg_namelen = size_of::<sockaddr_un>() as u32;
        self.row.msg_hdr = self.message;
        for (socket, kind) in self.sockets.iter_mut().zip([SOCK_STREAM, SOCK_DGRAM]) {
            unsafe {
                close(*socket);
                *socket = libc::socket(AF_UNIX, kind | SOCK_CLOEXEC, 0);
            }
        }
    }

    /// The kernel makes the call. Gives its answer and what the program learns by that.
    fn makes(&mut self, makes: &Makes, [a, b, c, d, e, f]: [u64; 6]) -> (i64, String) {
        let call = || unsafe { syscall(makes.nr, a, b, c, d, e, f) };
        if matches!(makes.nr, SYS_execve | SYS_execveat) {
            return (0, starts(call));
        }
        self.says.fill(0);
        let gave = gave(call());
        if gave < 0 {
            return (gave, std::io::Error::from_raw_os_error(-gave as i32).to_string());
        }
        // SAFETY: the kernel wrote it there.
        let stat = || unsafe { self.says.as_ptr().cast::<stat64>().read_unaligned() };
        let says = match makes.nr {
            SYS_stat | SYS_lstat | SYS_newfstatat => kind(stat().st_mode, stat().st_size as u64),
            SYS_statx => {
                let there = unsafe { self.says.as_ptr().cast::<statx>().read_unaligned() };
                kind(there.stx_mode.into(), there.stx_size)
            }
            SYS_readlink | SYS_readlinkat => String::from_utf8_lossy(&self.says[..gave as usize]).into_owned(),
            SYS_open | SYS_openat | SYS_openat2 | SYS_creat => uses(gave as i32),
            SYS_inotify_add_watch => {
                unsafe { inotify_rm_watch(self.hears, gave as i32) };
                "it hears".to_owned()
            }
            SYS_chdir => {
                assert_eq!(unsafe { libc::chdir(c"/".as_ptr()) }, 0);
                "it is there".to_owned()
            }
            _ => gave.to_string(),
        };
        (gave, says)
    }
}

/// What the program does with what it opened: it reads that, and it writes to it.
fn uses(fd: i32) -> String {
    let mut there: stat64 = unsafe { std::mem::zeroed() };
    assert_eq!(unsafe { fstat64(fd, &raw mut there) }, 0);
    let (how, mut says) = (unsafe { fcntl(fd, F_GETFL) }, kind(there.st_mode, there.st_size as u64));
    if there.st_mode & S_IFMT == S_IFREG && how & O_PATH == 0 {
        if how & O_ACCMODE != O_WRONLY {
            let mut text = [0_u8; 99];
            let got = unsafe { pread64(fd, text.as_mut_ptr().cast(), text.len(), 0) };
            says += &format!(", and it says {:?}", String::from_utf8_lossy(&text[..got as usize]));
        }
        if how & O_ACCMODE != O_RDONLY {
            assert_eq!(unsafe { libc::write(fd, c"new".as_ptr().cast(), 3) }, 3);
        }
    }
    unsafe { close(fd) };
    says
}

/// What becomes of a process that makes this call to start a program.
fn starts(call: impl Fn() -> c_long) -> String {
    const FAILED: i32 = 64;
    // The child has all that is open here until it starts the other program, so also what another test closes meanwhile.
    let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
    loop {
        // SAFETY: the child makes only calls of the kernel.
        let child = unsafe { fork() };
        if child == 0 {
            unsafe {
                call();
                _exit(FAILED + *__errno_location());
            }
        }
        let mut status = 0;
        assert_eq!(unsafe { waitpid(child, &raw mut status, 0) }, child);
        let code = WEXITSTATUS(status);
        // A child of another thread has each file open to write for a moment that this process has.
        if code != FAILED + ETXTBSY {
            return if code < FAILED { format!("ended with {code}") } else { format!("no start: {}", code - FAILED) };
        }
    }
}

/// The names that a program uses which asks for this path.
fn names_of(path: &str) -> [&str; 4] {
    [path.trim_end_matches('/'), "new", "o", "e"]
}

/// What a program gave with one of the trees.
struct Run {
    learned: Vec<String>,
    /// What is otherwise after it than before, or gone, and whether the name itself is another one and not only what it leads to.
    did: BTreeMap<String, (Option<There>, bool)>,
    after: State,
    facts: Vec<Fact>,
    gaps: Vec<String>,
    /// Whether the record held right after the program.
    held: bool,
}

/// Whether this call changes nothing, as its name says.
fn only_looks(makes: &Makes) -> bool {
    const LOOKS: [&str; 9] =
        ["access", "faccessat", "stat", "lstat", "newfstatat", "readlink", "inotify", "chdir", "openat2 with"];
    let is_attribute =
        ["getxattr", "lgetxattr", "listxattr", "llistxattr"].contains(&makes.name.split(' ').next().unwrap());
    let opens =
        ["open to read", "open, not through", "open, the place", "open, the place, not through", "open, a directory"];
    let others = ["openat to read", "openat2 to read"];
    LOOKS.iter().any(|name| makes.name.starts_with(name))
        || is_attribute
        || opens.contains(&makes.name)
        || others.contains(&makes.name)
}

/// Whether this call reads what a file holds, or starts it.
fn reads(makes: &Makes) -> bool {
    makes.name.starts_with("open") || makes.name.starts_with("exec")
}

fn run(at: &mut Places, program: &[&Makes], tree: Tree, path: &str) -> Run {
    put(&at.root, tree);
    let names = names_of(path);
    let before = at.state(&names);
    put(&at.root, tree);
    at.asks_for(path);
    let tid = gettid();
    let world = World::new(Settings { root: at.root.clone(), ..Settings::default() }, &[], String::new());
    let mut learned = Vec::new();
    for makes in program {
        let args = (makes.args)(at);
        let call = Call { tid, nr: makes.nr as i32, arch: ARCH_X86_64, args };
        world.take(&call);
        let (asks, does) = (world.awaits(tid, call.nr), world.doings.number());
        let (gave, says) = at.makes(makes, args);
        if let Some(asks) = asks {
            world.ended(&asks, Some(gave));
        }
        does.into_iter().for_each(|number| world.doings.ends(number, &call, true));
        learned.push(says);
    }
    let seen = world.seen_of(None, &[], &[]);
    let facts: Vec<_> = seen.asked.into_iter().chain(seen.shared.into_iter().flat_map(|(_, facts)| facts)).collect();
    let held = facts.iter().all(|(ask, got)| here(&at.root, ask).is_none_or(|ask| answer::now(&ask) == *got));
    let after = at.state(&names);
    let names: BTreeSet<_> = before.keys().chain(after.keys()).collect();
    let did = names.into_iter().filter(|name| before.get(*name) != after.get(*name)).map(|name| {
        let (was, is) = (before.get(name), after.get(name).cloned());
        let is_itself = was.zip(is.as_ref()).is_none_or(|(was, is)| was.link != is.link);
        (name.clone(), (if is_itself { is.map(There::itself) } else { is }, is_itself))
    });
    let did = did.collect();
    Run { learned, did, after, facts, gaps: seen.gaps, held }
}

impl Run {
    /// Whether the same program gives and does the same with another tree, where it gave `other`: what is there after it is what was there
    /// before it, with what this one did.
    fn is_as(&self, other: &Run, before: &State) -> bool {
        let (mut after, mut others) = (before.clone(), other.after.clone());
        for (name, (is, is_itself)) in &self.did {
            match is {
                // Through a link that is there it changed what that leads to.
                Some(is) if !is_itself => {
                    let link = before.get(name).and_then(|was| was.link.clone());
                    after.insert(name.clone(), There { link, end: is.end.clone() })
                }
                Some(is) => after.insert(name.clone(), is.clone()),
                None => after.remove(name),
            };
            if *is_itself && let Some(there) = others.remove(name) {
                others.insert(name.clone(), there.itself());
            }
        }
        self.learned == other.learned && after == others
    }
}

/// The question with its whole path, where it is one about what is below the root. The record names that from there.
fn here(root: &Path, ask: &Ask) -> Option<Ask> {
    let at = |path: &str| match path {
        "." => Some(root.display().to_string()), // also where nobody may go into it
        _ => (!path.starts_with('/')).then(|| root.join(path).display().to_string()),
    };
    Some(match ask {
        Ask::File(path) => Ask::File(at(path)?),
        Ask::Link(path) => Ask::Link(at(path)?),
        Ask::Dir(path, without) => Ask::Dir(at(path)?, without.clone()),
        Ask::Others(path, own) => Ask::Others(at(path)?, own.clone()),
        Ask::May(path, what) => Ask::May(at(path)?, what.clone()),
        Ask::Variable(_) | Ask::Host(_) | Ask::Place(_) | Ask::Told(..) => return None,
    })
}

/// Whether the tree has something that its rights let nobody read.
fn has_unread(tree: Tree) -> bool {
    tree.iter().any(|(_, is)| matches!(is, File(_, mode) | Dir(mode) if mode & 0o400 == 0))
}

/// Whether the program let itself read a directory that nobody may read at its start. So nobody can say there that it still has the same
/// names in it, and the program runs again.
fn gave_itself_the_right(program: &[&Makes], tree: Tree) -> bool {
    program[0].nr == SYS_chmod && tree.iter().any(|(_, is)| matches!(is, Dir(0)))
}

/// What all runs gave.
#[derive(Default)]
struct Sums {
    /// The runs, those with a whole record, the pairs of trees for those, and the pairs of which the kernel says that the call gives
    /// something else.
    counts: [usize; 4],
    /// By the last call of the program.
    wrong: BTreeMap<&'static str, Vec<String>>,
    /// Records that do not hold with the same tree.
    at_once: Vec<String>,
    /// The programs of one call with a whole record somewhere, and how many pairs are refused though the call gives the same.
    whole: BTreeSet<&'static str>,
    needless: BTreeMap<&'static str, usize>,
}

impl Sums {
    fn and(mut self, other: Self) -> Self {
        self.counts.iter_mut().zip(other.counts).for_each(|(sum, more)| *sum += more);
        other.wrong.into_iter().for_each(|(name, more)| self.wrong.entry(name).or_default().extend(more));
        self.at_once.extend(other.at_once);
        self.whole.extend(other.whole);
        other.needless.into_iter().for_each(|(name, more)| *self.needless.entry(name).or_default() += more);
        self
    }

    /// Runs this program once with each tree, and holds the record of each one against all of them.
    fn goes(&mut self, at: &mut Places, program: &[&Makes], trees: &[Tree], path: &str, own: &BTreeSet<String>) {
        let names: Vec<_> = program.iter().map(|makes| makes.name).collect();
        let runs: Vec<Run> = trees.iter().map(|tree| run(at, program, tree, path)).collect();
        let (last, only_look) = (*names.last().unwrap(), program.iter().all(|makes| only_looks(makes)));
        let is_whole = |run: &Run| run.gaps.iter().all(|gap| own.contains(gap));
        self.counts[0] += runs.len();
        self.counts[1] += runs.iter().filter(|run| is_whole(run)).count();
        if program.len() == 1 && runs.iter().any(is_whole) {
            self.whole.insert(last);
        }
        for (then, tree) in runs.iter().zip(trees) {
            put(&at.root, tree);
            let mut now: BTreeMap<String, Got> = BTreeMap::new();
            let mut holds = |(ask, got): &Fact| {
                let Some(ask) = here(&at.root, ask) else { return true };
                now.entry(format!("{ask:?}")).or_insert_with(|| answer::now(&ask)) == got
            };
            let hold: Vec<bool> = runs.iter().map(|run| is_whole(run) && run.facts.iter().all(&mut holds)).collect();
            let before = at.state(&names_of(path));
            for ((run, had), holds) in runs.iter().zip(trees).zip(hold) {
                if !is_whole(run) {
                    continue;
                }
                let is_same = run.is_as(then, &before);
                self.counts[2] += 1;
                self.counts[3] += usize::from(!is_same);
                // A file that may not be read is in the record by its stamp, so the same one made anew is another one.
                let is_to_hold_again =
                    at.rule == Rule::None && !has_unread(had) && !gave_itself_the_right(program, had);
                let says = || format!("{names:?} of {path:?} with {had:?}: {:?}, {:?}", run.learned, run.did);
                if holds && !is_same {
                    let then = format!("holds with {tree:?}: {:?}, {:?}", then.learned, then.did);
                    self.wrong.entry(last).or_default().push(format!("{}\n      {then}", says()));
                } else if std::ptr::eq(run, then) && !(if is_to_hold_again { holds } else { run.held || !only_look }) {
                    self.at_once.push(format!("{}: {:?}", says(), run.facts));
                } else if !holds && is_same {
                    *self.needless.entry(last).or_default() += 1;
                }
            }
        }
    }
}

/// `AT_PATH_PART=2/8` is a run of its own: every eighth program of each test, from the second one on.
fn part() -> Option<[usize; 2]> {
    let part = std::env::var("AT_PATH_PART").ok()?;
    Some([0, 1].map(|n| part.split('/').nth(n).unwrap().parse().unwrap()))
}

/// The calls of the kernel for a rule of a thread of its own, which `libc` has no name for, and the right to read a file.
const LANDLOCK: [c_long; 3] = [444, 445, 446];
const READ_FILE: u64 = 1 << 2;

fn has_landlock() -> bool {
    unsafe { syscall(LANDLOCK[0], 0, 0, 1) > 0 }
}

/// From now on the kernel lets this thread read no file that is in the same directory of the root as this one.
fn is_kept_from_reading(root: &Path) {
    #[repr(C, packed)]
    struct Below {
        may: u64,
        dir: i32,
    }
    let what = READ_FILE;
    // SAFETY: each is as the kernel has it.
    unsafe {
        let rules = syscall(LANDLOCK[0], &raw const what, 8, 0);
        assert!(rules >= 0, "{}", std::io::Error::last_os_error());
        for entry in fs::read_dir("/").unwrap().map(|entry| entry.unwrap().path()).filter(|at| !root.starts_with(at)) {
            let dir = open(text(&entry).as_ptr(), O_PATH | O_CLOEXEC);
            let below = Below { may: READ_FILE, dir };
            // A link leads to another one of these, and one that cannot be opened is none that the recorder reads.
            syscall(LANDLOCK[1], rules, 1, &raw const below, 0);
            close(dir);
        }
        assert_eq!(prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0), 0);
        assert_eq!(syscall(LANDLOCK[2], rules, 0), 0, "{}", std::io::Error::last_os_error());
        close(rules as i32);
    }
}

/// Goes through every `step`-th of these programs at each of the places, many at once, or through those of a [`part`].
fn goes_through(programs: &[Vec<&'static Makes>], step: usize, rule: Rule) -> Sums {
    static ROOTS: AtomicUsize = AtomicUsize::new(0);
    let (next, [first, step]) = (AtomicUsize::new(0), part().unwrap_or([1, step]));
    let one = || {
        // Its own directory and its own mask for rights, so that this is no other test's.
        assert_eq!(unsafe { unshare(CLONE_FS) }, 0);
        unsafe { umask(0) };
        let root = std::env::temp_dir().canonicalize().unwrap();
        let root = root.join(format!("at-{}-{}", std::process::id(), ROOTS.fetch_add(1, Relaxed)));
        fs::create_dir(&root).unwrap();
        match rule {
            Rule::None => {}
            Rule::Planted => REFUSED_BELOW.lock().unwrap().push(below(&root, "").into_bytes()),
            Rule::Landlock => is_kept_from_reading(&root),
        }
        let (mut at, mut sums) = (Places::new(&root, rule), Sums::default());
        // What a record says of this process itself, whatever it asks.
        let own = run(&mut at, &[], &[], "p").gaps.into_iter().collect();
        loop {
            let number = first - 1 + step * next.fetch_add(1, Relaxed);
            let Some(program) = programs.get(number / PLACES.len()) else { break };
            let (path, trees) = PLACES[number % PLACES.len()];
            sums.goes(&mut at, program, &TREES[trees], path, &own);
        }
        clear(&root);
        fs::remove_dir(&root).unwrap();
        at.sockets.into_iter().chain([at.hears]).for_each(|fd| _ = unsafe { close(fd) });
        sums
    };
    std::thread::scope(|scope| {
        // A run waits for the clock of the files more than it works.
        let count = 3 * std::thread::available_parallelism().map_or(1, usize::from);
        let all: Vec<_> = (0..count).map(|_| scope.spawn(one)).collect();
        all.into_iter().map(|one| one.join().unwrap()).fold(Sums::default(), Sums::and)
    })
}

/// The paths for which a program asks, each with which of the [`TREES`].
const PLACES: [(&str, usize); 5] = [("p", 0), ("p/", 0), ("m/p", 1), ("m/p/", 1), ("m/../p", 1)];

fn is_right(what: &str, sums: &Sums) {
    let [runs, whole, pairs, others] = sums.counts;
    let wrong = sums.wrong.values().map(Vec::len).sum::<usize>();
    println!(
        "{what}: {runs} runs, {whole} with a whole record, {pairs} pairs of trees, {others} of them with another answer, {wrong} wrongly kept"
    );
    println!("   refused though the call gives the same: {:?}", sums.needless);
    for (name, all) in &sums.wrong {
        println!("   wrong: {name}, {} times, as", all.len());
        all.iter().take(3).for_each(|one| println!("      {one}"));
    }
    sums.at_once.iter().take(20).for_each(|one| println!("   not kept at once: {one}"));
    assert!(others > 0, "no call gave another answer, so this shows nothing");
    assert!(wrong == 0, "{wrong} records hold where the call gives another answer");
    assert!(sums.at_once.is_empty(), "{} records do not hold where nothing changed", sums.at_once.len());
}

/// The calls of the recorder's table that take a path, by the text of it.
fn of_the_table() -> BTreeSet<&'static str> {
    let all = include_str!("world.rs");
    let from = all.find("match call.nr as c_long {").expect("the table");
    let table = &all[from..from + all[from..].find("is not known to the recorder").expect("its end")];
    // What reads a path: whatever is made for that right before the table, and the calls with an address, which can be a path.
    let made = all[..from].lines().filter_map(|line| line.trim().strip_prefix("let ")?.split_once(" = |dir: u64, "));
    let takes: Vec<String> = made.map(|(name, _)| format!(" {name}(")).collect();
    assert!(takes.len() > 5, "{takes:?}");
    let takes: Vec<&str> = takes.iter().map(|one| &one[..]).chain(["(at(", ".peer(", ".messages(", ".bind("]).collect();
    let (mut names, mut text, mut found) = (Vec::new(), String::new(), BTreeSet::new());
    for line in table.lines().skip(1).chain(["            SYS_"]) {
        // An arm begins where its calls are named.
        let is_head = line.strip_prefix("            ").is_some_and(|rest| rest.starts_with("SYS_"));
        let goes_on = line.strip_prefix("            ").is_some_and(|rest| rest.starts_with("| SYS_"));
        if is_head {
            if takes.iter().any(|one| text.contains(one)) {
                found.extend(names.iter().copied());
            }
            (names, text) = (Vec::new(), String::new());
        }
        if is_head || goes_on {
            let head = line.split(" if ").next().unwrap().split("=>").next().unwrap();
            names.extend(head.split('|').map(str::trim).filter(|name| name.len() > 4));
        }
        text.push_str(line);
    }
    found
}

#[test]
fn each_call_of_the_table_that_takes_a_path_is_here() {
    let (here, table) = (CALLS.iter().map(|makes| makes.call).collect::<BTreeSet<_>>(), of_the_table());
    assert!(table.len() > 50, "only {} are found in the table", table.len());
    let missing: Vec<_> = table.difference(&here).collect();
    assert!(missing.is_empty(), "no test makes these with each thing that can be at a path: {missing:?}");
}

/// Each other call of the kernel that takes a path.
#[test]
fn a_call_with_a_path_that_is_not_in_the_table_leaves_no_whole_record() {
    let root = std::env::temp_dir().canonicalize().unwrap();
    let (path, count) = (below(&root, "none"), |world: &World| world.seen_of(None, &[], &[]).gaps.len());
    for nr in NEVER_KEPT {
        let world = World::new(Settings { root: root.clone(), ..Settings::default() }, &[], String::new());
        let before = count(&world);
        world.take(&Call { tid: gettid(), nr: *nr as i32, arch: ARCH_X86_64, args: [path.as_ptr() as u64; 6] });
        assert!(count(&world) > before, "call {nr}");
    }
}

/// Each call alone, with each tree against each other one.
#[test]
fn no_record_of_a_call_holds_where_the_call_gives_something_else() {
    let programs: Vec<_> = CALLS.iter().map(|makes| vec![makes]).collect();
    let sums = goes_through(&programs, 1, Rule::None);
    is_right("one call", &sums);
    let never: Vec<_> = CALLS.iter().map(|makes| makes.name).filter(|name| !sums.whole.contains(name)).collect();
    // The recorder takes no part in an exchange, and says so.
    assert!(part().is_some() || never == ["renameat2 of both"], "these leave no whole record with any tree: {never:?}");
}

/// Each call alone where the files may not be read, though their rights and `access` say that they may. By default a share of the first.
#[test]
fn no_record_holds_where_something_beside_the_rights_keeps_the_files_from_being_read() {
    let programs = |fits: fn(&Makes) -> bool| {
        CALLS.iter().filter(|makes| fits(makes)).map(|makes| vec![makes]).collect::<Vec<_>>()
    };
    is_right("one call, each read refused", &goes_through(&programs(|makes| !reads(makes)), 3, Rule::Planted));
    if has_landlock() {
        is_right("one call under a rule of the kernel", &goes_through(&programs(only_looks), 1, Rule::Landlock));
    } else {
        println!("NOT CHECKED under a rule of the kernel: this one has no Landlock");
    }
}

/// Which interpreter or loader it names, nobody can read there, so the record would not have that one.
#[test]
fn a_program_that_may_be_run_and_not_read_is_an_unread_input() {
    let root = std::env::temp_dir().canonicalize().unwrap().join(format!("at-unread-{}", std::process::id()));
    fs::create_dir(&root).unwrap();
    let mut at = Places::new(&root, Rule::None);
    let makes = CALLS.iter().find(|makes| makes.name == "execve").unwrap();
    let mut gaps = |mode| run(&mut at, &[makes], vec![("p", File(ONE, mode))].leak(), "p").gaps;
    let (read, unread, shut) = (gaps(0o755), gaps(0o111), gaps(0));
    clear(&root);
    fs::remove_dir(&root).unwrap();
    let is_unread = |gaps: &[String]| gaps.iter().any(|gap| gap.starts_with("program: p: it may be run and not read"));
    assert!(!is_unread(&read) && !is_unread(&shut), "{read:?} {shut:?}");
    assert!(is_unread(&unread), "{unread:?}");
}

/// Each call after another look at the same path: what was asked by then must not stand for what this call asks. By default those of
/// [`FOUND`] and a few of the others.
#[test]
fn no_record_of_a_call_after_a_look_holds_where_the_call_gives_something_else() {
    let of_name = |name: &&str| CALLS.iter().find(|makes| makes.name == *name).unwrap();
    let both = |one| CALLS.iter().map(move |two| vec![one, two]);
    let mut sums = goes_through(&BEFORE.iter().map(of_name).flat_map(both).collect::<Vec<_>>(), 47, Rule::None);
    if part().is_none() {
        let found: Vec<_> = FOUND.iter().map(|names| names.iter().map(of_name).collect()).collect();
        sums = sums.and(goes_through(&found, 1, Rule::None));
    }
    is_right("a look and a call", &sums);
}
