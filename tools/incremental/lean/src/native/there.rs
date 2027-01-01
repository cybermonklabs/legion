//! A step that a build service runs, by the request that Lake sends for it (`Lake.NativeAction.request`). Its file stays there, and a
//! small one beside its place says which it is ([`THERE`]). The service runs it in a directory with its inputs and nothing else, and
//! its tools are of the image that the request names. So its record is the command and the digests of these inputs, and no recorder
//! has to see it.

use super::{Input, Linked, Made, Step, VERSION, object_files, on, output_of};
use crate::compile::{THERE, away};
use crate::known::From;
use crate::project::{Lib, Project, sha256};
use incremental::message::{Answer, Asked, Question};
use incremental::{Error, Result};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

/// What the service needs for a step beside its inputs.
pub(crate) struct Action {
    /// What it makes, as Lake names it (`Lake.NativeKind`).
    kind: &'static str,
    /// The name of its file there.
    name: String,
    /// The names of its inputs there, in their order.
    inputs: Vec<String>,
    /// The arguments of its library.
    args: Vec<String>,
}

/// A file that a step gets.
pub(crate) struct Given {
    /// The unit that made it.
    pub need: String,
    /// Its digest as the service names it.
    pub digest: String,
    /// Where it is here, if it did not stay there.
    here: Option<PathBuf>,
    /// The question of the step's record that it answers.
    pub asked: Asked,
}

/// The file that says which one of a step is on the service.
pub fn there_file(file: &Path) -> PathBuf {
    PathBuf::from(format!("{}.{THERE}", file.display()))
}

/// The digest of the file that a step made there, as the service names it.
pub(crate) fn digest(file: &Path) -> Result<String> {
    let there = there_file(file);
    let text = std::fs::read_to_string(&there).map_err(|error| on(&there, error))?;
    let digest = text.trim_end().split_once('\t').map(|(_, digest)| digest.to_owned());
    digest.ok_or_else(|| on(&there, "it names no file"))
}

/// The name there of a shared library (`Lake.remoteModulePluginPath`, `Lake.remoteLibraryPath`).
pub(crate) fn library(libs: &[Lib], file: &Path) -> String {
    match libs.iter().find(|lib| lib.native.shared_file == file) {
        Some(lib) => format!("native/{}/library/lib{}.so", lib.package_there, lib.native.lib_name),
        None => {
            let lib = libs.iter().find(|lib| file.parent() == Some(&lib.lib_dir));
            let name = file.file_name().unwrap_or_default().to_string_lossy();
            format!("native/{}/module/{name}", lib.map_or("", |lib| &lib.package_there))
        }
    }
}

/// The name there of a file that a module's C code is in or is made into (`Lake.remoteIrPath`).
fn of_code(project: &Project, module: usize, ending: &str) -> String {
    let module = &project.modules[module];
    format!("ir/{}/{}.{ending}", project.lib(module).package_there, module.path)
}

pub(crate) fn action(project: &Project, step: &Step) -> Result<Action> {
    let lib = &project.libs[step.lib].native;
    if let (Made::Object, Some(module)) = (step.made, step.module) {
        let args = lib.weak_leanc_args.iter().chain(&lib.leanc_args).cloned();
        return Ok(Action {
            kind: "cCompile",
            name: of_code(project, module, "c.o.export"),
            inputs: vec![of_code(project, module, "c")],
            args: args.chain(["-DLEAN_EXPORTING".to_owned()]).collect(),
        });
    }
    let object = |need: &String| {
        let module = need.strip_suffix(":c.o").and_then(|name| project.module(name));
        let module = module.ok_or_else(|| Error::new(format!("{} links {need}, which is no object", step.name)))?;
        Ok(of_code(project, module, "c.o.export"))
    };
    Ok(Action {
        kind: if step.made == Made::ModuleLib { "linkShared" } else { "linkSharedLibrary" },
        name: library(&project.libs, &step.output),
        inputs: step.needs.iter().take(step.inputs.len()).map(object).collect::<Result<_>>()?,
        args: lib.link_args.clone(),
    })
}

/// The identity of a step there ([`super::identity`]): `tools` is what its request holds for every step.
pub(super) fn identity(project: &Project, step: &Step, tools: &str) -> Result<String> {
    let Action { kind, name, inputs, args } = action(project, step)?;
    Ok(sha256(json!([VERSION, step.name, kind, tools, name, inputs, args]).to_string().as_bytes()))
}

/// The digest of a module's C code as the service names it, the question on which that rests, and the file where it is here.
pub(crate) fn code(project: &Project, module: usize) -> Result<(String, Question, Option<PathBuf>)> {
    let (c, _) = object_files(project, module);
    let module = &project.modules[module];
    let of = |part: &str| Question::Output(module.name.clone(), part.to_owned());
    // On the build service: the C code of the result that the build knows, whatever lies here ([`crate::known`]).
    if project.is_elsewhere {
        let note = crate::compile::there_file(project.lib(module), module);
        let (digest, from) = project.known.digest(&note, "c", &c)?;
        let is_there = from == From::Note || (from == From::Made && project.known.has_note(&note));
        // What goes by its path is the store's object, with the same bytes.
        return Ok(if is_there {
            (digest, of(THERE), None)
        } else {
            (digest.clone(), of("c"), project.known.file(&digest))
        });
    }
    if let Some((_, digest)) = away(project.lib(module), module).into_iter().find(|(file, _)| *file == c) {
        return Ok((digest, of(THERE), None));
    }
    let digest = project.digests.of(&c).map_err(|error| on(&c, error))?;
    let size = c.metadata().map_err(|error| on(&c, error))?.len();
    Ok((format!("{digest}/{size}"), of("c"), Some(c)))
}

/// The digest of the file of the native step `unit`, as the service names it, from the result that the build knows of the step
/// ([`crate::known`]), whatever lies at `file` or beside it.
pub(crate) fn known(project: &Project, unit: &str, file: &Path) -> Result<String> {
    let part = project.steps_there.get(unit).map_or("so", |step| step.made.names().0);
    Ok(project.known.digest(&there_file(file), part, file)?.0)
}

/// The files that a step gets, as they are now.
pub(crate) fn given(project: &Project, step: &Step) -> Result<Vec<Given>> {
    if let (Made::Object, Some(module)) = (step.made, step.module) {
        let (digest, _, here) = code(project, module)?;
        let need = project.modules[module].name.clone();
        let asked = Asked::Got(Question::Own("code".to_owned(), need.clone()), Answer::Found(digest.clone()));
        return Ok(vec![Given { need, digest, here, asked }]);
    }
    let object = |(need, file): (&String, &PathBuf)| {
        let there = Input::of(&project.digests, need, THERE, there_file(file))?;
        Ok(Given { need: need.clone(), digest: known(project, need, file)?, here: None, asked: there.asked() })
    };
    step.needs.iter().zip(&step.inputs).map(object).collect()
}

/// The request for a step, without the inputs that `is_in` leaves out.
pub(crate) fn request(
    project: &Project,
    step: &Step,
    given: &[Given],
    is_in: impl Fn(&Given) -> bool,
    is_new: bool,
) -> Result<Value> {
    let Action { kind, name, inputs, args } = action(project, step)?;
    let inputs = inputs.iter().zip(given).filter(|(_, of)| is_in(of));
    let inputs: Vec<Value> = inputs.map(|(name, of)| json!([name, [of.digest, of.here]])).collect();
    Ok(json!({"kind": kind, "target": step.name, "name": name, "args": args, "inputs": inputs, "is_new": is_new}))
}

/// Says beside the place of a step's file that the service has it, and removes one that lies there from another result. What it
/// gives is the note, what the step left there, and where another build put its own note there meanwhile, why the record can not
/// hold.
pub(crate) fn takes(project: &Project, step: &Step, digest: &str) -> Result<Linked> {
    let (part, kind) = step.made.names();
    let there = there_file(&step.output);
    // No other build writes here until the engine lets the step go ([`crate::lock`]).
    project.locks.wait(&crate::lock::of_native(project, &step.output))?;
    if let Some(dir) = there.parent() {
        std::fs::create_dir_all(dir).map_err(|error| on(dir, error))?;
    }
    // First clear, then put: the old note first, then the file that stays on the service now.
    for file in [&there, &step.output] {
        match std::fs::remove_file(file) {
            Err(error) if error.kind() != std::io::ErrorKind::NotFound => return Err(on(file, error)),
            _ => {}
        }
    }
    let new = crate::ended::beside(project, &there, "new");
    std::fs::write(&new, format!("{part}\t{digest}\n")).map_err(|error| on(&new, error))?;
    // As for a file that a step makes here ([`super::run`]): the note is read before it goes to its place, where another build
    // can put its own, and the store keeps it only where it reads these bytes there.
    let left = crate::compile::left_in(&new).map_err(|error| on(&new, error))?;
    let look = crate::compile::renamed(&new, &there).map_err(|error| on(&there, error))?;
    let missing = look.is_none().then(|| format!("its file {} was written by somebody else", there.display()));
    incremental::clock::settle(std::slice::from_ref(&there));
    Ok(Linked {
        outputs: BTreeMap::from([(THERE.to_owned(), output_of(project, kind, &there)?)]),
        left: BTreeMap::from([(THERE.to_owned(), left)]),
        missing: missing.into_iter().collect(),
        ..Linked::default()
    })
}
