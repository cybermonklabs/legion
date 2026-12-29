//! Who has an address is in the kernel's tables of sockets, and those can lack one that is there all the while. The record
//! may never take such a table for the answer.

mod common;

use common::{Scratch, run, settings};
use std::net::{TcpListener, UdpSocket};
use std::os::linux::net::SocketAddrExt;
use std::os::unix::net::{SocketAddr, UnixListener};
use std::path::Path;

const ODD: &str = env!("CARGO_BIN_EXE_odd");

/// Tables with 60 sockets, none of which has an address that a test asks for. With `twice` one of them is there two times, as
/// when others came and went between two reads of the kernel's table: what else such a table lacks, nobody can say.
fn tables(at: &Path, twice: bool) {
    std::fs::create_dir_all(at).expect("the directory");
    let numbers = || (1..=60).chain(twice.then_some(60));
    let inet = |state: &str, wide: usize| {
        let row = |n: u64| {
            format!("{n:4}: 0100007F:0001 00000000:0000 {state} 00000000:00000000 00:00000000 00000000 0 0 {n} 2 0 0")
        };
        let rows = std::iter::once("  sl  local_address rem_address   st".to_owned()).chain(numbers().map(row));
        rows.map(|row| format!("{row:wide$}\n")).collect::<String>()
    };
    let unix: String =
        numbers().map(|n| format!("0000000000000000: 00000002 00000000 00010000 0001 01 {n:5} @x{n:040}\n")).collect();
    let write = |name: &str, text: String| std::fs::write(at.join(name), text).expect("a table");
    write("tcp", inet("0A", 149));
    write("udp", inet("07", 127));
    write("tcp6", inet("0A", 149).lines().take(1).map(|line| format!("{line}\n")).collect());
    write("udp6", inet("07", 127).lines().take(1).map(|line| format!("{line}\n")).collect());
    write("unix", format!("Num       RefCount Protocol Flags    Type St Inode Path\n{unix}"));
}

/// What `odd` prints for these words, and the gaps of its record.
fn odd(scratch: &Scratch, words: &str, planted: Option<&Path>) -> (String, Vec<String>) {
    let mut settings = settings(&scratch.at);
    settings.sockets = planted.map(Path::to_owned);
    settings.results = vec![scratch.at.join("said")];
    settings.variables = vec!["PATH".to_owned()];
    let (_, seen) = run(&scratch.at, &settings, &format!("{ODD} {words} > said"));
    (std::fs::read_to_string(scratch.at.join("said")).expect("what it said"), seen.gaps)
}

#[test]
fn a_table_that_can_lack_somebody_is_no_answer() {
    let scratch = Scratch::new("sockets-torn");
    let (torn, whole) = (scratch.at.join("torn"), scratch.at.join("whole"));
    tables(&torn, true);
    tables(&whole, false);
    let (tcp, udp) = (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap());
    let name = format!("observer-sockets-{}", std::process::id());
    let _held = UnixListener::bind_addr(&SocketAddr::from_abstract_name(&name).unwrap()).unwrap();
    let (tcp, udp) = (tcp.local_addr().unwrap(), udp.local_addr().unwrap());
    // Each stranger holds its address, and the table does not show him.
    let free = {
        let (tcp, udp) = (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap());
        (tcp.local_addr().unwrap(), udp.local_addr().unwrap())
    };
    let mut wrong = Vec::new();
    for (words, who, says) in [
        (format!("bind {tcp}"), tcp.to_string(), "AddrInUse"),
        (format!("bind-udp {udp}"), udp.to_string(), "AddrInUse"),
        (format!("bind-abstract {name}"), format!("unix @{name}"), "AddrInUse"),
        // And here nobody can say whether the one who answers is a stranger.
        (format!("again {}", free.0), free.0.to_string(), ""),
        (format!("again-udp {}", free.1), free.1.to_string(), ""),
        (format!("again-abstract {name}-2"), format!("unix @{name}-2"), ""),
    ] {
        let (said, gaps) = odd(&scratch, &words, Some(&torn));
        assert!(said.contains(says), "{words}: it said {said}");
        if !gaps.iter().any(|gap| gap.starts_with(&format!("network: {who}: "))) {
            wrong.push(format!("{words}: it said {}, and the record has {gaps:?}", said.trim()));
        }
        // The same without the one that is there twice: this table shows all, and then it is an answer.
        let (_, gaps) = odd(&scratch, &words, Some(&whole));
        assert_eq!(gaps, Vec::<String>::new(), "{words}");
    }
    assert!(wrong.is_empty(), "nothing says that the table can lack somebody:\n{}", wrong.join("\n"));
}

#[test]
fn whoever_keeps_an_address_from_the_work_is_a_gap() {
    let scratch = Scratch::new("sockets-kept");
    let one = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
    let (tcp, other) = (TcpListener::bind("127.0.0.1:0").unwrap(), TcpListener::bind(("127.0.0.2", one)).unwrap());
    // It sends to one address only, and still nobody else can have its own.
    let udp = UdpSocket::bind("127.0.0.1:0").unwrap();
    udp.connect(("127.0.0.1", 9)).unwrap();
    let port = |at: std::io::Result<std::net::SocketAddr>| at.unwrap().port();
    let mut wrong = Vec::new();
    for words in [
        format!("bind [::]:{}", port(tcp.local_addr())),
        format!("bind 0.0.0.0:{}", port(other.local_addr())),
        format!("bind-udp {}", udp.local_addr().unwrap()),
        format!("bind-udp 0.0.0.0:{}", port(udp.local_addr())),
    ] {
        let (said, gaps) = odd(&scratch, &words, None);
        if !said.contains("AddrInUse") && words.contains("[::]") {
            println!("no IPv6 here: {said}");
            continue;
        }
        assert!(said.contains("AddrInUse"), "{words}: it said {said}");
        if !gaps.iter().any(|gap| gap.contains("somebody else has the address")) {
            wrong.push(format!("{words}: the record has {gaps:?}"));
        }
    }
    assert!(
        wrong.is_empty(),
        "it was told that the address is taken, and nothing says who has it:\n{}",
        wrong.join("\n")
    );
}

#[test]
fn an_address_that_nobody_keeps_from_the_work_is_no_gap() {
    let scratch = Scratch::new("sockets-free");
    // `0.0.0.0` is each address of IPv4 and none of IPv6.
    let stranger = TcpListener::bind("0.0.0.0:0").unwrap();
    let port = stranger.local_addr().unwrap().port();
    let one = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
    let _other = TcpListener::bind(("127.0.0.2", one)).unwrap();
    for words in [format!("bind [::1]:{port}"), format!("bind 127.0.0.1:{one}")] {
        let (said, gaps) = odd(&scratch, &words, None);
        if !said.contains("Ok") && words.contains("[::1]") {
            println!("no IPv6 here: {said}");
            continue;
        }
        assert!(said.contains("Ok") && gaps.is_empty(), "{words}: it said {said}, and the record has {gaps:?}");
    }
}

#[test]
fn its_own_server_among_many_others_is_no_gap() {
    let scratch = Scratch::new("sockets-many");
    // More than the kernel gives in one read.
    let _held: Vec<_> =
        (0..60).map(|_| (TcpListener::bind("127.0.0.1:0").unwrap(), UdpSocket::bind("127.0.0.1:0").unwrap())).collect();
    for words in ["tcp-own", "udp-own", "port-closed"] {
        let (said, gaps) = odd(&scratch, words, None);
        assert_eq!(gaps, Vec::<String>::new(), "{words}: it said {said}");
    }
}
