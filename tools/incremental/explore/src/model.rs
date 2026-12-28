//! What the plug-in and the driver share: a random source, and an own way to look at the disk that uses nothing of the
//! engine.
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;

pub struct Rng(pub u64);
impl Rng {
    pub fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }
    pub fn below(&mut self, n: usize) -> usize {
        (self.next() % n.max(1) as u64) as usize
    }
    /// True in `p` of 100 cases.
    pub fn odds(&mut self, p: usize) -> bool {
        self.below(100) < p
    }
    pub fn pick<'a, T>(&mut self, of: &'a [T]) -> &'a T {
        &of[self.below(of.len())]
    }
}

pub fn sha(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|b| format!("{b:02x}")).collect()
}

/// A file as a reader sees it: its content and whether it may be executed, or what else is there.
pub fn file(path: &Path) -> String {
    match fs::metadata(path) {
        Err(_) => "absent".into(),
        Ok(m) if m.is_dir() => "directory".into(),
        Ok(m) => match fs::read(path) {
            Ok(b) => format!("{}{}", if m.permissions().mode() & 0o111 != 0 { "x" } else { "-" }, sha(&b)),
            Err(e) => format!("{:?}", e.kind()),
        },
    }
}

pub fn link(path: &Path) -> String {
    match (fs::symlink_metadata(path), fs::read_link(path)) {
        (Err(_), _) => "absent".into(),
        (_, Ok(to)) => format!("to {}", hex(to.as_os_str().as_bytes())),
        _ => "no link".into(),
    }
}

fn hex(b: &[u8]) -> String {
    b.iter().map(|b| format!("{b:02x}")).collect()
}

pub fn dir(path: &Path, without: &[String]) -> String {
    let Ok(read) = fs::read_dir(path) else {
        return if path.exists() { "no directory".into() } else { "absent".into() };
    };
    let mut names: Vec<String> = read
        .flatten()
        .filter(|e| !without.iter().any(|w| w.as_bytes() == e.file_name().as_bytes()))
        .map(|e| {
            let t = e.file_type().unwrap();
            let kind = if t.is_dir() { "d" } else if t.is_file() { "f" } else { "l" };
            format!("{kind}{}", hex(e.file_name().as_bytes()))
        })
        .collect();
    names.sort();
    names.join(",")
}

/// The same, where a directory that is not there has no names.
pub fn others(path: &Path, without: &[String]) -> String {
    match dir(path, without) {
        none if none == "absent" && fs::symlink_metadata(path).is_err() => String::new(),
        some => some,
    }
}

/// All below a path, itself included. A link is seen as a link.
pub fn tree(path: &Path) -> String {
    let Ok(m) = fs::symlink_metadata(path) else { return "absent".into() };
    if m.is_symlink() {
        return link(path);
    }
    if !m.is_dir() {
        return file(path);
    }
    // The directory can go between the two looks (prop's swap renames it while the plug-in reads): then it is absent, as
    // at the first look. One that cannot be read is not absent: it says why, as `file` does.
    let read = match fs::read_dir(path) {
        Ok(read) => read,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return "absent".into(),
        Err(e) => return format!("{:?}", e.kind()),
    };
    let mut names: Vec<_> = read.flatten().map(|e| e.file_name()).collect();
    names.sort();
    let all: Vec<String> = names.iter().map(|n| format!("{}={}", hex(n.as_bytes()), tree(&path.join(n)))).collect();
    format!("({})", all.join(";"))
}

pub fn program(name: &str, root: &Path) -> String {
    let path = std::env::var("PATH").unwrap_or_default();
    program_in(name, root, &path)
}
pub fn program_in(name: &str, root: &Path, path: &str) -> String {
    for dir in path.split(':') {
        let at = root.join(dir).join(name);
        if let Ok(m) = fs::metadata(&at) {
            if m.is_file() && m.permissions().mode() & 0o111 != 0 {
                return format!("{} {}", at.display(), file(&at));
            }
        }
    }
    "absent".into()
}

pub fn text(path: &Path) -> String {
    fs::read_to_string(path).unwrap_or_default()
}

/// The definitions in a directory: where each is, and what it says.
pub fn definitions(root: &Path, at: &str) -> Vec<(String, Value)> {
    listing(root, at).into_iter().filter_map(|(at, v)| Some((at, v?))).collect()
}

/// Each file that a directory of definitions names, with what it says where it is a definition. One that is half written,
/// cannot be read, or went away after the listing says nothing, but it is in the list all the same.
pub fn listing(root: &Path, at: &str) -> Vec<(String, Option<Value>)> {
    let Ok(read) = fs::read_dir(root.join(at)) else { return vec![] };
    let mut names: Vec<String> = read.flatten().filter_map(|e| e.file_name().into_string().ok()).collect();
    names.sort_by_key(|n| n.trim_matches(|c: char| !c.is_ascii_digit()).parse::<u64>().unwrap_or(0));
    names
        .into_iter()
        .map(|n| {
            let at = format!("{at}/{n}");
            let v = serde_json::from_str(&text(&root.join(&at))).ok();
            (at, v)
        })
        .collect()
}

pub fn s(v: &Value) -> &str {
    v.as_str().unwrap_or("")
}
pub fn list(v: &Value) -> Vec<String> {
    v.as_array().map(|a| a.iter().map(|x| s(x).to_owned()).collect()).unwrap_or_default()
}
pub fn own(kind: &str, what: impl Into<String>) -> Value {
    json!({"own": [kind, what.into()]})
}

/// A time of a file system: seconds and nanoseconds.
type Time = (i64, i64);

fn changed(there: &fs::Metadata) -> Time {
    use std::os::unix::fs::MetadataExt;
    (there.ctime(), there.ctime_nsec())
}

/// The time that the file system of this directory gives now to a new file without a name (`O_TMPFILE`), which nobody sees.
fn unnamed(dir: &Path) -> std::io::Result<Time> {
    use std::os::unix::fs::OpenOptionsExt;
    let file = fs::OpenOptions::new().write(true).mode(0o600).custom_flags(libc::O_TMPFILE).open(dir)?;
    Ok(changed(&file.metadata()?))
}

/// The wait before a `ran` line that names an output, as the engine's README tells it: until the clock of the file system
/// of each output has moved past the unit's last write there. For each file system that holds what is at one of these
/// paths, what a link there leads to, or what is below that, a file without a name in a directory there must get a later
/// change time than all of them; where no such file can be made, the wait is 10 ms, the longest tick of a kernel's clock.
/// Written from the README and not with the engine's `clock::settle`, so that the engine's `take` and `Said::changed`
/// judge a wait that shares no code with the engine. Its 3 s limit and its grouping by device are the engine's, written again.
pub fn settle(paths: &[std::path::PathBuf]) {
    use std::collections::BTreeMap;
    use std::os::unix::fs::MetadataExt;
    use std::time::{Duration, Instant};
    fn note(at: &Path, there: &fs::Metadata, latest: &mut BTreeMap<u64, (Time, std::path::PathBuf)>) {
        let dir = if there.is_dir() { at } else { at.parent().unwrap_or(at) };
        let one = latest.entry(there.dev()).or_insert_with(|| (changed(there), dir.to_owned()));
        one.0 = one.0.max(changed(there));
    }
    fn below(at: &Path, latest: &mut BTreeMap<u64, (Time, std::path::PathBuf)>) {
        let Ok(there) = fs::symlink_metadata(at) else { return };
        note(at, &there, latest);
        if there.is_dir() {
            for entry in fs::read_dir(at).into_iter().flatten().flatten() {
                below(&entry.path(), latest);
            }
        }
    }
    let mut latest = BTreeMap::new();
    for path in paths {
        if let Ok(link) = fs::symlink_metadata(path) {
            note(path, &link, &mut latest);
        }
        if let Ok(real) = fs::canonicalize(path) {
            below(&real, &mut latest);
        }
    }
    for (time, dir) in latest.values() {
        // Even a clock that moves in steps of a second has moved in this time.
        let until = Instant::now() + Duration::from_secs(3);
        loop {
            match unnamed(dir) {
                Ok(now) if now > *time => break,
                Ok(_) if Instant::now() < until => std::thread::sleep(Duration::from_micros(500)),
                _ => {
                    std::thread::sleep(Duration::from_millis(10));
                    break;
                }
            }
        }
    }
}
