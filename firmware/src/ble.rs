//! Bluetooth LE link to the Mac: the same line protocol as the serial port, carried over a
//! UART-like service with UUIDs of its own. The Mac writes to RX; the deck notifies on TX.
//!
//! Both characteristics need an encrypted link, so the first connection pairs (Just Works) and
//! bonds; the bond is kept in NVS and later connections re-encrypt without asking. Nothing is
//! notified before the link is encrypted.

use std::collections::VecDeque;
use std::sync::{Arc, Mutex};

use esp32_nimble::enums::{AuthReq, SecurityIOCap};
use esp32_nimble::utilities::mutex::Mutex as NimbleMutex;
use esp32_nimble::{uuid128, BLEAddress, BLEAdvertisementData, BLECharacteristic, BLEDevice, NimbleProperties};

/// Advertised name; the Mac looks for the service UUID, not this.
const NAME: &str = "deck-os";
/// Bytes from the Mac kept until the main loop reads them (a snapshot is several KB).
const RX_MAX: usize = 32768;

#[derive(Default)]
struct Link {
    /// connection handle, once the Mac is subscribed and the link encrypted
    peer: Option<u16>,
    rx: VecDeque<u8>,
    /// the paired Mac; with one, nobody else may pair
    bonds: Vec<BLEAddress>,
    /// connection being turned away
    refused: Option<u16>,
}

pub struct Ble {
    link: Arc<Mutex<Link>>,
    tx: Arc<NimbleMutex<BLECharacteristic>>,
}

impl Link {
    /// Checks who just paired: the first Mac stays, a later one is undone.
    fn admit(&mut self) -> bool {
        let device = BLEDevice::take();
        let now = device.bonded_addresses().unwrap_or_default();
        if self.bonds.is_empty() {
            self.bonds = now;
            return true;
        }
        let mut ok = true;
        for a in now.iter().filter(|a| !self.bonds.contains(a)) {
            let _ = device.delete_bond(a);
            ok = false;
        }
        ok
    }
}

impl Ble {
    pub fn start() -> anyhow::Result<Self> {
        let device = BLEDevice::take();
        device
            .security()
            .set_auth(AuthReq::Bond | AuthReq::Sc)
            .set_io_cap(SecurityIOCap::NoInputNoOutput)
            .resolve_rpa();
        // a summary line is up to ~2 KB: fewer, bigger packets when the Mac agrees
        device.set_preferred_mtu(517)?;

        let bonds = device.bonded_addresses().unwrap_or_default();
        let link = Arc::new(Mutex::new(Link { bonds, ..Link::default() }));
        let server = device.get_server();
        server.on_connect(|server, desc| {
            // 15-30 ms interval, no latency, 4 s supervision timeout
            let _ = server.update_conn_params(desc.conn_handle(), 12, 24, 0, 400);
        });
        let l = link.clone();
        server.on_disconnect(move |desc, _| {
            let mut link = l.lock().unwrap();
            if link.peer == Some(desc.conn_handle()) {
                link.peer = None;
            }
            if link.refused == Some(desc.conn_handle()) {
                link.refused = None;
            }
            link.rx.clear(); // drop a half-received line
        });

        let service = server.create_service(uuid128!("6465636b-6f73-4001-b5a3-f393e0a9e50e"));
        let rx = service.lock().create_characteristic(
            uuid128!("6465636b-6f73-4002-b5a3-f393e0a9e50e"),
            NimbleProperties::WRITE | NimbleProperties::WRITE_NO_RSP | NimbleProperties::WRITE_ENC,
        );
        let l = link.clone();
        rx.lock().on_write(move |args| {
            let mut link = l.lock().unwrap();
            if link.refused == Some(args.desc().conn_handle()) {
                return;
            }
            let room = RX_MAX.saturating_sub(link.rx.len());
            let data = args.recv_data();
            link.rx.extend(&data[..data.len().min(room)]);
        });

        // READ_ENC: subscribing starts pairing/encryption (esp32-nimble asks for it)
        let tx = service.lock().create_characteristic(
            uuid128!("6465636b-6f73-4003-b5a3-f393e0a9e50e"),
            NimbleProperties::READ | NimbleProperties::READ_ENC | NimbleProperties::NOTIFY,
        );
        let l = link.clone();
        tx.lock().on_subscribe(move |_, desc, sub| {
            let mut link = l.lock().unwrap();
            if sub.is_empty() {
                link.peer = None;
            } else if desc.encrypted() && link.refused != Some(desc.conn_handle()) {
                link.peer = Some(desc.conn_handle());
            }
        });
        // subscribed before encryption (first pairing): start sending once it is encrypted
        let (l, t) = (link.clone(), tx.clone());
        server.on_authentication_complete(move |server, desc, result| {
            if result.is_ok() && !l.lock().unwrap().admit() {
                let mut link = l.lock().unwrap();
                link.refused = Some(desc.conn_handle());
                link.peer = None;
                drop(link);
                let _ = server.disconnect(desc.conn_handle());
                return;
            }
            if result.is_ok() && t.lock().subscribed_count() > 0 {
                l.lock().unwrap().peer = Some(desc.conn_handle());
            }
        });

        let adv = device.get_advertising();
        adv.lock().set_data(
            BLEAdvertisementData::new().name(NAME).add_service_uuid(uuid128!("6465636b-6f73-4001-b5a3-f393e0a9e50e")),
        )?;
        adv.lock().start()?;
        Ok(Ble { link, tx })
    }

    /// Forgets the paired Mac.
    pub fn forget(&self) {
        self.link.lock().unwrap().bonds.clear();
        let _ = BLEDevice::take().delete_all_bonds();
    }

    /// Whether a Mac is connected and the link encrypted.
    pub fn connected(&self) -> bool {
        self.link.lock().unwrap().peer.is_some()
    }

    /// Whatever the Mac has written, without blocking.
    pub fn read(&self, buf: &mut [u8]) -> usize {
        let mut link = self.link.lock().unwrap();
        let n = buf.len().min(link.rx.len());
        for (b, v) in buf.iter_mut().zip(link.rx.drain(..n)) {
            *b = v;
        }
        n
    }

    /// Sends to the Mac if it is connected (and the link encrypted); dropped otherwise.
    pub fn write(&self, data: &[u8]) {
        let Some(conn) = self.link.lock().unwrap().peer else {
            return;
        };
        // SAFETY: plain NimBLE getter; 0 for a handle that is gone
        let size = (unsafe { esp_idf_svc::sys::ble_att_mtu(conn) } as usize).saturating_sub(3).max(20);
        let tx = self.tx.lock();
        for chunk in data.chunks(size) {
            if tx.notify_with(chunk, conn).is_err() {
                return;
            }
        }
    }
}
