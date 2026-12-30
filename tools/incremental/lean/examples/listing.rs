//! `listing LAKESIDE PROJECT CACHE`: compares what the plug-in knows of each module of a project by the short reply of `lakeside`
//! with the values that Lake itself forms. It prints the modules as Lake has them, and each value that is another one.
use leanplug::project::Project;
use std::path::Path;
use std::process::ExitCode;

fn main() -> ExitCode {
    let given: Vec<String> = std::env::args().skip(1).collect();
    let [lakeside, root, cache] = given.as_slice() else {
        eprintln!("usage: listing LAKESIDE PROJECT CACHE");
        return ExitCode::from(2);
    };
    let [lakeside, root, cache] = [lakeside, root, cache].map(Path::new);
    let loaded = (Project::load(lakeside, root, cache), Project::load_whole(lakeside, root, cache));
    let (short, whole) = match loaded {
        (Ok(short), Ok(whole)) => (short, whole),
        (Err(error), _) | (_, Err(error)) => {
            eprintln!("listing: {error}");
            return ExitCode::from(2);
        }
    };
    let of = |project: &Project| -> Vec<String> {
        let one = |module| {
            let lib = project.lib(module);
            format!("{module:?} in {} {:?} {}", lib.name, lib.package_dir, lib.options)
        };
        project.modules.iter().map(one).collect()
    };
    let (short, whole) = (of(&short), of(&whole));
    whole.iter().for_each(|module| println!("{module}"));
    let another = |at: &usize| short.get(*at) != whole.get(*at);
    let others: Vec<usize> = (0..short.len().max(whole.len())).filter(another).collect();
    for at in &others {
        let text = |all: &[String]| all.get(*at).map_or("not there", |module| module).to_owned();
        println!("another: {}\n  is {}", text(&short), text(&whole));
    }
    println!("{} modules, {} have another value", whole.len(), others.len());
    ExitCode::from(u8::from(!others.is_empty() || whole.is_empty()))
}
