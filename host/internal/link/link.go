// Package link reaches the deck: USB serial, Bluetooth LE, or the simulator's TCP port.
package link

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

// DefaultBaud of the USB link; the firmware's must match. The fastest that measured clean: 921600
// doesn't get through.
const DefaultBaud = 460800

// The Indicator's ESP32-S3 is behind a CH340 USB-serial chip.
const (
	ch340VID = "1a86"
	ch340PID = "7523"
)

// Link is an open connection to the deck.
type Link struct {
	io.ReadWriteCloser
	Name string
	USB  bool
}

// ErrNone: there is no deck to connect to.
var ErrNone = errors.New("no deck")

// Options say where to look.
type Options struct {
	TCP       string // simulator address; nothing else is tried
	Port      string // serial port override
	Baud      int
	Transport string // auto, usb, ble
	DataDir   string // where the paired deck is remembered
}

// FindPort returns the deck's serial port, "" if it isn't plugged in.
func FindPort(override string) string {
	if override != "" {
		if _, err := os.Stat(override); err == nil {
			return override
		}
		return ""
	}
	if ports, err := enumerator.GetDetailedPortsList(); err == nil {
		for _, p := range ports {
			if p.IsUSB && strings.EqualFold(p.VID, ch340VID) && strings.EqualFold(p.PID, ch340PID) &&
				strings.HasPrefix(p.Name, "/dev/cu.") {
				return p.Name
			}
		}
	}
	if m, _ := filepath.Glob("/dev/cu.usbserial-*"); len(m) > 0 {
		return m[0]
	}
	return ""
}

// Open connects to the deck: the simulator, USB when it is plugged in, else Bluetooth.
func Open(o Options) (*Link, error) {
	if o.TCP != "" {
		c, err := net.DialTimeout("tcp", o.TCP, time.Second)
		if err != nil {
			return nil, errors.Join(ErrNone, err)
		}
		return &Link{c, o.TCP, false}, nil
	}
	if o.Transport != "ble" {
		if name := FindPort(o.Port); name != "" {
			// DTR and RTS drive the board's reset and boot pins: they must stay untouched
			p, err := serial.Open(name, &serial.Mode{
				BaudRate:          o.Baud,
				InitialStatusBits: &serial.ModemOutputBits{DTR: false, RTS: false},
			})
			if err != nil {
				return nil, err
			}
			return &Link{p, name, true}, nil
		}
	}
	if o.Transport != "usb" {
		pinned := PinnedBLE(o.DataDir)
		b, err := DialBLE(pinned, 5*time.Second)
		if err != nil {
			return nil, errors.Join(ErrNone, err)
		}
		if pinned == "" {
			if err := PinBLE(o.DataDir, b.ID()); err != nil {
				_ = b.Close()
				return nil, err
			}
		}
		return &Link{b, "Bluetooth", false}, nil
	}
	return nil, ErrNone
}
