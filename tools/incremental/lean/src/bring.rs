//! `leanplug bring`: what `lake env lean FILE` needs before it starts. Where `LAKE_REMOTE_EXEC_LAZY=1` leaves the files of the modules
//! on the build service, the modules that `FILE` imports are not here. Lake brings those of its own builds, by its traces, and knows
//! nothing of the results of this program.
//!
//! It builds nothing and decides nothing, as with Lake: each module has the files that it had after the last build of this checkout,
//! also where its source changed since then. A build writes down which ones those were ([`Last`]), since the newest result in the store
//! is another one where somebody went back to earlier sources. What Lake built after that stays Lake's: it has a newer trace.
//!
//! Only the files that `lean` opens for an import come, as with Lake (`Lake.fetchEnvImportFiles`): the `.olean`, and of a module
//! with the `module` header also the `.olean.server`, `.olean.private`, `.ir.sig` and `.ir`. The others, such as the `.ilean` and
//! the C file, stay there until a build needs them.

use crate::compile::THERE;
use crate::graph::Graph;
use crate::project::Project;
use crate::service::Service;
use incremental::message::Kept;
use incremental::store::{Record, Store};
use incremental::{On as _, Result};
use sha2::{Digest as _, Sha256};
use std::collections::{BTreeMap, HashSet};
use std::os::unix::fs::MetadataExt as _;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Mutex, PoisonError};

/// For how many modules files come at once.
const AT_ONCE: usize = 64;

/// Where the programs, the results and the project are.
pub struct Places {
    /// The program `lakeside`.
    pub lakeside: PathBuf,
    /// The program `farside`.
    pub farside: PathBuf,
    /// The results.
    pub store: PathBuf,
    /// What saves time in the next run.
    pub cache: PathBuf,
    /// The project.
    pub root: PathBuf,
}

/// Which files each unit had after the last build that had it: what its result says of those that stayed on the build service
/// ([`THERE`]), as a digest, or that none did. It lies in the build directory, so it goes where the files go.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Last(BTreeMap<String, Option<String>>);

impl Last {
    fn file(root: &Path) -> PathBuf {
        root.join(".lake/build/leanplug-last.tsv")
    }

    fn of(text: &str) -> Self {
        let entry = |line: &str| {
            let (unit, there) = line.split_once('\t')?;
            Some((unit.to_owned(), (!there.is_empty()).then(|| there.to_owned())))
        };
        Self(text.lines().filter_map(entry).collect())
    }

    /// Writes down what these units have after a build: `there` is the text of each one's result, where files stayed on the service.
    /// The others keep what is written of them. The time of the file says when the build ended, so it is written each time.
    pub fn note<'u>(root: &Path, units: impl IntoIterator<Item = (&'u str, Option<&'u str>)>) -> Result<()> {
        let file = Self::file(root);
        let mut last = Self::of(&std::fs::read_to_string(&file).unwrap_or_default());
        last.0.extend(units.into_iter().map(|(unit, there)| (unit.to_owned(), there.map(digest))));
        let line = |(unit, there): (&String, &Option<String>)| format!("{unit}\t{}\n", there.as_deref().unwrap_or(""));
        let text: String = last.0.iter().map(line).collect();
        let new = file.with_extension("new");
        std::fs::create_dir_all(root.join(".lake/build")).on("the build directory")?;
        std::fs::write(&new, text).on(new.display())?;
        std::fs::rename(&new, &file).on(file.display())
    }
}

fn digest(text: &str) -> String {
    format!("{:x}", Sha256::digest(text))
}

/// The result of this unit whose files are these, by the digest of [`THERE`].
fn result_with<'s>(store: &'s Store, unit: &str, there: &str) -> Option<&'s Rc<Record>> {
    let has =
        |record: &&Rc<Record>| matches!(record.outputs.get(THERE), Some(Kept::Text(text)) if digest(text) == there);
    store.records(unit).iter().chain(store.older(unit)).find(has)
}

/// When something last wrote or renamed the file.
fn changed(file: &Path) -> Option<(i64, i64)> {
    std::fs::metadata(file).ok().map(|meta| (meta.ctime(), meta.ctime_nsec()))
}

/// Brings the files that `lean` opens of all modules that these sources import, where they are not here. Says how many came, and
/// why one did not.
pub fn for_sources(places: &Places, sources: &[PathBuf]) -> Result<(usize, Vec<String>)> {
    let root = places.root.canonicalize().on(places.root.display())?;
    let file = Last::file(&root);
    let (Ok(text), Some(ended)) = (std::fs::read_to_string(&file), changed(&file)) else {
        return Ok((0, Vec::new())); // no build of this program left anything there
    };
    let last = Last::of(&text);
    let sources: Vec<PathBuf> =
        sources.iter().map(|source| source.canonicalize().on(source.display())).collect::<Result<_>>()?;
    let opening = Service::open(&places.farside, &root)?;
    let mut project = Project::load(&places.lakeside, &root, &places.cache)?;
    let paths: Vec<&Path> = sources.iter().map(PathBuf::as_path).collect();
    // Lean says itself what is wrong with a source that it can not read.
    let imports = project.headers(&paths)?.into_iter().flatten().flat_map(|header| header.imports);
    let mut targets: Vec<String> =
        imports.map(|import| import.module).filter(|name| project.module(name).is_some()).collect();
    targets.sort();
    targets.dedup();
    if targets.is_empty() {
        return Ok((0, Vec::new()));
    }
    project.targets = targets;
    let graph = Graph::find(&project, &places.cache)?;
    let service = opening.answered(HashSet::new())?;
    project.compiles_elsewhere(service.runtime(), service.launcher_sha256(), service.tools());
    let store = Store::open(&places.store)?;
    project.knows_from(store.objects());
    let (mut units, mut lost): (Vec<&str>, Vec<String>) = (Vec::new(), Vec::new());
    for node in &graph.nodes {
        let (Some(module), Some(there)) = (node.module, last.0.get(&node.name)) else { continue };
        let module = &project.modules[module];
        let trace = crate::compile::trace_of(project.lib(module), module);
        match changed(&trace) {
            // Lake built it after that.
            Some(built) if built > ended => continue,
            // Lake would bring the files of its own older build by it.
            Some(_) => std::fs::remove_file(&trace).on(trace.display())?,
            None => {}
        }
        let Some(there) = there else { continue };
        match result_with(&store, &node.name, there) {
            Some(record) => {
                project.known.result(&node.name, Some(record));
                units.push(&node.name);
            }
            None => lost.push(format!("the store has the last result of {} no more", node.name)),
        }
    }
    drop(store);
    let (next, came, failed) = (AtomicUsize::new(0), AtomicUsize::new(0), Mutex::new(lost));
    let brings = || {
        while let Some(unit) = units.get(next.fetch_add(1, Ordering::Relaxed)) {
            let why = match service.bring_imported(&project, &graph, unit) {
                Ok(Ok(count)) => {
                    came.fetch_add(count, Ordering::Relaxed);
                    continue;
                }
                Ok(Err(why)) => why,
                Err(error) => error.to_string(),
            };
            failed.lock().unwrap_or_else(PoisonError::into_inner).push(why);
        }
    };
    std::thread::scope(|scope| {
        for _ in 1..AT_ONCE.min(units.len()) {
            if std::thread::Builder::new().spawn_scoped(scope, brings).is_err() {
                break;
            }
        }
        brings();
    });
    let mut failed = failed.into_inner().unwrap_or_else(PoisonError::into_inner);
    failed.sort();
    Ok((came.into_inner(), failed))
}

#[cfg(test)]
mod tests {
    use super::*;
    use incremental::message::{Complete, Ended};
    use incremental::store::Maker;

    #[test]
    fn a_build_of_some_units_leaves_what_is_written_of_the_others() {
        let root = std::env::temp_dir().join(format!("leanplug-last-{}", std::process::id()));
        Last::note(&root, [("A", Some("olean\tx/1\n")), ("B", None), ("C", Some("olean\ty/1\n"))]).unwrap();
        Last::note(&root, [("A", None), ("C", Some("olean\tz/1\n"))]).unwrap();
        let now = Last::of(&std::fs::read_to_string(Last::file(&root)).unwrap());
        std::fs::remove_dir_all(&root).unwrap();
        let has = |unit: &str| now.0.get(unit).cloned().unwrap();
        assert_eq!((has("A"), has("B"), has("C")), (None, None, Some(digest("olean\tz/1\n"))));
    }

    #[test]
    fn after_going_back_to_earlier_sources_the_files_are_those_of_the_earlier_result() {
        let root = std::env::temp_dir().join(format!("leanplug-back-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        let mut store = Store::open_to_run(&root.join("store")).unwrap();
        let maker = Rc::new(Maker::default());
        let (earlier, later) = ("olean\tearlier/1\n", "olean\tlater/1\n");
        for text in [earlier, later] {
            let record = Record {
                id: String::new(),
                of: None,
                unit: "A".to_owned(),
                maker: maker.clone(),
                at_ms: 0,
                under: 0,
                took_ms: 0,
                ended: Ended::Done,
                complete: Complete::Yes,
                observed_by: None,
                outputs: BTreeMap::from([(THERE.to_owned(), Kept::Text(text.to_owned()))]),
                notes: Vec::new(),
                sees: None,
                carried: Vec::new(),
            };
            store.write(&maker, vec![record]).unwrap();
        }
        // The build after the sources went back keeps the earlier result, and the later one stays the newest in the store.
        Last::note(&root, [("A", Some(earlier))]).unwrap();
        let last = Last::of(&std::fs::read_to_string(Last::file(&root)).unwrap());
        let of = |record: &Record| match &record.outputs[THERE] {
            Kept::Text(text) => text.clone(),
            other => panic!("{other:?}"),
        };
        let taken = result_with(&store, "A", last.0["A"].as_deref().unwrap()).map(|record| of(record));
        let newest = of(&store.records("A")[0]);
        let _ = std::fs::remove_dir_all(&root);
        assert_eq!((taken.as_deref(), newest.as_str()), (Some(earlier), later));
    }

    /// A stand-in for `farside` with a lazy service: it writes each request into `log` and answers that it is done.
    fn farside(dir: &Path, log: &Path) -> PathBuf {
        const SCRIPT: &str = r#"#!/bin/sh
printf '%s\n' 'FIRST'
while IFS= read -r line; do
  printf '%s\n' "$line" >> 'LOG'
  id=${line##*\"id\":}
  id=${id%%[!0-9]*}
  printf '{"id":%s}\n' "$id"
done
"#;
        let service = serde_json::json!({"service": {
            "sysroot": "/there", "env": [], "toolchain": "image", "is_fixed": true, "launcher": "launch", "launcher_sha256": "",
            "launcher_size": 0, "large": [], "timeout_secs": 60, "most_at_once": 1, "lazy": true, "runtime": "runtime",
            "tools": {},
        }});
        let program = dir.join("farside");
        std::fs::write(
            &program,
            SCRIPT.replace("FIRST", &service.to_string()).replace("LOG", &log.display().to_string()),
        )
        .unwrap();
        std::fs::set_permissions(&program, std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
        program
    }

    /// `lean` opens the `.olean` of an import, and of a module with the `module` header also its `.olean.server`,
    /// `.olean.private`, `.ir.sig` and `.ir`. Those alone are asked for, as Lake asks for them (`Lake.importArtExts`): the
    /// `.ilean` and the C file stay there.
    #[test]
    fn what_lean_opens_for_an_import_is_all_that_is_asked_for() {
        use crate::node::Node;
        use crate::project::{Lib, Module};
        let root = std::env::temp_dir().join(format!("leanplug-imported-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        std::fs::create_dir_all(&root).unwrap();
        let build = root.join(".lake/build");
        let lib = Lib {
            lib_dir: build.join("lib/lean"),
            ir_dir: build.join("ir"),
            stages: build.join("leanplug"),
            ..Lib::default()
        };
        let mut project = Project::of(vec![Module { name: "A".to_owned(), path: "A".to_owned(), ..Module::default() }]);
        project.libs = vec![lib];
        // What a compile of a module with the header leaves there with the laziness (`Service::compile`).
        let parts = ["olean", "ilean", "olean.server", "olean.private", "ir.sig", "ir", "c"];
        let there: String = parts.iter().map(|part| format!("{part}\t{}/1\n", digest(part))).collect();
        let record = Record {
            id: String::new(),
            of: None,
            unit: "A".to_owned(),
            maker: Rc::new(Maker::default()),
            at_ms: 0,
            under: 0,
            took_ms: 0,
            ended: Ended::Done,
            complete: Complete::Yes,
            observed_by: None,
            outputs: BTreeMap::from([(THERE.to_owned(), Kept::Text(there))]),
            notes: Vec::new(),
            sees: None,
            carried: Vec::new(),
        };
        project.known.result("A", Some(&record));
        let graph = Graph::of(vec![Node { name: "A".to_owned(), module: Some(0), is_module: true, ..Node::default() }]);
        let log = root.join("asked");
        let service = Service::open(&farside(&root, &log), &root).unwrap().answered(HashSet::new()).unwrap();
        let came = service.bring_imported(&project, &graph, "A").unwrap();
        drop(service);
        let asked = std::fs::read_to_string(&log).unwrap_or_default();
        let _ = std::fs::remove_dir_all(&root);
        let mut files: Vec<String> = Vec::new();
        for line in asked.lines() {
            let request: serde_json::Value = serde_json::from_str(line).unwrap();
            for file in request["bring"].as_array().unwrap() {
                let path = PathBuf::from(file[1][0].as_str().unwrap());
                files.push(path.strip_prefix(&build).unwrap().display().to_string());
            }
        }
        files.sort();
        let imported = [
            "lib/lean/A.ir",
            "lib/lean/A.ir.sig",
            "lib/lean/A.olean",
            "lib/lean/A.olean.private",
            "lib/lean/A.olean.server",
        ];
        assert_eq!((came, files), (Ok(5), imported.map(str::to_owned).to_vec()));
    }
}
