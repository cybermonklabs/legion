//! The forms in which a program can rest on something, each with what must follow once that is another. They are data: the
//! recorder's own tests ask its record, and the engine's tests run each through a whole engine. So a recorder that takes the
//! place of this one, for one language or for all, has to pass the same list.

pub mod open;
pub mod rights;

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;

/// Does something to the files of a form, which are all below this directory.
pub type Step = Box<dyn Fn(&Path) + Send + Sync>;

/// What must follow from the change.
pub enum Must {
    /// The work runs again. The recorder's `check` says this of it.
    Run(String),
    /// The work is kept.
    Keep,
    /// The work is never kept, since its record says that this is missing.
    RunAlways(String),
}

/// One form: a command that ends in another way after the change where it has to run again.
pub struct Form {
    /// What it does.
    pub name: &'static str,
    /// The command. `{odd}` is the test program and `{d}` the directory of the form, in which it runs.
    pub command: Vec<String>,
    /// Makes the files as they are before each run, whatever is there.
    pub ready: Step,
    /// Makes the change, after a run or after `ready`.
    pub change: Step,
    /// What must follow.
    pub must: Must,
    /// The recorder and the work are root, in a user namespace.
    pub is_root: bool,
}

/// A command of the test program.
pub fn odd(name: &'static str, words: &[&str], must: Must) -> Form {
    let command = [&["{odd}"], words].concat().iter().map(|word| (*word).to_owned()).collect();
    Form { name, command, ready: Box::new(|_| ()), change: Box::new(|_| ()), must, is_root: false }
}

/// A line of the shell.
pub fn sh(name: &'static str, line: &str, must: Must) -> Form {
    Form { command: ["/bin/sh", "-c", line].map(str::to_owned).to_vec(), ..odd(name, &[], must) }
}

impl Form {
    pub fn ready(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.ready = Box::new(step);
        self
    }
    pub fn change(mut self, step: impl Fn(&Path) + Send + Sync + 'static) -> Self {
        self.change = Box::new(step);
        self
    }
    pub fn with_root(mut self) -> Self {
        self.is_root = true;
        self
    }
}

/// Fails where the rights of a file do not bind this user, as they do not bind root. There a form about a right shows nothing,
/// and a test that shows nothing has not passed. It is tried, and not told from the number of the user.
pub fn rights_bind() {
    let one = std::env::temp_dir().join(format!("forms-binds-{}", std::process::id()));
    fs::write(&one, "x").unwrap();
    fs::set_permissions(&one, fs::Permissions::from_mode(0o000)).unwrap();
    let read = fs::read(&one);
    fs::remove_file(&one).unwrap();
    let user = unsafe { libc::geteuid() };
    assert!(
        read.is_err(),
        "UNKNOWN: user {user} may read a file with no right for anybody. Run this as an ordinary user"
    );
    println!("user {user}, and the rights of a file bind");
}

/// The program that makes what it starts root in a user namespace, where the kernel lets this user be that.
pub fn root() -> Option<&'static [&'static str]> {
    const ROOT: &[&str] = &["/usr/bin/unshare", "--user", "--map-root-user"];
    static CAN: std::sync::LazyLock<bool> = std::sync::LazyLock::new(|| {
        let tried = std::process::Command::new(ROOT[0]).args(&ROOT[1..]).arg("/bin/true").output();
        tried.is_ok_and(|done| done.status.success())
    });
    CAN.then_some(ROOT)
}

/// Takes away what is at a path with all that is below it, also where a directory may not be read or written.
pub fn take_all(at: &Path) {
    let Ok(there) = fs::symlink_metadata(at) else { return };
    if !there.is_dir() {
        return fs::remove_file(at).unwrap();
    }
    empty(at);
    fs::remove_dir(at).unwrap();
}

/// Takes away all that is in a directory.
pub fn empty(d: &Path) {
    fs::set_permissions(d, fs::Permissions::from_mode(0o755)).unwrap();
    fs::read_dir(d).unwrap().for_each(|one| take_all(&one.unwrap().path()));
}

/// Sets the permission bits of what is there.
pub fn mode(d: &Path, at: &str, bits: u32) {
    fs::set_permissions(d.join(at), fs::Permissions::from_mode(bits)).unwrap();
}

/// Writes a program. A process of its own does it: a test that starts another one at that moment would hand on the open
/// file, and the kernel runs no program that somebody has open to write.
pub fn program(at: &Path, text: &str) {
    let line = "printf '%s' \"$1\" > \"$2\" && chmod 755 \"$2\"";
    let done = std::process::Command::new("/bin/sh").args(["-c", line, "sh", text]).arg(at).status().unwrap();
    assert!(done.success());
}
