//! Who would answer a connection on this machine, from the kernel's own table of sockets.
//!
//! Not over netlink (sock_diag): a kernel without that module says "no such socket" for every
//! question, in the same words as for a port that nobody has. The Kata kernel is one.

use libc::{EIO, ENOENT, IPPROTO_TCP, IPPROTO_UDP};
use std::collections::HashMap;
use std::io::Read;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, UdpSocket};
use std::sync::Mutex;

/// Whether the address is one of this machine's. The kernel lets a socket take no other.
pub fn is_here(ip: IpAddr) -> bool {
    static KNOWN: Mutex<Option<HashMap<IpAddr, bool>>> = Mutex::new(None);
    if ip.is_loopback() || ip.is_unspecified() {
        return true;
    }
    // Whoever joined a group answers, on any machine.
    if ip.is_multicast() || ip == IpAddr::V4(Ipv4Addr::BROADCAST) {
        return false;
    }
    *KNOWN
        .lock()
        .unwrap()
        .get_or_insert_with(HashMap::new)
        .entry(ip)
        .or_insert_with(|| UdpSocket::bind((ip, 0)).is_ok())
}

/// Whether this is Linux itself. gVisor can not hold a call for somebody else.
static LISTENERS_FIRST: std::sync::LazyLock<bool> = std::sync::LazyLock::new(crate::notify::works);

/// The kernel's numbers of the sockets that a connection to this address can reach: the one that
/// has the very address, else each one that takes any address. Empty where nobody listens. `who`
/// is the process that connects: its network may be one of its own.
pub fn listeners(who: &str, protocol: i32, to: SocketAddr) -> Result<Vec<u64>, i32> {
    let ip = match to.ip() {
        // A connection to the empty address goes to this machine.
        IpAddr::V4(i) if i.is_unspecified() => IpAddr::V4(Ipv4Addr::LOCALHOST),
        IpAddr::V6(i) if i.is_unspecified() => IpAddr::V6(Ipv6Addr::LOCALHOST),
        i => i,
    };
    let (four, six, waits) = match protocol {
        IPPROTO_TCP => ("tcp", "tcp6", 0x0a),
        IPPROTO_UDP => ("udp", "udp6", 0x07),
        _ => return Err(EIO),
    };
    let (mut exact, mut any) = (Vec::new(), Vec::new());
    // An IPv6 socket for any address also takes IPv4 connections.
    for table in [four, six].into_iter().skip(ip.is_ipv6() as usize) {
        let f = match std::fs::File::open(format!("/proc/{who}/net/{table}")) {
            Ok(f) => f,
            Err(e) if e.raw_os_error() == Some(ENOENT) && table == six => continue, // no IPv6 here
            Err(e) => return Err(e.raw_os_error().unwrap_or(EIO)),
        };
        let mut rows = Rows { f, buf: Vec::new() };
        rows.next()?; // the heading
        while let Some(row) = rows.next()? {
            let c: Vec<&str> = row.split_ascii_whitespace().collect();
            let (Some(local), Some(state), Some(inode)) = (c.get(1).and_then(|a| address(a)), c.get(3), c.get(9))
            else {
                return Err(EIO); // a table of another shape says nothing
            };
            if u8::from_str_radix(state, 16) != Ok(waits) {
                // Linux gives the listeners first, and the open connections can be many. gVisor has no order.
                if protocol == IPPROTO_TCP && *LISTENERS_FIRST {
                    break;
                }
                continue;
            }
            let inode = inode.parse().map_err(|_| EIO)?;
            if local.port() != to.port() {
                continue;
            }
            if local.ip() == ip {
                exact.push(inode); // several can share an address, and the kernel picks one of them for each call
            } else if local.ip().is_unspecified() {
                any.push(inode);
            }
        }
    }
    Ok(if exact.is_empty() { any } else { exact })
}

/// The kernel's numbers of the sockets that have this abstract Unix address, and whether each takes calls.
pub fn abstracts(who: &str, name: &[u8]) -> Result<Vec<(u64, bool)>, i32> {
    let table = std::fs::read(format!("/proc/{who}/net/unix")).map_err(|error| error.raw_os_error().unwrap_or(EIO))?;
    // The kernel writes each zero byte of the name as `@`, the first of them too.
    let name: Vec<u8> = [0].iter().chain(name).map(|byte| if *byte == 0 { b'@' } else { *byte }).collect();
    let mut found = Vec::new();
    for row in table.split(|byte| *byte == b'\n').skip(1) {
        // Num: RefCount Protocol Flags Type St Inode Path
        let mut words = row.splitn(8, |byte| *byte == b' ').collect::<Vec<_>>();
        if words.len() < 8 {
            // The number of the inode is written with spaces before it.
            words = row.split(|byte| *byte == b' ').filter(|word| !word.is_empty()).collect();
        }
        let words: Vec<&[u8]> = row.split(|byte| *byte == b' ').filter(|word| !word.is_empty()).collect();
        let Some(inode) = words.get(6).and_then(|word| std::str::from_utf8(word).ok()?.parse().ok()) else { continue };
        if row.ends_with(&name) && words.get(7).is_some_and(|word| name.starts_with(word)) {
            let is_listening = words[3] == b"00010000" || words[4] == b"0002";
            found.push((inode, is_listening));
        }
    }
    Ok(found)
}

/// The rows of a table, read a row's length at a time: the kernel makes only what is asked for, and
/// the rows of open connections cost a walk through all of its table.
struct Rows {
    f: std::fs::File,
    buf: Vec<u8>,
}

impl Rows {
    fn next(&mut self) -> Result<Option<String>, i32> {
        loop {
            if let Some(i) = self.buf.iter().position(|b| *b == b'\n') {
                let row: Vec<u8> = self.buf.drain(..=i).collect();
                return Ok(Some(String::from_utf8_lossy(&row).into_owned()));
            }
            let mut b = [0u8; 150];
            match self.f.read(&mut b).map_err(|e| e.raw_os_error().unwrap_or(EIO))? {
                0 => return Ok(None),
                n => self.buf.extend_from_slice(&b[..n]),
            }
        }
    }
}

/// `0100007F:1F90`: the address in 32-bit words of this machine's order, then the port.
fn address(s: &str) -> Option<SocketAddr> {
    let (ip, port) = s.split_once(':')?;
    let words: Vec<[u8; 4]> = (0..ip.len() / 8)
        .map(|i| u32::from_str_radix(&ip[i * 8..i * 8 + 8], 16).ok().map(u32::to_ne_bytes))
        .collect::<Option<_>>()?;
    let ip: IpAddr = match words.len() {
        1 => words[0].into(),
        4 => <[u8; 16]>::try_from(words.concat()).ok()?.into(),
        _ => return None,
    };
    Some(SocketAddr::new(ip.to_canonical(), u16::from_str_radix(port, 16).ok()?))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::{TcpListener, TcpStream};
    use std::os::fd::AsRawFd;

    fn inode(fd: i32) -> u64 {
        let l = std::fs::read_link(format!("/proc/self/fd/{fd}")).unwrap();
        l.to_str().unwrap()[8..].trim_end_matches(']').parse().unwrap()
    }

    #[test]
    fn finds_the_socket_that_would_answer() {
        let any = TcpListener::bind("0.0.0.0:0").unwrap();
        let port = any.local_addr().unwrap().port();
        let to = SocketAddr::from(([127, 0, 0, 1], port));
        let mine = vec![inode(any.as_raw_fd())];
        let listeners = |p, a| super::listeners("self", p, a);
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine.clone()));
        // An open connection to it changes nothing.
        let _c = TcpStream::connect(to).unwrap();
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine));
        // The port of another protocol is another address.
        assert_eq!(listeners(IPPROTO_UDP, to), Ok(vec![]));
        let udp = UdpSocket::bind("127.0.0.1:0").unwrap();
        assert_eq!(listeners(IPPROTO_UDP, udp.local_addr().unwrap()), Ok(vec![inode(udp.as_raw_fd())]));
        drop(any);
        // A process that another test started at this moment has the socket too, until it runs its program or ends.
        let begin = std::time::Instant::now();
        while listeners(IPPROTO_TCP, to) != Ok(vec![]) {
            assert!(begin.elapsed().as_secs() < 10, "somebody still listens");
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        // The very address wins over any address.
        let one = TcpListener::bind("127.0.0.1:0").unwrap();
        let at = one.local_addr().unwrap();
        assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(one.as_raw_fd())]));
        if let Ok(six) = TcpListener::bind("[::]:0") {
            let at = SocketAddr::from(([127, 0, 0, 1], six.local_addr().unwrap().port()));
            assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(six.as_raw_fd())]));
        }
        assert!(is_here([127, 0, 0, 1].into()) && !is_here([192, 0, 2, 1].into()));
    }
}
