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

/// The start of a line of a source whose module declares a name, which is the rest of the line. With ` where <path>` after it the
/// module declares it only where a file is at that path.
const DECLARES: &str = "-- declares ";

/// The start of a line of a source whose compile makes a file where none is, and does not say so. The path is the rest.
const MAKES: &str = "-- makes ";

/// The line of a source whose compile ends with an error.
const FAILS: &str = "-- fails";

/// The start of a line of a source whose compile makes a link, or lets one lead elsewhere: `-- links PATH to TARGET`.
const LINKS: &str = "-- links ";

/// The start of a line of a source whose compile goes on only once this file has this text: `-- waits until FILE has TEXT`.
const WAITS: &str = "-- waits until ";

/// Makes a link in one step, whatever was there.
fn link(path: &Path, to: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let new = path.with_extension("new");
    std::os::unix::fs::symlink(to, &new).unwrap();
    fs::rename(new, path).unwrap();
}

fn sha256(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|byte| format!("{byte:02x}")).collect()
}

fn imports(source: &str) -> Vec<&str> {
    source.lines().filter_map(|line| line.strip_prefix("import ")).collect()
}

/// The start of a text for a path that becomes a link. The rest of the text is where it leads.
const LINK: &str = "a link to ";

/// What Lake does while it loads the project, where `LOADING` says so. It waits until `leanplug` has come to the place `after`
/// (`src/hold.rs`), then each file of `write` gets its text, or becomes a link ([`LINK`]), and `leanplug` goes on. At the end
/// the load can fail (`fails`).
fn load() {
    let Ok(loading) = std::env::var("LOADING") else { return };
    let loading: Value = serde_json::from_str(&loading).unwrap();
    let pause = |ms| std::thread::sleep(std::time::Duration::from_millis(ms));
    let hold = loading["after"].as_str().map(|place| {
        let dir = std::path::PathBuf::from(std::env::var("LEANPLUG_HOLDS").unwrap());
        let reached = dir.join(format!("{place}.reached"));
        let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !reached.exists() {
            assert!(std::time::Instant::now() < until, "leanplug waits for Lake and does not come to: {place}");
            pause(1);
        }
        dir.join(format!("{place}.hold"))
    });
    for write in loading["write"].as_array().into_iter().flatten() {
        let (file, text) = (Path::new(write[0].as_str().unwrap()), write[1].as_str().unwrap());
        if let Some(to) = text.strip_prefix(LINK) {
            link(file, to);
        } else {
            fs::create_dir_all(file.parent().unwrap()).unwrap();
            fs::write(file, text).unwrap();
        }
    }
    if let Some(hold) = hold {
        // What was written right before a look is suspect for that alone, and no test is to pass by that.
        pause(50);
        fs::remove_file(hold).unwrap();
    }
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
        // This comes only once `leanplug` has the project.
        if let Ok(file) = std::env::var("LOADED") {
            fs::write(file, "").unwrap();
        }
        let header = |source: &Value| {
            let text = fs::read_to_string(source.as_str().unwrap()).unwrap();
            let imports: Vec<Value> = imports(&text).iter().map(|module| json!({"module": module})).collect();
            json!({"sha256": sha256(text.as_bytes()), "size": text.len(), "imports": imports})
        };
        println!("{}", json!({"headers": sources.as_array().unwrap().iter().map(header).collect::<Vec<_>>()}));
    }
}

/// What a compile writes of a path that it looked for: with its content where a file is there.
fn looked_for(path: &str) -> Value {
    let path = std::env::current_dir().unwrap().join(path);
    let (state, dev, ino) = match (fs::read(&path), fs::metadata(&path)) {
        (Ok(bytes), Ok(there)) => {
            (format!("file:{}", sha256(&bytes)), there.dev().to_string(), there.ino().to_string())
        }
        _ => ("absent".to_owned(), String::new(), String::new()),
    };
    json!([path, "open", "e", state, dev, ino, "0", ""])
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
    for (path, to) in source.lines().filter_map(|line| line.strip_prefix(LINKS)?.split_once(" to ")) {
        link(Path::new(path), to);
    }
    for file in ["-o", "-i", "-c"] {
        fs::write(after(file), &source).unwrap();
    }
    fs::write(given("--qtimes="), "").unwrap();
    let reads: Vec<Value> = source.lines().filter_map(|line| line.strip_prefix(LOOKS_FOR)).map(looked_for).collect();
    fs::write(given("--reads="), json!({"version": 10, "reads": reads}).to_string()).unwrap();
    let imports: Vec<(&str, u8)> = imports(&source).into_iter().map(|module| (module, 2)).collect();
    // As a real record has it: the digest of the olean that this compile wrote, which is the source here. Another source
    // gives another record, so a module that imports this one and cannot be kept on its keys compiles again.
    let olean = Sha256::digest(source.as_bytes()).into();
    let give = |rows: &mut records::Rows| {
        let declared = source.lines().filter_map(declared);
        rows.constants.extend(declared.map(|name| (name.to_owned(), records::Constant::definition(0))));
    };
    let mut record = records::plain(name, give).imports(&imports).olean(olean);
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
/// It answers as a driver does to the questions that tell what a C compiler is: `--version`, `-###` for the programs that it
/// would run, and `-E` for where it looks for headers and what it defines. The programs are this one, with each directory of
/// `LIBRARY_PATH` that is there for a link, and the assembler that is there in a directory of `-B`. What it looks for and does
/// not find it does not say, but for a directory of headers.
///
/// Where `WAITS_FOR` names a file, it answers only once that is there.
fn cc(args: &[String]) {
    if let Some(file) = std::env::var_os("WAITS_FOR") {
        let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !Path::new(&file).exists() {
            assert!(std::time::Instant::now() < until, "nobody makes {}", file.display());
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    }
    if args.first().is_some_and(|arg| arg == "--version") {
        println!("a program that stands in for a C compiler 1.0");
        return;
    }
    if args.first().is_some_and(|arg| arg == "-###") {
        let me = std::env::current_exe().unwrap();
        let mut line = vec![me.display().to_string()];
        if args.iter().any(|arg| arg == "-c") {
            for tool in args.iter().filter_map(|arg| arg.strip_prefix("-B")).map(|dir| Path::new(dir).join("as")) {
                if tool.exists() {
                    eprintln!(" \"{}\" \"-o\" \"it.o\"", tool.display());
                }
            }
            line.extend(["-c".to_owned(), args.last().unwrap().clone()]);
        } else {
            line.extend(args[1..].iter().cloned());
            let there = named_by("LIBRARY_PATH").into_iter().filter(|dir| Path::new(dir).exists());
            line.extend(there.map(|dir| format!("-L{dir}")));
        }
        eprintln!(" \"{}\"", line.join("\" \""));
        return;
    }
    if args.iter().any(|arg| arg == "-E") {
        let (mut dirs, mut real) = (Vec::new(), Vec::new());
        let given = args.iter().zip(&args[1..]).filter(|(flag, _)| *flag == "-I").map(|(_, dir)| dir.clone());
        for dir in given.chain(named_by("CPATH")) {
            match fs::canonicalize(&dir) {
                Err(_) => eprintln!("ignoring nonexistent directory \"{dir}\""),
                Ok(one) if real.contains(&one) => eprintln!("ignoring duplicate directory \"{dir}\""),
                Ok(one) => {
                    real.push(one);
                    dirs.push(dir);
                }
            }
        }
        eprintln!("#include <...> search starts here:\n {}\nEnd of search list.", dirs.join("\n "));
        println!("#define STANDS_IN 1");
        return;
    }
    let Some(out) = args.iter().position(|arg| arg == "-o").map(|at| &args[at + 1]) else { std::process::exit(1) };
    if args[0] == "-c" {
        fs::copy(&args[3], out).unwrap();
        return;
    }
    let of = fs::read_to_string(args[3].strip_prefix('@').unwrap()).unwrap();
    let objects = of.lines().map(|line| line.trim_matches('"')).filter(|arg| arg.ends_with(".export"));
    let mut library = fs::File::create(out).unwrap();
    objects.for_each(|object| library.write_all(&fs::read(object).unwrap()).unwrap());
    library.set_len(LIBRARY).unwrap();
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
        Some("counted") => counted(&args[1..]),
        name => panic!("{name:?} is no program that it stands in for"),
    }
}
