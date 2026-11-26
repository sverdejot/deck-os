// Command deckd runs deck-os apps on this Mac and connects them with the deck.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/sverdejot/deck-os/host/internal/hub"
	"github.com/sverdejot/deck-os/host/internal/link"
	"github.com/sverdejot/deck-os/host/internal/mac"
	"github.com/sverdejot/deck-os/host/internal/manifest"
)

// version of the release, set when it is linked.
var version = "dev"

const usage = `deckd runs deck-os apps and connects them with the deck.

  deckd run [flags]            serve the deck (deckd run -h for the flags)
  deckd check                  validate the configuration and the apps
  deckd secret set APP FIELD   store a secret in the Keychain
  deckd install | uninstall    run at login (LaunchAgent)
  deckd forget-deck            forget the Bluetooth deck

While it runs:
  deckd status                 link, firmware and apps
  deckd shot FILE.png          screenshot of the deck
  deckd tap X Y [MS]           touch the deck (MS: how long)
  deckd swipe X0 X1            swipe sideways
  deckd button [MS]            press the side button
`

func home(p ...string) string {
	h, _ := os.UserHomeDir()
	return filepath.Join(append([]string{h}, p...)...)
}

// socket is where a running deckd listens: in its data directory, unless that makes the path longer
// than a Unix socket's may be.
func socket(data string) string {
	if abs, err := filepath.Abs(data); err == nil {
		data = abs
	}
	p := filepath.Join(data, "deckd.sock")
	if len(p) > 100 {
		sum := sha256.Sum256([]byte(p))
		p = filepath.Join(os.TempDir(), fmt.Sprintf("deckd-%x.sock", sum[:6]))
	}
	return p
}

func main() {
	log.SetFlags(log.Ltime)
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := command(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "deckd:", err)
		os.Exit(1)
	}
}

func command(name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	config := fs.String("config", home(".config", "deck-os"), "configuration directory")
	data := fs.String("data", home("Library", "Application Support", "deck-os"), "data directory")
	var o link.Options
	simulate, verbose := false, false
	if name == "run" {
		fs.StringVar(&o.TCP, "sim", "", "connect to a simulator at this address instead of a deck")
		fs.StringVar(&o.Port, "port", "", "serial port (default: the first deck found)")
		fs.IntVar(&o.Baud, "baud", link.DefaultBaud, "serial speed")
		fs.StringVar(&o.Transport, "transport", "auto", "auto, usb or ble")
		fs.BoolVar(&verbose, "v", false, "log damaged lines")
		fs.BoolVar(&simulate, "simulate", false, "apps use sample data and act on nothing")
	}
	_ = fs.Parse(args)
	args = fs.Args()
	sock := socket(*data)
	switch name {
	case "run":
		o.DataDir = *data
		return run(*config, *data, sock, o, simulate, verbose)
	case "check":
		return check(*config)
	case "secret":
		if len(args) != 3 || args[0] != "set" {
			return errors.New("usage: deckd secret set APP FIELD")
		}
		return mac.SetSecret(args[1], args[2])
	case "install":
		return install(*config, *data)
	case "uninstall":
		return uninstall()
	case "forget-deck":
		return link.ForgetBLE(*data)
	case "status", "shot", "tap", "swipe", "button":
		return remote(sock, append([]string{name}, args...))
	case "version":
		fmt.Println(version)
		return nil
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", name)
}

func check(config string) error {
	c, err := manifest.LoadConfig(config)
	if err != nil {
		return err
	}
	apps, errs := manifest.LoadAll(config, c)
	for _, m := range apps {
		if _, err := m.Resolve(c.Apps[m.ID].Settings); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m.ID, err))
		}
		if m.Accent == "aqua" {
			fmt.Printf("%s: aqua is also the system's accent\n", m.ID)
		}
		fmt.Printf("%s %s\n", m.ID, m.Version)
	}
	return errors.Join(errs...)
}

func run(config, data, sock string, o link.Options, simulate, verbose bool) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	if c, err := net.Dial("unix", sock); err == nil {
		_ = c.Close()
		return errors.New("already running")
	}
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := os.Chmod(sock, 0o600); err != nil {
		return err
	}
	abs, err := filepath.Abs(config)
	if err != nil {
		return err
	}
	h := hub.New(hub.Options{
		ConfigDir: abs, DataDir: data, Version: version, Host: mac.Name(), Simulate: simulate, Verbose: verbose, Link: o,
	})
	go serve(l, h)
	done := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		close(done)
	}()
	log.Printf("deckd %s", version)
	h.Run(done)
	return nil
}

func serve(l net.Listener, h *hub.Hub) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			line, err := bufio.NewReader(c).ReadBytes('\n')
			var args []string
			if err != nil || json.Unmarshal(line, &args) != nil || len(args) == 0 {
				return
			}
			out, err := control(h, args)
			r := map[string]any{"out": out}
			if err != nil {
				r["error"] = err.Error()
			}
			_ = json.NewEncoder(c).Encode(r)
		}()
	}
}

func num(args []string, i, def int) int {
	if i < len(args) {
		if n, err := strconv.Atoi(args[i]); err == nil {
			return n
		}
	}
	return def
}

func control(h *hub.Hub, args []string) (any, error) {
	touch := func(x, y int) { h.Inject("touch", map[string]any{"x": x, "y": y}) }
	lift := func() { h.Inject("touch", map[string]any{}) }
	ms := func(n int) { time.Sleep(time.Duration(n) * time.Millisecond) }
	switch args[0] {
	case "status":
		return h.Status(), nil
	case "tap":
		touch(num(args, 1, 240), num(args, 2, 240))
		ms(num(args, 3, 80))
		lift()
	case "swipe":
		x0, x1 := num(args, 1, 380), num(args, 2, 100)
		for i := range 8 {
			touch(x0+(x1-x0)*i/7, 240)
			ms(40)
		}
		lift()
	case "button":
		h.Inject("button", map[string]any{"down": true})
		ms(num(args, 1, 120))
		h.Inject("button", map[string]any{"down": false})
	case "shot":
		b, err := h.Shot(60 * time.Second)
		if err != nil {
			return nil, err
		}
		if len(args) < 2 {
			return nil, errors.New("no file")
		}
		return nil, savePNG(args[1], b)
	default:
		return nil, fmt.Errorf("unknown command %q", args[0])
	}
	return nil, nil
}

func savePNG(path string, runs []byte) error {
	const side = 480
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	at := 0
	for i := 0; i+3 < len(runs); i += 4 {
		n := int(runs[i]) | int(runs[i+1])<<8
		p := uint16(runs[i+2]) | uint16(runs[i+3])<<8
		r, g, b := uint8(p>>11), uint8(p>>5&63), uint8(p&31)
		c := color.RGBA{r<<3 | r>>2, g<<2 | g>>4, b<<3 | b>>2, 255}
		for range n {
			if at < side*side {
				img.SetRGBA(at%side, at/side, c)
			}
			at++
		}
	}
	if at != side*side {
		return fmt.Errorf("incomplete screenshot: %d pixels", at)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

func remote(sock string, args []string) error {
	if len(args) > 1 && args[0] == "shot" {
		p, err := filepath.Abs(args[1])
		if err != nil {
			return err
		}
		args[1] = p
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		return errors.New("deckd is not running")
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(args); err != nil {
		return err
	}
	var r struct {
		Out   any
		Error string
	}
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return err
	}
	if r.Error != "" {
		return errors.New(r.Error)
	}
	if r.Out != nil {
		b, _ := json.MarshalIndent(r.Out, "", "  ")
		fmt.Println(string(b))
	}
	return nil
}
