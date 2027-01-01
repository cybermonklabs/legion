//! Compiles every module of the garden in order with [`leanplug::compile::compile`], and compares each file byte for byte
//! with what `lake build` made of the same sources from nothing, at the same path: the setups hold absolute paths.
//!
//! ```text
//! cargo run --example garden -- GARDEN TOOLCHAIN LAKESIDE SCRATCH [--plant] [--reuse] [--jobs N]
//! ```
//!
//! It copies GARDEN once (without `.lake`), builds the copy at `SCRATCH/garden` with the toolchain's `lake`, moves that to
//! `SCRATCH/lake`, puts a new copy at `SCRATCH/garden` and compiles it there. `--reuse` takes the copy and Lake's build of
//! an earlier run. `--plant` adds an import to one module's list before the compiles, which the comparison must find.
//! It ends with 0 only where it compared files and found every one the same.

use incremental::message::Output;
use leanplug::compile::{Compiled, compile, setup_text};
use leanplug::dec::Dec;
use leanplug::graph::{Edge, Graph};
use leanplug::project::{Project, hex};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::sync::{Condvar, Mutex};
use std::time::Instant;

/// The parts of a module that both builds write in its library's directory, and in the directory of its C files.
const PARTS: [&str; 8] = ["olean", "ilean", "c", "olean.server", "olean.private", "ir.sig", "ir", "qcontrib"];

struct Args {
    garden: PathBuf,
    toolchain: PathBuf,
    lakeside: PathBuf,
    scratch: PathBuf,
    plant: bool,
    reuse: bool,
    jobs: usize,
}

fn args() -> Result<Args, String> {
    let mut free = Vec::new();
    let (mut plant, mut reuse, mut jobs) = (false, false, 4);
    let mut all = std::env::args().skip(1);
    while let Some(arg) = all.next() {
        match arg.as_str() {
            "--plant" => plant = true,
            "--reuse" => reuse = true,
            "--jobs" => jobs = all.next().and_then(|n| n.parse().ok()).ok_or("--jobs needs a number")?,
            _ => free.push(PathBuf::from(arg)),
        }
    }
    let [garden, toolchain, lakeside, scratch] = <[PathBuf; 4]>::try_from(free)
        .map_err(|_| "usage: garden GARDEN TOOLCHAIN LAKESIDE SCRATCH [--plant] [--reuse] [--jobs N]")?;
    Ok(Args { garden, toolchain, lakeside, scratch, plant, reuse, jobs: jobs.max(1) })
}

fn run(command: &mut Command) -> Result<(), String> {
    let status = command.status().map_err(|error| format!("{command:?}: {error}"))?;
    if status.success() { Ok(()) } else { Err(format!("{command:?}: {status}")) }
}

fn copy(from: &Path, to: &Path) -> Result<(), String> {
    let _ = std::fs::remove_dir_all(to);
    run(Command::new("cp").arg("-a").arg(from).arg(to))?;
    let _ = std::fs::remove_dir_all(to.join(".lake"));
    Ok(())
}

/// The CPU time of this process and of the children that it waited for, in milliseconds.
fn cpu() -> (u64, u64) {
    let of = |who| {
        // SAFETY: `getrusage` writes the structure that it is given and nothing else.
        let mut usage: libc::rusage = unsafe { std::mem::zeroed() };
        unsafe { libc::getrusage(who, &mut usage) };
        let ms = |time: libc::timeval| time.tv_sec as u64 * 1000 + time.tv_usec as u64 / 1000;
        ms(usage.ru_utime) + ms(usage.ru_stime)
    };
    (of(libc::RUSAGE_SELF), of(libc::RUSAGE_CHILDREN))
}

/// Builds the copy at `at` with Lake from nothing, as `scripts/ref.sh` does. Its wall and CPU milliseconds.
fn lake(args: &Args, at: &Path, cache: &Path) -> Result<(u64, u64), String> {
    let _ = std::fs::remove_dir_all(cache);
    let path = format!("{}:{}", args.toolchain.join("bin").display(), std::env::var("PATH").unwrap_or_default());
    let log = std::fs::File::create(args.scratch.join("lake-v.log")).map_err(|error| error.to_string())?;
    let (start, (_, before)) = (Instant::now(), cpu());
    let mut command = Command::new(args.toolchain.join("bin").join("lake"));
    command.args(["build", "-v"]).current_dir(at).env("PATH", path).env("XDG_CACHE_HOME", cache);
    command.env("LAKE_ARTIFACT_CACHE", "false").stdout(log.try_clone().map_err(|error| error.to_string())?).stderr(log);
    run(&mut command)?;
    Ok((start.elapsed().as_millis() as u64, cpu().1 - before))
}

/// The first module of the project in `order` that has two imports of the project and importers; it gets an import of a
/// module before it in `order` that it does not reach. Its name and the name of the one added.
fn plant(graph: &mut Graph) -> Option<(String, String)> {
    let order: Vec<usize> = graph.order.iter().copied().filter(|at| graph.nodes[*at].module.is_some()).collect();
    let imported: BTreeSet<usize> =
        order.iter().flat_map(|at| graph.nodes[*at].imports.iter().map(|edge| edge.node)).collect();
    for (place, at) in order.iter().enumerate() {
        let node = &graph.nodes[*at];
        let own = node.imports.iter().filter(|edge| graph.nodes[edge.node].module.is_some()).count();
        if node.is_module || own < 2 || !imported.contains(at) {
            continue;
        }
        let below: BTreeSet<usize> = graph.below(*at).into_iter().collect();
        let Some(other) = order[..place].iter().copied().find(|other| !below.contains(other)) else {
            continue;
        };
        let names = (node.name.clone(), graph.nodes[other].name.clone());
        graph.nodes[*at].imports.push(Edge { node: other, all: false, public: false, meta: false });
        return Some(names);
    }
    None
}

/// Compiles the modules of `order`, each after the modules of the project that it imports, on `jobs` threads. A module
/// one of whose imports failed is not compiled.
fn compile_all(
    project: &Project,
    graph: &Graph,
    order: &[usize],
    jobs: usize,
) -> HashMap<usize, Result<Compiled, String>> {
    struct State {
        waiting: HashMap<usize, usize>,
        ready: Vec<usize>,
        done: HashMap<usize, Result<Compiled, String>>,
        running: usize,
    }
    let importers: HashMap<usize, Vec<usize>> = order.iter().fold(HashMap::new(), |mut all, at| {
        let mut own: Vec<usize> =
            graph.nodes[*at].imports.iter().map(|edge| edge.node).filter(|i| order.contains(i)).collect();
        own.sort_unstable();
        own.dedup();
        for import in own {
            all.entry(import).or_insert_with(Vec::new).push(*at);
        }
        all
    });
    let waiting: HashMap<usize, usize> = order
        .iter()
        .map(|at| {
            let mut own: Vec<usize> =
                graph.nodes[*at].imports.iter().map(|edge| edge.node).filter(|i| order.contains(i)).collect();
            own.sort_unstable();
            own.dedup();
            (*at, own.len())
        })
        .collect();
    let ready: Vec<usize> = order.iter().rev().copied().filter(|at| waiting[at] == 0).collect();
    let state = Mutex::new(State { waiting, ready, done: HashMap::new(), running: 0 });
    let moved = Condvar::new();
    std::thread::scope(|scope| {
        for _ in 0..jobs {
            scope.spawn(|| {
                loop {
                    let mut now = state.lock().expect("no thread panics");
                    let at = loop {
                        if let Some(at) = now.ready.pop() {
                            break at;
                        }
                        if now.running == 0 {
                            return;
                        }
                        now = moved.wait(now).expect("no thread panics");
                    };
                    now.running += 1;
                    drop(now);
                    let compiled = compile(project, graph, at, false).map_err(|error| error.to_string());
                    let failed = !matches!(&compiled, Ok(Compiled { failed: None, .. }));
                    let mut now = state.lock().expect("no thread panics");
                    now.running -= 1;
                    now.done.insert(at, compiled);
                    // a module whose import failed is done too, without a compile
                    let mut next = vec![(at, failed)];
                    while let Some((at, failed)) = next.pop() {
                        for importer in importers.get(&at).into_iter().flatten() {
                            let left = now.waiting.get_mut(importer).expect("each is waiting");
                            *left -= 1;
                            let left = *left;
                            if failed && !now.done.contains_key(importer) {
                                let why = format!("it imports {}, which failed", graph.nodes[at].name);
                                now.done.insert(*importer, Err(why));
                            }
                            if left == 0 {
                                if now.done.contains_key(importer) {
                                    next.push((*importer, true));
                                } else {
                                    now.ready.push(*importer);
                                }
                            }
                        }
                    }
                    moved.notify_all();
                }
            });
        }
    });
    state.into_inner().expect("no thread panics").done
}

/// The bytes of the key record that Lake's store keeps for the compile with this identity, or why there are none.
fn stored_keys(cache: &Path, identity: &str) -> Result<Vec<u8>, String> {
    let store = cache.join("lake/usage/v1");
    let index = std::fs::read_to_string(store.join("idx").join(identity))
        .map_err(|_| format!("Lake's store has no compile with the identity {identity}"))?;
    let entries: Vec<String> = serde_json::from_str(&index).map_err(|error| format!("idx/{identity}: {error}"))?;
    let [entry] = entries.as_slice() else {
        return Err(format!("idx/{identity} names {} entries", entries.len()));
    };
    let entry: serde_json::Value =
        serde_json::from_slice(&std::fs::read(store.join("cas").join(entry)).map_err(|e| e.to_string())?)
            .map_err(|error| format!("cas/{entry}: {error}"))?;
    let keys =
        entry.get("keys").and_then(|keys| keys.as_str()).ok_or(format!("cas entry of {identity} names no keys"))?;
    std::fs::read(store.join("cas").join(keys)).map_err(|error| format!("cas/{keys}: {error}"))
}

/// The identity that a key record names.
fn identity_of(keys: &[u8]) -> Result<String, String> {
    let mut from = Dec::open(keys, b"QKEY", leanplug::keys::VERSION).map_err(|error| error.to_string())?;
    from.take(32).and_then(|_| from.name()).map_err(|error| error.to_string())?;
    from.bytes().map(hex).map_err(|error| error.to_string())
}

fn main() -> ExitCode {
    match garden() {
        Ok(true) => ExitCode::SUCCESS,
        Ok(false) => ExitCode::FAILURE,
        Err(why) => {
            eprintln!("garden: {why}");
            ExitCode::from(2)
        }
    }
}

fn garden() -> Result<bool, String> {
    let args = args()?;
    std::fs::create_dir_all(&args.scratch).map_err(|error| error.to_string())?;
    let scratch = args.scratch.canonicalize().map_err(|error| error.to_string())?;
    let (snapshot, at, theirs) = (scratch.join("snapshot"), scratch.join("garden"), scratch.join("lake"));
    let (cache, side) = (scratch.join("cache"), scratch.join("side"));
    if !args.reuse || !theirs.exists() {
        copy(&args.garden, &snapshot)?;
        copy(&snapshot, &at)?;
        let (wall, cpu) = lake(&args, &at, &cache)?;
        println!("lake build from nothing: {wall} ms, {cpu} ms CPU");
        let _ = std::fs::remove_dir_all(&theirs);
        std::fs::rename(&at, &theirs).map_err(|error| error.to_string())?;
    } else {
        println!("lake build from nothing: the one at {} of an earlier run", theirs.display());
    }
    copy(&snapshot, &at)?;
    // `lakeside` runs the toolchain's `lean`, which its `PATH` names.
    let path = format!("{}:{}", args.toolchain.join("bin").display(), std::env::var("PATH").unwrap_or_default());
    // SAFETY: no other thread runs yet.
    unsafe { std::env::set_var("PATH", path) };

    let start = Instant::now();
    let project = Project::load(&args.lakeside, &at, &side).map_err(|error| error.to_string())?;
    let load = start.elapsed().as_millis();
    drop(project);
    let start = Instant::now();
    let project = Project::load(&args.lakeside, &at, &side).map_err(|error| error.to_string())?;
    let load_again = start.elapsed().as_millis();
    let one = project.modules.first().ok_or("the garden has no module")?.source.clone();
    let start = Instant::now();
    project.headers(&[one.as_path()]).map_err(|error| error.to_string())?;
    let header = start.elapsed().as_micros();
    let start = Instant::now();
    let mut graph = Graph::find(&project, &side).map_err(|error| error.to_string())?;
    let find = start.elapsed().as_millis();
    let order: Vec<usize> = graph.order.iter().copied().filter(|at| graph.nodes[*at].module.is_some()).collect();
    println!(
        "load {load} ms, again {load_again} ms; one header {header} µs; the graph {find} ms; {} modules",
        order.len()
    );
    if args.plant {
        let (module, added) = plant(&mut graph).ok_or("no module can take an import")?;
        println!("planted: {module} imports {added} too");
    }

    // One compile alone, for the CPU of a `lean` call and of this process around it.
    let first = order[0];
    let (self_before, children_before) = cpu();
    let alone = compile(&project, &graph, first, false).map_err(|error| error.to_string());
    let (self_after, children_after) = cpu();
    let took = alone.as_ref().map_or(0, |compiled| compiled.took_ms);
    println!(
        "one compile ({}): {took} ms, lean {} ms CPU, this process {} ms CPU",
        graph.nodes[first].name,
        children_after - children_before,
        self_after - self_before
    );
    let start = Instant::now();
    let mut done = compile_all(&project, &graph, &order[1..], args.jobs);
    let wall = start.elapsed().as_millis();
    let (self_end, children_end) = cpu();
    done.insert(first, alone);
    println!(
        "all {} compiles on {} threads: {wall} ms, lean {} ms CPU, this process {} ms CPU",
        order.len(),
        args.jobs,
        children_end - children_before,
        self_end - self_before
    );

    let mut wrong: Vec<String> = Vec::new();
    let mut compared: BTreeMap<&str, usize> = BTreeMap::new();
    let mut missing: BTreeMap<String, usize> = BTreeMap::new();
    let mut asked = 0;
    let theirs_of = |file: &Path| theirs.join(file.strip_prefix(&at).expect("it is below the copy"));
    // The identity of each compile of Lake's: its store keeps the key record of only those whose reads their key covers.
    let log = std::fs::read_to_string(scratch.join("lake-v.log")).map_err(|error| format!("lake-v.log: {error}"))?;
    let identities: BTreeSet<&str> =
        log.split("--qtrace-identity=").skip(1).filter_map(|rest| rest.get(..64)).collect();
    let mut unkeyed: Vec<&str> = Vec::new();
    for node in &order {
        let name = &graph.nodes[*node].name;
        let compiled = match &done[node] {
            Ok(Compiled { failed: None, .. }) => done[node].as_ref().expect("it is fine"),
            Ok(Compiled { failed: Some(why), .. }) | Err(why) => {
                wrong.push(format!("{name}: no compile: {why}"));
                continue;
            }
        };
        for why in &compiled.missing {
            *missing.entry(why.clone()).or_default() += 1;
        }
        asked += compiled.asked.len();
        let module = &project.modules[graph.nodes[*node].module.expect("of the project")];
        let lib = project.lib(module);
        for part in PARTS {
            let dir = if part == "c" { &lib.ir_dir } else { &lib.lib_dir };
            let ours = dir.join(format!("{}.{part}", module.path));
            let (mine, lakes) = (std::fs::read(&ours).ok(), std::fs::read(theirs_of(&ours)).ok());
            match (&mine, &lakes) {
                (None, None) => continue,
                (Some(mine), Some(lakes)) if mine == lakes => {}
                (Some(_), Some(_)) => wrong.push(format!("{name}: its .{part} is not Lake's")),
                (Some(_), None) => wrong.push(format!("{name}: Lake wrote no .{part}")),
                (None, Some(_)) => wrong.push(format!("{name}: it wrote no .{part}")),
            }
            *compared.entry(part).or_default() += 1;
            let named = match compiled.outputs.get(part) {
                Some(Output::Path(below)) => project
                    .places
                    .iter()
                    .any(|(place, rel)| *place == below.place && project.root.join(rel).join(&below.path) == ours),
                _ => false,
            };
            if mine.is_some() && !named {
                wrong.push(format!("{name}: its outputs do not name its .{part} at {}", ours.display()));
            }
        }
        // The setup that the compile gave `lean`, held against the file that Lake leaves; the compile leaves none
        let setup = lib.ir_dir.join(format!("{}.setup.json", module.path));
        match (setup_text(&project, &graph, *node), std::fs::read(theirs_of(&setup))) {
            (Ok(mine), Ok(lakes)) if mine.as_bytes() == lakes => {}
            (Ok(_), Ok(_)) => wrong.push(format!("{name}: its setup is not Lake's")),
            (Err(why), _) => wrong.push(format!("{name}: no setup: {why}")),
            (_, Err(_)) => wrong.push(format!("{name}: Lake left no setup")),
        }
        if setup.exists() {
            wrong.push(format!("{name}: a setup file is in the build directory"));
        }
        *compared.entry("setup.json").or_default() += 1;
        match compiled.keys.as_deref().map(|keys| (keys, identity_of(keys))) {
            Some((keys, Ok(identity))) => match stored_keys(&cache, &identity) {
                Ok(lakes) => {
                    *compared.entry("qkeys").or_default() += 1;
                    if lakes != keys {
                        wrong.push(format!("{name}: its .qkeys is not Lake's"));
                    }
                }
                Err(_) if identities.contains(identity.as_str()) => {
                    unkeyed.push(name);
                    *compared.entry("identity alone").or_default() += 1;
                }
                Err(why) => wrong.push(format!("{name}: {why}, and no compile of Lake's had it")),
            },
            Some((_, Err(why))) => wrong.push(format!("{name}: its .qkeys can not be read: {why}")),
            None => wrong.push(format!("{name}: it wrote no .qkeys")),
        }
    }
    // Lake built no other module.
    let lakes: BTreeSet<PathBuf> = project
        .libs
        .iter()
        .flat_map(|lib| walk(&theirs_of(&lib.lib_dir)))
        .filter(|file| file.extension().is_some_and(|ending| ending == "olean"))
        .collect();
    let ours: BTreeSet<PathBuf> = order
        .iter()
        .map(|node| {
            let module = &project.modules[graph.nodes[*node].module.expect("of the project")];
            theirs_of(&project.lib(module).lib_dir.join(format!("{}.olean", module.path)))
        })
        .collect();
    for file in lakes.difference(&ours) {
        wrong.push(format!("Lake built {}, which this did not compile", file.display()));
    }

    let total: usize = compared.iter().filter(|(what, _)| **what != "identity alone").map(|(_, count)| count).sum();
    println!("compared {total} files of {} modules (Lake built {}): {compared:?}", order.len(), lakes.len());
    if !unkeyed.is_empty() {
        let names = unkeyed.join(", ");
        println!(
            "Lake keeps no key record of {} (their reads are not in their keys); identity alone: {names}",
            unkeyed.len()
        );
    }
    println!("asked: {asked} files and directories besides the imports, over all modules");
    for (why, count) in &missing {
        println!("missing, {count} modules: {why}");
    }
    for line in wrong.iter().take(40) {
        println!("WRONG {line}");
    }
    if total == 0 {
        println!("UNKNOWN: no file was compared");
        return Ok(false);
    }
    println!("{} wrong", wrong.len());
    Ok(wrong.is_empty())
}

/// Every file below `dir`.
fn walk(dir: &Path) -> Vec<PathBuf> {
    let mut files = Vec::new();
    let mut open = vec![dir.to_path_buf()];
    while let Some(dir) = open.pop() {
        for entry in std::fs::read_dir(&dir).into_iter().flatten().flatten() {
            let path = entry.path();
            if path.is_dir() { open.push(path) } else { files.push(path) }
        }
    }
    files
}
