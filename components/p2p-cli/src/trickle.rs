//! An independent ICE path for networks sensitive to which end probes first.
//! The answerer can send checks on the primary sockets before the offerer
//! gets its SDP. Reverse that order on a fresh pair, without a delay or any
//! assumption about which platform or NAT is on either side.
use crate::{
    signaling::{Config, Worker},
    transfer::Socket,
};
use std::net::SocketAddr;
use str0m::{Candidate, CandidateKind, Rtc, net::Protocol};

#[derive(Default)]
pub struct Trickle {
    worker: Option<Worker>,
    pending: Option<(Socket, Candidate, bool)>,
    publish_after_send: Option<(SocketAddr, SocketAddr, String)>,
}

impl Trickle {
    pub fn start(config: &Config, socket: Socket, offerer: bool) -> Self {
        let Some(local) = socket
            .mapped
            .and_then(|addr| Candidate::server_reflexive(addr, socket.base, "udp").ok())
        else {
            return Self::default();
        };
        // Do not give the answerer our address until we have actually sent
        // a connectivity check to its extra mapping.
        let outgoing = (!offerer).then(|| local.to_sdp_string());
        Self {
            worker: Some(Worker::receive_candidate(config.clone(), outgoing)),
            pending: Some((socket, local, offerer)),
            publish_after_send: None,
        }
    }

    pub fn poll(&mut self, rtc: &mut Rtc, sockets: &mut Vec<Socket>) -> bool {
        let Some(result) = self.worker.as_mut().and_then(Worker::result) else {
            return false;
        };
        self.worker = None;
        let Some((socket, local, offerer)) = self.pending.take() else {
            return false;
        };
        // Supplemental signaling is optional. Its failure must not tear
        // down a primary connection (including a LAN-only peer).
        let Ok(value) = result else { return false };
        let Ok(remote) = Candidate::from_sdp_string(&value) else {
            return false;
        };
        if remote.kind() != CandidateKind::ServerReflexive
            || remote.proto() != Protocol::Udp
            || !remote.addr().is_ipv4()
        {
            return false;
        }
        // str0m authenticates inbound checks against the local host address.
        // Only the public mapping is signaled to the other endpoint.
        let Ok(host) = Candidate::host(socket.base, "udp") else {
            return false;
        };
        if rtc.add_local_candidate(host).is_none() {
            return false;
        }
        if offerer {
            self.publish_after_send = Some((socket.base, remote.addr(), local.to_sdp_string()));
        }
        rtc.add_local_candidate(local);
        sockets.push(socket);
        rtc.add_remote_candidate(remote);
        true
    }

    pub fn sent(&mut self, config: &Config, from: SocketAddr, to: SocketAddr) {
        if let Some((_, _, sdp)) = self
            .publish_after_send
            .take_if(|(local, remote, _)| *local == from && *remote == to)
        {
            self.worker = Some(Worker::publish_candidate(config.clone(), sdp));
        }
    }

    pub fn cancel(&mut self) {
        if let Some(worker) = &self.worker {
            worker.cancel();
        }
        self.pending = None;
        self.publish_after_send = None;
    }
}
