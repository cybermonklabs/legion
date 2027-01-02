//! Stands in for the programs that a build of a Lean project runs, so that a test counts what `leanplug` itself does. It is
//! the one by whose name it is run: `lakeside`, `lean` or `cc`. In its sources only the lines `import …` and `module` count,
//! and the lines that the constants below say. As `counted` it runs `leanplug` itself.
//!
//! Where a test rests on what one of these programs does, the stand-in does the same as the real one. Each line says where
//! that was seen: a case of a script of `test/`, or a compile of a small project by `lean` of Lean r27.2 with the flags that
//! the plug-in gives (a "run"), or the source of `programs/lakeside.lean`.
//!
//! - `lean` writes the olean, the ilean and the C file, each under another name first, then the two short records in the same
//!   way, then the times of the commands, and last the record of what it read (run, in the order that the files closed).
//! - A compile that fails prints the error as a JSON message on its output, leaves the record of what it read and nothing
//!   else, and ends with 1 (run: a type error).
//! - The import fails where two modules that it loads declare one name. A file without the `module` header loads all that is
//!   below it; one with it loads what its imports export, and what those export by `public import`, on and on. A name that a
//!   file with the header does not export is of that file alone (runs: each of these forms; `surroundings.py`, cases
//!   `declared-in-between` and `header-goes`).
//! - A file with the header can not import one without it (run).
//! - The record of what it read has the keys `version` (10), `cwd`, `sysroot`, `libDir`, `filtered`, `setup` and `reads`. Its
//!   rows are sorted, and it has a row for each output that it made and one for the variable `LEAN_USAGE_SEALED_DROP_TEST`
//!   (run).
//! - A row of a file that its own code opened has the phase `c`, the state `file:SIZE:MTIME:CTIME`, the device, the number and
//!   the bytes that it read; a path where nothing is, or that leads through a file, has the state `absent` and no device (run).
//! - Its contribution record has the flags of a complete record (80, and 81 with the header), the two imports of `Init` before
//!   its own, and each `import` of a file with the header without `public` (run).
//! - `-- not all` leaves the flags of a record that is not complete: 0, as a compile that reuses a snapshot has them
//!   (run: `--incr-load`).
//! - `-- declares NAME` is `def NAME : Nat`, and in a file with the header `public def`, which it exports as an axiom (run).
//! - `lakeside` says of each source its SHA-256, its size, whether it has the header, and the modules that it imports
//!   (`programs/lakeside.lean`, `headers`). Where Lake can not load the project it answers why, and goes on
//!   (`programs/lakeside.lean`, `main`; `surroundings.py`, case `lakefile-in-lean`).
//! - `cc` searches the directories of headers as a driver does: each of `-I` in their order, then those of `CPATH`, without
//!   one that is not there or that is one before it by another path (`run_native.py`, cases `include-earlier` and
//!   `include-twice`; the C compiler of the machine for `CPATH`). A compile runs the assembler `as` of the first directory of
//!   `-B` that has one. A link takes each library of `-l` from the first directory of `-L`, then of `LIBRARY_PATH`, that has
//!   it (`run_native.py`, case `link-earlier`; the C compiler of the machine for `-B` and `LIBRARY_PATH`).
//!
//! It differs where no test rests on it. The outputs of `lean` are the source and what `-- holds` names, and those of `cc`
//! are its input. `lean` asks nothing of its imports: its key record is another compile's, with the identity of this one. Its
//! times are zeros, it names no extension that it did not search, and it has no row of loading an import, as a real compile
//! has none of a file that the plug-in hands it (run: without the stamps of those files Lean has such rows). `lakeside` does
//! not say of an import whether it is `all`, `public` or `meta`, and lists no import of `Init`, so the plug-in takes each
//! module for one with `prelude`. The other lines of a source stand for what another process does while it compiles:
//! `-- reads`, `-- writes`, `-- replaces`, `-- trades`, `-- links`, `-- makes`, `-- waits until`, `-- pauses`, `-- holds`.
//! Lean's record has what its own code does of that kind (runs).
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

/// The start of a line of a source whose compile puts the bytes of a file after the source into its outputs: `-- holds FILE`.
/// It stands for all else that the files of a compile rest on, and it does not say that it read the file.
const HOLDS: &str = "-- holds ";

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
/// ([`LINK`]). At the end the load can fail (`fails`): then this is false.
fn load() -> bool {
    let Ok(loading) = std::env::var("LOADING") else { return true };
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
    loading["fails"] != true
}

/// Says of the project what stands in `project.json`, and of a source what it imports.
fn lakeside() {
    for line in std::io::stdin().lock().lines() {
        let request: Value = serde_json::from_str(&line.unwrap()).unwrap();
        let Some(sources) = request.get("headers") else {
            if load() {
                println!("{}", fs::read_to_string("project.json").unwrap().trim());
            } else {
                println!("{}", json!({"error": "Lake cannot load the project: the lakefile has a fault"}));
            }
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
            let read = &bytes[..count.unwrap_or(bytes.len()).min(bytes.len())];
            (stamp_of(&there, there.size()), there.dev().to_string(), there.ino().to_string(), bytes_read(read))
        }
        _ => ("absent".to_owned(), String::new(), String::new(), String::new()),
    };
    json!([path, "open", "c", state, dev, ino, "0", read])
}

/// What the record says of a file that is there: its size and the times of its bytes and of its state.
fn stamp_of(there: &fs::Metadata, size: u64) -> String {
    let (changed, state) = ((there.mtime(), there.mtime_nsec()), (there.ctime(), there.ctime_nsec()));
    format!("file:{size}:{}.{:09}:{}.{:09}", changed.0, changed.1, state.0, state.1)
}

/// The name under which `lean` writes an output first: the C file, and then each other one.
fn first_name(path: &str) -> String {
    let dot = if path.ends_with(".c") { "" } else { "." };
    format!("{path}.tmp{dot}{}", std::process::id())
}

/// Writes a file as `lean` writes an output: to another name, which then becomes its own.
fn put(path: &str, bytes: &[u8]) {
    fs::write(first_name(path), bytes).unwrap();
    fs::rename(first_name(path), path).unwrap();
}

/// Writes the record of what the compile read, with the rows that each compile has: of the C file, which goes to its name
/// from another one, and of the other two outputs that it makes there, and of a variable that it asks for.
fn write_reads(args: &[String], mut rows: Vec<Value>) {
    let after = |flag: &str| args.iter().position(|arg| arg == flag).map(|at| &args[at + 1]);
    let given = |flag: &str| args.iter().find_map(|arg| arg.strip_prefix(flag)).unwrap();
    let made = |path: &str, op: &str, size: Option<u64>, created: &str| {
        let there = fs::metadata(path).ok()?;
        let state = stamp_of(&there, size.unwrap_or(there.size()));
        Some(json!([path, op, "c", state, there.dev().to_string(), there.ino().to_string(), created, ""]))
    };
    if let Some(c) = after("-c") {
        for (op, size, created) in [("create", Some(0), "1"), ("rename", None, "0")] {
            rows.extend(made(c, op, size, created).map(|mut row| {
                row[0] = json!(first_name(c));
                row
            }));
        }
    }
    rows.extend(["-i", "-o"].iter().filter_map(|flag| made(after(flag)?, "create", None, "1")));
    rows.push(json!(["LEAN_USAGE_SEALED_DROP_TEST", "getenv", "c", "unset", "", "", "0", ""]));
    let key = |row: &Value| {
        row.as_array().unwrap().iter().map(|field| field.as_str().unwrap().to_owned()).collect::<Vec<_>>()
    };
    rows.sort_by_key(key);
    let lean = std::env::args().next().unwrap();
    let sysroot = Path::new(&lean).parent().unwrap().to_owned();
    let setup = after("--setup").map_or(String::new(), |setup| sha256(&fs::read(setup).unwrap()));
    let record = json!({
        "version": 10, "cwd": std::env::current_dir().unwrap(), "sysroot": sysroot, "libDir": sysroot.join("lib/lean"),
        "filtered": [], "setup": setup, "reads": rows,
    });
    fs::write(given("--reads="), record.to_string()).unwrap();
}

/// Ends the compile with an error, as `lean --json` does: the message on its output, the record of what it read, and no other
/// file.
fn fail(args: &[String], rows: Vec<Value>, message: &str) -> ! {
    let source = args.iter().position(|arg| arg == "--stdin").map(|at| &args[at + 1]);
    let said = json!({
        "caption": "", "data": message, "endPos": null, "fileName": source, "isSilent": false, "keepFullRange": false,
        "kind": "[anonymous]", "pos": {"column": 0, "line": 1}, "severity": "error",
    });
    println!("{said}");
    write_reads(args, rows);
    std::process::exit(1);
}

/// Where the records of the modules of the project are, from the directory of the package.
const LIB: &str = ".lake/build/lib/lean";

/// What the import reads of the record of a module.
struct Known {
    /// Whether its file has the `module` header.
    is_module: bool,
    /// Its imports with their flags.
    imports: Vec<(String, u8)>,
    /// The names that no other module that the import loads may declare: all that it declares, or of a file with the header
    /// what it exports. A name that such a file does not export is of that file alone.
    names: Vec<String>,
}

/// What the import reads of the record of a module, where there is one.
fn known(module: &str) -> Option<Known> {
    let bytes = fs::read(Path::new(LIB).join(module.replace('.', "/") + ".qcontrib")).ok()?;
    let contrib = leanplug::contrib::read(&bytes).unwrap();
    let text = |name| leanplug::dec::text(name).unwrap();
    let is_module = contrib.head.flags & leanplug::contrib::flag::MODULE != 0;
    let imports = contrib.head.imports.iter().map(|one| (text(one.module), one.flags)).collect();
    let view = if is_module { leanplug::contrib::view::EXPORTED } else { leanplug::contrib::view::PLAIN };
    let names = contrib.declared.iter().filter(|one| one.0 == view).map(|one| text(one.1)).collect();
    Some(Known { is_module, imports, names })
}

/// Why Lean refuses the imports of a source, where it does. A file with the `module` header can not import one without it. And
/// the import fails where two modules that it loads declare one name ([`known`]): a file without the header loads all that is
/// below it, and one with it loads its imports, and what those import by `public import`, on and on.
fn refused(source: &str) -> Option<String> {
    let is_module = has(source, HEADER);
    let plain = |module: &&str| known(module).is_some_and(|known| !known.is_module);
    if is_module && let Some(module) = imports(source).into_iter().find(plain) {
        return Some(format!("cannot import non-`module` {module} from `module`"));
    }
    // The modules in the order in which the import loads them, each after those that it imports.
    fn load(module: &str, is_all: bool, order: &mut Vec<(String, Vec<String>)>) {
        if order.iter().any(|(one, _)| one == module) {
            return;
        }
        let Some(known) = known(module) else { return };
        for (below, flags) in known.imports {
            if is_all || flags & 2 != 0 {
                load(&below, is_all, order);
            }
        }
        if order.iter().all(|(one, _)| one != module) {
            order.push((module.to_owned(), known.names));
        }
    }
    let mut order = Vec::new();
    for module in imports(source) {
        load(module, !is_module, &mut order);
    }
    let mut holders: Vec<(&str, &str)> = Vec::new();
    for (module, names) in &order {
        for name in names {
            if let Some((_, first)) = holders.iter().find(|(one, _)| *one == name.as_str()) {
                return Some(format!("import {module} failed, environment already contains '{name}' from {first}"));
            }
            holders.push((name.as_str(), module.as_str()));
        }
    }
    None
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
    if let Some(why) = refused(&source) {
        fail(args, Vec::new(), &why);
    }
    if source.contains(FAILS) {
        fail(args, Vec::new(), "this source has a fault");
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
    let mut out = source.clone().into_bytes();
    for path in source.lines().filter_map(|line| line.strip_prefix(HOLDS)) {
        out.extend(fs::read(path).unwrap_or_default());
    }
    for file in ["-o", "-i", "-c"] {
        put(after(file), &out);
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
    let looks = source.lines().filter_map(|line| line.strip_prefix(LOOKS_FOR)).map(|path| looked_for(path, None));
    let reads: Vec<Value> = source.lines().filter_map(reads).chain(looks).chain(done(&source)).collect();
    let flags = if has(&source, HEADER) { 0 } else { 2 };
    let mut imports: Vec<(&str, u8)> = imports(&source).into_iter().map(|module| (module, flags)).collect();
    imports.splice(0..0, [("Init", 2), ("Init", 6)]);
    // As a real record has it: the digest of the olean that this compile wrote, which is the source here, with what it holds.
    // Another source gives another record, so a module that imports this one and cannot be kept on its keys compiles again.
    let olean = Sha256::digest(&out).into();
    let give = |rows: &mut records::Rows| {
        let declared = source.lines().filter_map(declared);
        rows.constants.extend(declared.map(|name| (name.to_owned(), records::Constant::definition(0))));
    };
    let record =
        if has(&source, HEADER) { records::with_header(name, give, |_| {}) } else { records::plain(name, give) };
    let mut record = record.imports(&imports).olean(olean);
    // A file with the header exports a definition that it declares `public` as an axiom of its type.
    if let Some(exported) = record.views.get_mut(&leanplug::contrib::view::EXPORTED) {
        let declared = source.lines().filter_map(declared);
        exported.constants.extend(declared.map(|name| (name.to_owned(), records::Constant::exported(0))));
    }
    if has(&source, CLOCK) {
        record.flags |= leanplug::contrib::flag::SEALED_READ;
        record.readers.push("toolchainOnly.IO.monoNanosNowUnobserved".to_owned());
    }
    // A source that says so leaves a record that does not say all that its compile read.
    if source.contains(NOT_ALL) {
        record.flags &= !(leanplug::contrib::flag::COMPLETE | records::SEARCH_FREE);
    }
    // The record of the tests is of another compile: here is the identity of this one.
    let mut keys = asked(&source).encode();
    let at = keys.windows(32).position(|part| part == [1; 32]).unwrap();
    for (place, byte) in keys[at..at + 32].iter_mut().enumerate() {
        *byte = u8::from_str_radix(&identity[2 * place..2 * place + 2], 16).unwrap();
    }
    put(given("--qkeys="), &keys);
    put(given("--qcontrib="), &record.encode());
    fs::write(given("--qtimes="), "{\"phase\":\"compile\",\"cpuNs\":0,\"heartbeats\":0}\n").unwrap();
    write_reads(args, reads);
    for path in source.lines().filter_map(|line| line.strip_prefix(MAKES)).filter(|path| !Path::new(path).exists()) {
        fs::write(path, "").unwrap();
    }
    spoil(&source, after("-o"));
}

/// The directories that this variable names.
fn named_by(variable: &str) -> Vec<String> {
    let dirs = std::env::var(variable).unwrap_or_default();
    dirs.split(':').filter(|dir| !dir.is_empty()).map(str::to_owned).collect()
}

/// An object is its C file, and then each flag `-O…` of its compile, as another optimization makes other code. A shared
/// library is all its objects, then each flag `-Wl,…` of its link but the one that names the file of what it read, and then
/// zeros up to [`LIBRARY`]. It does not say what it is.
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
        let levels: String = args.iter().filter(|arg| arg.starts_with("-O")).map(|arg| format!("{arg}\n")).collect();
        fs::OpenOptions::new().append(true).open(out).unwrap().write_all(levels.as_bytes()).unwrap();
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
    let flags = args.iter().filter(|arg| arg.starts_with("-Wl,") && !arg.starts_with("-Wl,--dependency-file="));
    flags.for_each(|arg| writeln!(library, "{arg}").unwrap());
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

/// The line of a source whose compile runs out of heartbeats and goes on.
const HEARTBEATS: &str = "-- runs out of heartbeats";

/// The start of a line of a source whose compile lists a directory: `-- lists DIR`.
const LISTS: &str = "-- lists ";

/// The start of a line of a source whose compile starts a program and waits for its end: `-- starts PROGRAM`.
const STARTS: &str = "-- starts ";

/// The start of a line of a source whose compile reads a file, and where that does not hold a text, writes the text into `aside`
/// beside it and renames that over it: `-- puts TEXT in place of FILE`.
const PUTS: &str = "-- puts ";

/// The start of a line of a source whose compile writes into its `.olean` once it ended, while a file holds a number above zero,
/// which each such write counts down: `-- writes into its olean while FILE counts`.
const SPOILS: &str = "-- writes into its olean while ";

/// What Lean's record says of a file that the compile looked at: its size and the times of a change of its bytes and of anything,
/// its device and its number.
fn state_of(path: &Path) -> [String; 3] {
    let is = fs::metadata(path).unwrap();
    let times = format!("{}.{:09}:{}.{:09}", is.mtime(), is.mtime_nsec(), is.ctime(), is.ctime_nsec());
    [format!("file:{}:{times}", is.size()), is.dev().to_string(), is.ino().to_string()]
}

/// A row of Lean's record of what compile-time code did with a path.
fn row(path: &Path, op: &str, [state, dev, ino]: [String; 3], is_made: bool, read: &str) -> Value {
    json!([path, op, "c", state, dev, ino, if is_made { "1" } else { "0" }, read])
}

/// Does what the lines [`LISTS`], [`STARTS`] and [`PUTS`] of a source say, and gives the rows that Lean's record has of that.
fn done(source: &str) -> Vec<Value> {
    let here = std::env::current_dir().unwrap();
    let mut rows = Vec::new();
    for dir in source.lines().filter_map(|line| line.strip_prefix(LISTS)) {
        let names = fs::read_dir(dir).unwrap().map(|entry| entry.unwrap().file_name().to_string_lossy().into_owned());
        let mut names: Vec<String> = names.collect();
        names.sort_unstable();
        let [_, dev, ino] = state_of(Path::new(dir));
        rows.push(json!([here.join(dir), "readdir", "c", format!("list:{}", names.join("/")), dev, ino, "0", ""]));
    }
    for program in source.lines().filter_map(|line| line.strip_prefix(STARTS)) {
        // Lean names it by the directory in which the compile runs and the path as the code gave it.
        let path = format!("{}/{program}", here.display());
        rows.push(row(Path::new(&path), "exec", state_of(Path::new(program)), false, ""));
        assert!(std::process::Command::new(program).output().unwrap().status.success(), "{program} failed");
    }
    for (text, file) in source.lines().filter_map(|line| line.strip_prefix(PUTS)?.split_once(" in place of ")) {
        let (file, aside) = (Path::new(file), Path::new(file).with_file_name("aside"));
        let bytes = fs::read(file).unwrap();
        let read = row(&here.join(file), "open", state_of(file), false, &bytes_read(&bytes));
        if bytes != text.as_bytes() {
            let mut new = fs::File::create(&aside).unwrap();
            rows.push(row(&here.join(&aside), "create", state_of(&aside), true, ""));
            new.write_all(text.as_bytes()).unwrap();
            fs::rename(&aside, file).unwrap();
            rows.push(row(&here.join(&aside), "rename", state_of(file), false, ""));
        }
        rows.push(read);
    }
    rows
}

/// What the key record of a compile says: that it asked nothing of its imports, and where its source says so, that it ran out of
/// heartbeats. Lean gives that flag no text.
fn asked(source: &str) -> records::Asked {
    let mut asked = records::Asked::default();
    if has(source, HEARTBEATS) {
        asked.flags.push((leanplug::keys::wrong::HEARTBEATS, String::new()));
    }
    asked
}

/// Writes into the `.olean` that the compile wrote, where the line [`SPOILS`] says so: its first byte becomes `#`, in place, as
/// somebody else does right after `lean` ended.
fn spoil(source: &str, olean: &str) {
    for file in source.lines().filter_map(|line| line.strip_prefix(SPOILS)?.strip_suffix(" counts")) {
        let count: u32 = fs::read_to_string(file).unwrap().trim().parse().unwrap();
        if count > 0 {
            let mut bytes = fs::read(olean).unwrap();
            bytes[0] = b'#';
            fs::OpenOptions::new().write(true).open(olean).unwrap().write_all(&bytes).unwrap();
            fs::write(file, (count - 1).to_string()).unwrap();
        }
    }
}
