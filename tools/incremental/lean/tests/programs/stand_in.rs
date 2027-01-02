//! Stands in for the programs that a build of a Lean project runs, so that a test counts what `leanplug` itself does. It is
//! the one by whose name it is run: `lakeside`, `lean` or `cc`. In its sources only the lines `import …` count.
//! As `counted` it runs `leanplug` itself.
#![allow(missing_docs)]

#[path = "../records/mod.rs"]
mod records;

use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use std::fs;
use std::io::{BufRead as _, Read as _, Write as _};
use std::os::unix::fs::MetadataExt as _;
use std::path::Path;

/// The size of each shared library.
const LIBRARY: u64 = 1 << 20;

/// The line of a source whose compile leaves a record that does not say all that it read.
const NOT_ALL: &str = "-- not all";

/// The start of a line of a source whose compile looks for a path by itself. The path is the rest of the line.
const LOOKS_FOR: &str = "-- looks for ";

/// The start of a line of a source whose compile reads a file by itself: `-- reads FILE and waits for GATE`, or `-- reads N bytes
/// of FILE and waits for GATE` for its first N bytes alone. What it read is in `GATE.read` then. After that it makes the file
/// `GATE`, and goes on once that one is gone.
const READS: &str = "-- reads ";

/// The start of a line of a source whose module declares a name, which is the rest of the line. With ` where <path>` after it the
/// module declares it only where a file is at that path.
const DECLARES: &str = "-- declares ";

/// The start of a line of a source whose compile makes a file where none is, and does not say so. The path is the rest.
const MAKES: &str = "-- makes ";

/// The line of a source that has the `module` header.
const HEADER: &str = "module";

/// The line of a source whose compile reads the clock by a function that does not report it, as most modules of Lean do.
const CLOCK: &str = "-- reads the clock";

/// The line of a source whose compile ends with an error.
const FAILS: &str = "-- fails";

/// The start of a line of a source whose compile makes a link, or lets one lead elsewhere: `-- links PATH to TARGET`.
const LINKS: &str = "-- links ";

/// The start of a line of a source whose compile goes on only once this file has this text: `-- waits until FILE has TEXT`.
const WAITS: &str = "-- waits until ";

/// The start of a line of a source whose compile then waits so many milliseconds: `-- pauses MS`.
const PAUSES: &str = "-- pauses ";

/// The start of a line of a source whose compile writes a text into a file in place, so that it stays the same file, and
/// gives it back the time of its bytes: `-- writes FILE with TEXT`.
const WRITES: &str = "-- writes ";

/// The same, where another file with that text and that time takes the name: `-- replaces FILE with TEXT`.
const REPLACES: &str = "-- replaces ";

/// The start of a line of a source whose compile lets two paths trade places in one step: `-- trades PATH with PATH`.
const TRADES: &str = "-- trades ";

/// Makes a link in one step, whatever was there.
fn link(path: &Path, to: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let new = path.with_extension("new");
    std::os::unix::fs::symlink(to, &new).unwrap();
    fs::rename(new, path).unwrap();
}

/// Gives a file at a path this text and the time of the bytes that were there: the same file, or another one.
fn rewrite(path: &Path, text: &str, is_same: bool) {
    let was = fs::metadata(path).unwrap().modified().unwrap();
    let at = if is_same { path.to_owned() } else { path.with_extension("new") };
    let mut file = fs::OpenOptions::new().write(true).create(true).truncate(true).open(&at).unwrap();
    file.write_all(format!("{text}\n").as_bytes()).unwrap();
    file.set_modified(was).unwrap();
    if !is_same {
        fs::rename(at, path).unwrap();
    }
}

/// Lets two paths trade places in one step, as `renameat2(2)` does with `RENAME_EXCHANGE`.
fn trade(one: &Path, other: &Path) {
    let [one, other] = [one, other].map(|path| std::ffi::CString::new(path.as_os_str().as_encoded_bytes()).unwrap());
    let (at, both) = (libc::AT_FDCWD, libc::RENAME_EXCHANGE);
    let done = unsafe { libc::renameat2(at, one.as_ptr(), at, other.as_ptr(), both) };
    assert_eq!(done, 0, "{}", std::io::Error::last_os_error());
}

fn sha256(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|byte| format!("{byte:02x}")).collect()
}

fn has(source: &str, line: &str) -> bool {
    source.lines().any(|one| one == line)
}

fn imports(source: &str) -> Vec<&str> {
    source.lines().filter_map(|line| line.strip_prefix("import ")).collect()
}

/// The start of a text for a path that becomes a link. The rest of the text is where it leads.
const LINK: &str = "a link to ";

/// What Lake does while it loads the project, where `LOADING` says so. Each file of `write` gets its text, or becomes a link
/// ([`LINK`]). At the end the load can fail (`fails`).
fn load() {
    let Ok(loading) = std::env::var("LOADING") else { return };
    let loading: Value = serde_json::from_str(&loading).unwrap();
    for write in loading["write"].as_array().into_iter().flatten() {
        let (file, text) = (Path::new(write[0].as_str().unwrap()), write[1].as_str().unwrap());
        if let Some(to) = text.strip_prefix(LINK) {
            link(file, to);
        } else {
            fs::create_dir_all(file.parent().unwrap()).unwrap();
            fs::write(file, text).unwrap();
        }
    }
    // What was written right before a look is suspect for that alone, and no test is to pass by that.
    std::thread::sleep(std::time::Duration::from_millis(50));
    if loading["fails"] == true {
        eprintln!("the lakefile has a fault");
        std::process::exit(1);
    }
}

/// Says of the project what stands in `project.json`, and of a source what it imports.
fn lakeside() {
    for line in std::io::stdin().lock().lines() {
        let request: Value = serde_json::from_str(&line.unwrap()).unwrap();
        let Some(sources) = request.get("headers") else {
            load();
            println!("{}", fs::read_to_string("project.json").unwrap().trim());
            continue;
        };
        let header = |source: &Value| {
            let text = fs::read_to_string(source.as_str().unwrap()).unwrap();
            let imports: Vec<Value> = imports(&text).iter().map(|module| json!({"module": module})).collect();
            json!({"sha256": sha256(text.as_bytes()), "size": text.len(), "module": has(&text, HEADER), "imports": imports})
        };
        println!("{}", json!({"headers": sources.as_array().unwrap().iter().map(header).collect::<Vec<_>>()}));
    }
}

/// The bytes that a compile read, as its record says them: how many, and their FNV-1a digest.
fn bytes_read(bytes: &[u8]) -> String {
    let hash = bytes
        .iter()
        .fold(0xcbf2_9ce4_8422_2325, |hash: u64, byte| (hash ^ u64::from(*byte)).wrapping_mul(0x100_0000_01b3));
    format!("{}:{hash:016x}", bytes.len())
}

/// Reads a file, and goes on once somebody took the gate away. Gives what a compile writes of that.
fn reads(line: &str) -> Option<Value> {
    let (what, gate) = line.strip_prefix(READS)?.split_once(" and waits for ")?;
    let (count, path) = match what.split_once(" bytes of ") {
        Some((count, path)) => (Some(count.parse::<usize>().ok()?), path),
        None => (None, what),
    };
    let row = looked_for(path, count);
    let bytes = fs::read(path).unwrap();
    fs::write(format!("{gate}.read"), &bytes[..count.unwrap_or(bytes.len()).min(bytes.len())]).unwrap();
    fs::write(gate, "").unwrap();
    let until = std::time::Instant::now() + std::time::Duration::from_secs(60);
    while Path::new(gate).exists() {
        assert!(std::time::Instant::now() < until, "nobody took {gate} away");
        std::thread::sleep(std::time::Duration::from_millis(1));
    }
    Some(row)
}

/// What a compile writes of a path that it looked for: with its content where a file is there, and how many of its first bytes it
/// read, where that is not all of them.
fn looked_for(path: &str, count: Option<usize>) -> Value {
    let path = std::env::current_dir().unwrap().join(path);
    let (state, dev, ino, read) = match (fs::read(&path), fs::metadata(&path)) {
        (Ok(bytes), Ok(there)) => {
            let state = format!("file:{}", sha256(&bytes));
            let read = &bytes[..count.unwrap_or(bytes.len()).min(bytes.len())];
            (state, there.dev().to_string(), there.ino().to_string(), bytes_read(read))
        }
        _ => ("absent".to_owned(), String::new(), String::new(), String::new()),
    };
    json!([path, "open", "e", state, dev, ino, "0", read])
}

/// The name that the module declares by this line of its source, where it does.
fn declared(line: &str) -> Option<&str> {
    let line = line.strip_prefix(DECLARES)?;
    let Some((name, path)) = line.split_once(" where ") else { return Some(line) };
    Path::new(path).exists().then_some(name)
}

/// Compiles a module that asks nothing of its imports, and adds its name and its identity to the file `LOG`.
fn lean(args: &[String]) {
    let after = |flag: &str| args.iter().position(|arg| arg == flag).map(|at| &args[at + 1]).unwrap();
    let given = |flag: &str| args.iter().find_map(|arg| arg.strip_prefix(flag)).unwrap();
    let setup: Value = serde_json::from_slice(&fs::read(after("--setup")).unwrap()).unwrap();
    let (name, identity) = (setup["name"].as_str().unwrap(), given("--qtrace-identity="));
    let mut source = String::new();
    std::io::stdin().read_to_string(&mut source).unwrap();
    let mut log = fs::OpenOptions::new().append(true).create(true).open(std::env::var("LOG").unwrap()).unwrap();
    log.write_all(format!("{name} {identity}\n").as_bytes()).unwrap();
    if source.contains(FAILS) {
        eprintln!("this source has a fault");
        std::process::exit(1);
    }
    for (file, text) in source.lines().filter_map(|line| line.strip_prefix(WAITS)?.split_once(" has ")) {
        let until = std::time::Instant::now() + std::time::Duration::from_secs(60);
        while !fs::read_to_string(file).is_ok_and(|now| now.contains(text)) {
            assert!(std::time::Instant::now() < until, "nobody writes this to {file}: {text}");
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    }
    if let Some(pause) = source.lines().find_map(|line| line.strip_prefix(PAUSES)?.parse().ok()) {
        std::thread::sleep(std::time::Duration::from_millis(pause));
    }
    for (path, to) in source.lines().filter_map(|line| line.strip_prefix(LINKS)?.split_once(" to ")) {
        link(Path::new(path), to);
    }
    for (way, is_same) in [(WRITES, true), (REPLACES, false)] {
        for (path, text) in source.lines().filter_map(|line| line.strip_prefix(way)?.split_once(" with ")) {
            rewrite(Path::new(path), text, is_same);
        }
    }
    for (path, other) in source.lines().filter_map(|line| line.strip_prefix(TRADES)?.split_once(" with ")) {
        trade(Path::new(path), Path::new(other));
    }
    for file in ["-o", "-i", "-c"] {
        fs::write(after(file), &source).unwrap();
    }
    if has(&source, HEADER) {
        let olean = after("-o");
        let stem = olean.strip_suffix(".olean").unwrap();
        for file in
            [format!("{olean}.server"), format!("{olean}.private"), format!("{stem}.ir.sig"), format!("{stem}.ir")]
        {
            fs::write(file, &source).unwrap();
        }
    }
    fs::write(given("--qtimes="), "").unwrap();
    let looks = source.lines().filter_map(|line| line.strip_prefix(LOOKS_FOR)).map(|path| looked_for(path, None));
    let reads: Vec<Value> = source.lines().filter_map(reads).chain(looks).collect();
    fs::write(given("--reads="), json!({"version": 10, "reads": reads}).to_string()).unwrap();
    let imports: Vec<(&str, u8)> = imports(&source).into_iter().map(|module| (module, 2)).collect();
    // As a real record has it: the digest of the olean that this compile wrote, which is the source here. Another source
    // gives another record, so a module that imports this one and cannot be kept on its keys compiles again.
    let olean = Sha256::digest(source.as_bytes()).into();
    let give = |rows: &mut records::Rows| {
        let declared = source.lines().filter_map(declared);
        rows.constants.extend(declared.map(|name| (name.to_owned(), records::Constant::definition(0))));
    };
    let record =
        if has(&source, HEADER) { records::with_header(name, give, |_| {}) } else { records::plain(name, give) };
    let mut record = record.imports(&imports).olean(olean);
    if has(&source, CLOCK) {
        record.flags |= leanplug::contrib::flag::SEALED_READ;
        record.readers.push("toolchainOnly.IO.monoNanosNowUnobserved".to_owned());
    }
    // A source that says so leaves a record that does not say all that its compile read.
    if source.contains(NOT_ALL) {
        record.flags = 0;
    }
    fs::write(given("--qcontrib="), record.encode()).unwrap();
    // The record of the tests is of another compile: here is the identity of this one.
    let mut keys = records::Asked::default().encode();
    let at = keys.windows(32).position(|part| part == [1; 32]).unwrap();
    for (place, byte) in keys[at..at + 32].iter_mut().enumerate() {
        *byte = u8::from_str_radix(&identity[2 * place..2 * place + 2], 16).unwrap();
    }
    fs::write(given("--qkeys="), keys).unwrap();
    for path in source.lines().filter_map(|line| line.strip_prefix(MAKES)).filter(|path| !Path::new(path).exists()) {
        fs::write(path, "").unwrap();
    }
}

/// The directories that this variable names.
fn named_by(variable: &str) -> Vec<String> {
    let dirs = std::env::var(variable).unwrap_or_default();
    dirs.split(':').filter(|dir| !dir.is_empty()).map(str::to_owned).collect()
}

/// An object is its C file. A shared library is all its objects, and then zeros up to [`LIBRARY`]. It does not say what it is.
///
/// It reads what a driver reads, so that the recorder sees that: a compile runs the assembler `as` that is there first in a
/// directory of `-B`, and reads each of [`HEADERS`] in the first directory of headers where it is ([`header_dirs`]); a link
/// reads each library of `-l` in the first directory of `-L` or of `LIBRARY_PATH` where it is. What is not there it looks
/// for, as a driver does.
fn cc(args: &[String]) {
    if args.first().is_some_and(|arg| arg == "--version") {
        println!("a program that stands in for a C compiler 1.0");
        return;
    }
    let Some(out) = args.iter().position(|arg| arg == "-o").map(|at| &args[at + 1]) else { std::process::exit(1) };
    if args[0] == "-c" {
        let tools = args.iter().filter_map(|arg| arg.strip_prefix("-B")).map(|dir| Path::new(dir).join("as"));
        if let Some(tool) = tools.into_iter().find(|tool| tool.exists()) {
            let _ = std::process::Command::new(tool).status();
        }
        let dirs = header_dirs(args);
        for header in HEADERS {
            let _ = dirs.iter().find_map(|dir| fs::read(dir.join(header)).ok());
        }
        fs::copy(&args[3], out).unwrap();
        return;
    }
    let given = args.iter().zip(&args[1..]).filter(|(flag, _)| *flag == "-L").map(|(_, dir)| dir.clone());
    let dirs: Vec<String> = given.chain(named_by("LIBRARY_PATH")).collect();
    for name in args.iter().filter_map(|arg| arg.strip_prefix("-l")) {
        let _ = dirs.iter().find_map(|dir| fs::read(Path::new(dir).join(format!("lib{name}.a"))).ok());
    }
    let objects = args.iter().filter(|arg| arg.ends_with(".export"));
    let mut library = fs::File::create(out).unwrap();
    objects.for_each(|object| library.write_all(&fs::read(object).unwrap()).unwrap());
    library.set_len(LIBRARY).unwrap();
}

/// The headers that each C file includes.
const HEADERS: [&str; 2] = ["it.h", "new.h"];

/// The directories of headers in the order in which a driver searches them: each of `-I`, and then each of `CPATH`, without
/// one that is not there or that is an earlier one by another path, by its device and number.
fn header_dirs(args: &[String]) -> Vec<std::path::PathBuf> {
    let given = args.iter().zip(&args[1..]).filter(|(flag, _)| *flag == "-I").map(|(_, dir)| dir.clone());
    let (mut dirs, mut seen) = (Vec::new(), Vec::new());
    for dir in given.chain(named_by("CPATH")) {
        let Ok(there) = fs::metadata(&dir) else { continue };
        if !seen.contains(&(there.dev(), there.ino())) {
            seen.push((there.dev(), there.ino()));
            dirs.push(std::path::PathBuf::from(dir));
        }
    }
    dirs
}

/// Runs a program, and writes to the file `args[0]` how much was read and written until it ended: by it, and by all that it
/// waited for. The kernel adds that to the counts of who waits.
fn counted(args: &[String]) {
    let status = std::process::Command::new(&args[1]).args(&args[2..]).status().unwrap();
    fs::write(&args[0], fs::read("/proc/self/io").unwrap()).unwrap();
    std::process::exit(status.code().unwrap_or(-1));
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    match Path::new(&args[0]).file_name().and_then(|name| name.to_str()) {
        Some("lakeside") => lakeside(),
        Some("lean") => lean(&args[1..]),
        Some("cc") => cc(&args[1..]),
        // The assembler that a compile runs: what it is matters, and not what it does.
        Some("as") => {}
        Some("counted") => counted(&args[1..]),
        name => panic!("{name:?} is no program that it stands in for"),
    }
}
