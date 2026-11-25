package link

// Bluetooth LE link to the deck: the same line protocol as the serial port, over a UART-like
// service with UUIDs of its own (not agent-deck's). The Mac writes to RX and gets the deck's lines as notifications on TX.
//
// CoreBluetooth is reached through cbgo directly, not tinygo.org/x/bluetooth: that package creates
// its central manager when the program starts, which would ask for Bluetooth access on every
// `deckd` command. Here the manager is created the first time the deck is looked for.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tinygo-org/cbgo"
)

var (
	uartService = mustUUID("6465636b-6f73-4001-b5a3-f393e0a9e50e")
	uartRX      = mustUUID("6465636b-6f73-4002-b5a3-f393e0a9e50e") // Mac → deck
	uartTX      = mustUUID("6465636b-6f73-4003-b5a3-f393e0a9e50e") // deck → Mac
)

// ErrBluetoothOff is returned while Bluetooth is off, unsupported or not allowed for deckd.
var ErrBluetoothOff = errors.New("bluetooth unavailable")

// pairTimeout covers the first connection, when macOS asks the user to accept the pairing.
const pairTimeout = 60 * time.Second

func mustUUID(s string) cbgo.UUID {
	u, err := cbgo.ParseUUID(s)
	if err != nil {
		panic(err)
	}
	return u
}

// central is the process' only CoreBluetooth central manager. Its delegate methods run on
// cbgo's serial dispatch queue: they never block, they hand events over on buffered channels.
type central struct {
	cbgo.CentralManagerDelegateBase
	cm      cbgo.CentralManager
	stateCh chan struct{}
	found   chan cbgo.Peripheral
	connect chan error // result of the pending Connect

	mu  sync.Mutex
	cur *BLE // the open link, told when its peripheral disconnects
}

var (
	theCentral *central
	centralMu  sync.Mutex
)

func getCentral() *central {
	centralMu.Lock()
	defer centralMu.Unlock()
	if theCentral == nil {
		c := &central{
			stateCh: make(chan struct{}, 1),
			found:   make(chan cbgo.Peripheral, 8),
			connect: make(chan error, 1),
		}
		c.cm = cbgo.NewCentralManager(nil)
		c.cm.SetDelegate(c)
		theCentral = c
	}
	return theCentral
}

func (c *central) CentralManagerDidUpdateState(cbgo.CentralManager) {
	select {
	case c.stateCh <- struct{}{}:
	default:
	}
}

func (c *central) DidDiscoverPeripheral(_ cbgo.CentralManager, p cbgo.Peripheral, _ cbgo.AdvFields, _ int) {
	select {
	case c.found <- p:
	default:
	}
}

func (c *central) DidConnectPeripheral(cbgo.CentralManager, cbgo.Peripheral) {
	c.connectResult(nil)
}

func (c *central) DidFailToConnectPeripheral(_ cbgo.CentralManager, _ cbgo.Peripheral, err error) {
	if err == nil {
		err = errors.New("connection failed")
	}
	c.connectResult(err)
}

func (c *central) DidDisconnectPeripheral(_ cbgo.CentralManager, p cbgo.Peripheral, err error) {
	c.mu.Lock()
	b := c.cur
	c.mu.Unlock()
	if b != nil && b.prph.Identifier().String() == p.Identifier().String() {
		if err == nil {
			err = errors.New("disconnected")
		}
		b.fail(err)
	}
}

func (c *central) connectResult(err error) {
	select {
	case c.connect <- err:
	default:
	}
}

// ready waits until Bluetooth is on (a fresh manager reports its state a moment after creation).
func (c *central) ready(timeout time.Duration) error {
	deadline := time.After(timeout)
	for {
		switch c.cm.State() {
		case cbgo.ManagerStatePoweredOn:
			return nil
		case cbgo.ManagerStateUnauthorized:
			return fmt.Errorf("%w: not allowed (System Settings → Privacy & Security → Bluetooth)", ErrBluetoothOff)
		case cbgo.ManagerStatePoweredOff:
			return fmt.Errorf("%w: turned off", ErrBluetoothOff)
		case cbgo.ManagerStateUnsupported:
			return fmt.Errorf("%w: not supported", ErrBluetoothOff)
		}
		select {
		case <-c.stateCh:
		case <-deadline:
			return fmt.Errorf("%w: no state after %s", ErrBluetoothOff, timeout)
		}
	}
}

// BLE is one connection to the deck over Bluetooth LE. It reads and writes protocol lines like the
// serial port does.
type BLE struct {
	cbgo.PeripheralDelegateBase
	c        *central
	prph     cbgo.Peripheral
	rx, tx   cbgo.Characteristic
	services chan error
	chars    chan error
	notify   chan error
	written  chan error
	canWrite chan struct{}
	in       chan []byte

	once sync.Once
	done chan struct{}
	err  error

	rest []byte // part of the last notification not read yet
}

// DialBLE finds the deck and connects to it. With a pinned peripheral id (from a previous
// connection, see ID) only that deck is accepted; otherwise the first one advertising the
// service. The first connection pairs: macOS asks the user to accept it.
func DialBLE(pinned string, timeout time.Duration) (*BLE, error) {
	c := getCentral()
	if err := c.ready(5 * time.Second); err != nil {
		return nil, err
	}
	p, err := c.find(pinned, timeout)
	if err != nil {
		return nil, err
	}

	b := &BLE{
		c:        c,
		prph:     p,
		services: make(chan error, 1),
		chars:    make(chan error, 1),
		notify:   make(chan error, 1),
		written:  make(chan error, 1),
		canWrite: make(chan struct{}, 1),
		in:       make(chan []byte, 256),
		done:     make(chan struct{}),
	}
	// drop a result left over from an earlier attempt that timed out
	select {
	case <-c.connect:
	default:
	}
	c.cm.Connect(p, nil)
	select {
	case err := <-c.connect:
		if err != nil {
			return nil, err
		}
	case <-time.After(timeout):
		c.cm.CancelConnect(p)
		return nil, errors.New("deck found but not answering")
	}
	c.mu.Lock()
	c.cur = b
	c.mu.Unlock()
	p.SetDelegate(b)

	if err := b.setup(); err != nil {
		_ = b.Close()
		return nil, err
	}
	return b, nil
}

// find returns the deck's peripheral: the pinned one if macOS still knows it, else by scanning.
func (c *central) find(pinned string, timeout time.Duration) (cbgo.Peripheral, error) {
	if pinned != "" {
		if id, err := cbgo.ParseUUID(pinned); err == nil {
			if ps := c.cm.RetrievePeripheralsWithIdentifiers([]cbgo.UUID{id}); len(ps) > 0 {
				return ps[0], nil
			}
		}
	}
	for len(c.found) > 0 {
		<-c.found
	}
	c.cm.Scan([]cbgo.UUID{uartService}, nil)
	defer c.cm.StopScan()
	deadline := time.After(timeout)
	for {
		select {
		case p := <-c.found:
			if pinned == "" || strings.EqualFold(p.Identifier().String(), pinned) {
				return p, nil
			}
		case <-deadline:
			return cbgo.Peripheral{}, errors.New("no deck in range")
		}
	}
}

// setup finds the UART characteristics, subscribes to TX and makes sure the link is encrypted:
// the deck only talks over an encrypted (bonded) link, so the first write waits for pairing.
func (b *BLE) setup() error {
	b.prph.DiscoverServices([]cbgo.UUID{uartService})
	if err := b.wait(b.services, 10*time.Second, "services"); err != nil {
		return err
	}
	var svc *cbgo.Service
	for _, s := range b.prph.Services() {
		if s.UUID().String() == uartService.String() {
			svc = &s
			break
		}
	}
	if svc == nil {
		return errors.New("not a deck: no UART service")
	}
	b.prph.DiscoverCharacteristics([]cbgo.UUID{uartRX, uartTX}, *svc)
	if err := b.wait(b.chars, 10*time.Second, "characteristics"); err != nil {
		return err
	}
	var haveRX, haveTX bool
	for _, ch := range svc.Characteristics() {
		switch ch.UUID().String() {
		case uartRX.String():
			b.rx, haveRX = ch, true
		case uartTX.String():
			b.tx, haveTX = ch, true
		}
	}
	if !haveRX || !haveTX {
		return errors.New("not a deck: UART characteristics missing")
	}
	b.prph.SetNotify(true, b.tx)
	if err := b.wait(b.notify, pairTimeout, "subscribe"); err != nil {
		return err
	}
	// an empty line, acknowledged: once it lands the link is encrypted (the deck ignores it)
	b.prph.WriteCharacteristic([]byte("\n"), b.rx, true)
	return b.wait(b.written, pairTimeout, "pairing")
}

func (b *BLE) wait(ch chan error, timeout time.Duration, what string) error {
	select {
	case err := <-ch:
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	case <-b.done:
		return fmt.Errorf("%s: %w", what, b.err)
	case <-time.After(timeout):
		return fmt.Errorf("%s: timed out", what)
	}
}

// ID is the deck's peripheral identifier on this Mac, to pin it for the next connections.
func (b *BLE) ID() string { return b.prph.Identifier().String() }

// Done is closed when the link is lost.
func (b *BLE) Done() <-chan struct{} { return b.done }

func (b *BLE) fail(err error) {
	b.once.Do(func() {
		b.err = err
		close(b.done)
	})
}

// Read returns what the deck has sent, waiting for it; io.EOF once the link is lost.
func (b *BLE) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		select {
		case b.rest = <-b.in:
		case <-b.done:
			return 0, io.EOF
		}
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

// Write sends to the deck without acknowledgements, in chunks that fit one packet, pacing on
// CoreBluetooth's flow control.
func (b *BLE) Write(p []byte) (int, error) {
	size := b.prph.MaximumWriteValueLength(false)
	if size < 20 {
		size = 20
	}
	sent := 0
	for sent < len(p) {
		for !b.prph.CanSendWriteWithoutResponse() {
			select {
			case <-b.canWrite:
			case <-time.After(20 * time.Millisecond): // the ready callback can race the check
			case <-b.done:
				return sent, b.err
			}
		}
		select {
		case <-b.done:
			return sent, b.err
		default:
		}
		n := min(size, len(p)-sent)
		b.prph.WriteCharacteristic(p[sent:sent+n], b.rx, false)
		sent += n
	}
	return sent, nil
}

// Close disconnects.
func (b *BLE) Close() error {
	b.c.cm.CancelConnect(b.prph)
	b.c.mu.Lock()
	if b.c.cur == b {
		b.c.cur = nil
	}
	b.c.mu.Unlock()
	b.fail(errors.New("closed"))
	return nil
}

// Peripheral delegate (cbgo's queue: never block).

func (b *BLE) DidDiscoverServices(_ cbgo.Peripheral, err error) { signal(b.services, err) }

func (b *BLE) DidDiscoverCharacteristics(_ cbgo.Peripheral, _ cbgo.Service, err error) {
	signal(b.chars, err)
}

func (b *BLE) DidUpdateNotificationState(_ cbgo.Peripheral, _ cbgo.Characteristic, err error) {
	signal(b.notify, err)
}

func (b *BLE) DidWriteValueForCharacteristic(_ cbgo.Peripheral, _ cbgo.Characteristic, err error) {
	signal(b.written, err)
}

func (b *BLE) IsReadyToSendWriteWithoutResponse(cbgo.Peripheral) {
	select {
	case b.canWrite <- struct{}{}:
	default:
	}
}

func (b *BLE) DidUpdateValueForCharacteristic(_ cbgo.Peripheral, chr cbgo.Characteristic, err error) {
	if err != nil || chr.UUID().String() != uartTX.String() {
		return
	}
	v := append([]byte(nil), chr.Value()...)
	select {
	case b.in <- v:
	default: // the reader is stuck: dropping is better than stalling CoreBluetooth
	}
}

func signal(ch chan error, err error) {
	select {
	case ch <- err:
	default:
	}
}

// Pinning: the first deck this Mac connects to over Bluetooth is remembered, and from then on
// only that one is used, so a device advertising the same service can't pose as the deck.

func pinPath(dataDir string) string { return filepath.Join(dataDir, "ble-deck") }

// PinnedBLE is the identifier of the remembered deck, "" if none.
func PinnedBLE(dataDir string) string {
	b, err := os.ReadFile(pinPath(dataDir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// PinBLE remembers the deck.
func PinBLE(dataDir, id string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(pinPath(dataDir), []byte(id+"\n"), 0o644)
}

// ForgetBLE forgets the remembered deck, so the next one found is paired and pinned.
func ForgetBLE(dataDir string) error {
	if err := os.Remove(pinPath(dataDir)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
