// Package hub is deckd's core: it owns the apps' scenes and the conversation with the deck.
// Everything runs on one goroutine (Run); the rest posts work to it.
package hub

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sverdejot/deck-os/host/internal/icon"
	"github.com/sverdejot/deck-os/host/internal/link"
	"github.com/sverdejot/deck-os/host/internal/mac"
	"github.com/sverdejot/deck-os/host/internal/manifest"
	"github.com/sverdejot/deck-os/host/internal/proc"
	"github.com/sverdejot/deck-os/host/internal/scene"
	"github.com/sverdejot/deck-os/host/internal/wire"
	"github.com/sverdejot/deck-os/sdk/go/deck"
)

const (
	keepalive   = 3 * time.Second
	linkTimeout = 7 * time.Second
	helloEvery  = time.Second
	retryEvery  = 2 * time.Second
	reloadEvery = 2 * time.Second
)

// Options of a hub.
type Options struct {
	ConfigDir string
	DataDir   string
	Version   string
	Host      string
	Simulate  bool // apps act on nothing
	Verbose   bool // log the lines that fail their checks
	Link      link.Options
	Timing    proc.Timing
	Locked    func() bool
	Secret    func(app, field string) (string, error)
}

type app struct {
	m     manifest.Manifest
	icon  icon.Icon
	p     *proc.Proc
	info  proc.Info
	scene scene.State
	state string // badge
	text  string
}

// Hub runs the apps and serves the deck.
type Hub struct {
	o       Options
	posts   chan func()
	cfg     manifest.Config
	apps    []*app
	visible string
	locked  bool
	cfgSeen string

	// the link
	l       *link.Link
	out     chan []byte // to the link's writer
	gen     int         // of the connection, to drop what a dead one posts
	up      bool
	lastRX  time.Time
	helloAt time.Time
	seq     map[string]uint32 // next to send, per channel
	rx      map[string]uint32 // next expected
	fw      Firmware
	bad     int
	stats   json.RawMessage
	shot    []byte
	shotTo  chan []byte
	refused string

	stop atomic.Bool
}

// Firmware is what the deck says about itself.
type Firmware struct {
	Proto   int      `json:"proto"`
	FW      string   `json:"fw"`
	W       int      `json:"w"`
	H       int      `json:"h"`
	Widgets []string `json:"widgets"`
	Caps    []string `json:"caps"`
	Icons   []string `json:"icons"`
	Ack     bool     `json:"ack"`
	Device  string   `json:"device"`
}

// New prepares a hub; Run starts it.
func New(o Options) *Hub {
	if o.Timing == (proc.Timing{}) {
		o.Timing = proc.Default
	}
	if o.Locked == nil {
		o.Locked = mac.Locked
	}
	if o.Secret == nil {
		o.Secret = mac.Secret
	}
	return &Hub{o: o, posts: make(chan func(), 256), seq: map[string]uint32{}, rx: map[string]uint32{}}
}

// Do runs f on the hub's goroutine and waits.
func (h *Hub) Do(f func()) {
	done := make(chan struct{})
	h.posts <- func() { f(); close(done) }
	<-done
}

// Run serves until done is closed.
func (h *Hub) Run(done <-chan struct{}) {
	h.reload()
	go h.connect()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var slow time.Time
	for {
		select {
		case f := <-h.posts:
			f()
		case <-tick.C:
			h.tick()
			if time.Since(slow) > reloadEvery {
				slow = time.Now()
				h.reload()
				if l := h.o.Locked(); l != h.locked {
					h.locked = l
					h.power()
				}
			}
		case <-done:
			h.stop.Store(true)
			h.drop("stopping")
			// stopping the apps needs their posts drained
			gone := make(chan struct{})
			apps := h.apps
			go func() {
				for _, a := range apps {
					a.p.Stop()
				}
				close(gone)
			}()
			for {
				select {
				case f := <-h.posts:
					f()
				case <-gone:
					return
				}
			}
		}
	}
}

// ---- apps ------------------------------------------------------------------------------------------

// reload reads the configuration again and applies what changed.
func (h *Hub) reload() {
	cfg, err := manifest.LoadConfig(h.o.ConfigDir)
	if err != nil {
		h.logOnce(err.Error())
		return
	}
	ms, errs := manifest.LoadAll(h.o.ConfigDir, cfg)
	b, _ := json.Marshal([]any{cfg, ms, fmt.Sprint(errs)})
	if string(b) == h.cfgSeen {
		return
	}
	h.cfgSeen = string(b)
	for _, e := range errs {
		log.Print(e)
	}
	h.cfg = cfg
	var next []*app
	for _, m := range ms {
		i := slices.IndexFunc(h.apps, func(a *app) bool { return a.m.ID == m.ID })
		if i < 0 {
			next = append(next, h.start(m))
			continue
		}
		a := h.apps[i]
		was, _ := json.Marshal(a.m)
		is, _ := json.Marshal(m)
		if string(was) != string(is) {
			go a.p.Stop()
			n := h.start(m)
			n.scene = a.scene
			if h.visible == m.ID {
				n.p.Show(true)
			}
			a = n
		} else {
			a.icon = loadIcon(m)
			s, err := m.Resolve(cfg.Apps[m.ID].Settings)
			if err != nil {
				log.Printf("%s: %v", m.ID, err)
			}
			a.p.Send(deck.ToApp{T: "settings", Settings: s})
		}
		next = append(next, a)
	}
	for _, a := range h.apps {
		if !slices.Contains(next, a) {
			log.Printf("%s: removed", a.m.ID)
			go a.p.Stop()
		}
	}
	h.apps = next
	if h.up {
		h.sendIcons()
		h.sendApps()
	}
}

func loadIcon(m manifest.Manifest) icon.Icon {
	if m.Icon == "" {
		return icon.Icon{}
	}
	ic, err := icon.Load(filepath.Join(m.Dir, m.Icon))
	if err != nil {
		log.Printf("%s: icon: %v", m.ID, err)
	}
	return ic
}

func (h *Hub) start(m manifest.Manifest) *app {
	a := &app{m: m, icon: loadIcon(m)}
	a.p = &proc.Proc{
		M: m, LogDir: filepath.Join(h.o.DataDir, "log"), T: h.o.Timing,
		Init:    func() (deck.ToApp, error) { return h.init(a.m) },
		Message: func(f deck.FromApp) { h.posts <- func() { h.fromApp(a, f) } },
		Changed: func(i proc.Info) { h.posts <- func() { h.process(a, i) } },
	}
	a.p.Start()
	return a
}

func (h *Hub) init(m manifest.Manifest) (deck.ToApp, error) {
	var cfg manifest.Config
	h.Do(func() { cfg = h.cfg })
	s, err := m.Resolve(cfg.Apps[m.ID].Settings)
	if err != nil {
		return deck.ToApp{}, err
	}
	secrets := map[string]string{}
	for _, id := range m.Secrets() {
		v, err := h.o.Secret(m.ID, id)
		if err != nil {
			return deck.ToApp{}, err
		}
		secrets[id] = v
	}
	return deck.ToApp{
		T: "init", API: deck.API, App: m.ID, ConfigDir: h.o.ConfigDir, DataDir: h.o.DataDir,
		Simulate: h.o.Simulate, Settings: s, Secrets: secrets,
	}, nil
}

func (h *Hub) process(a *app, i proc.Info) {
	if i.Status != a.info.Status {
		log.Printf("%s: %s %s", a.m.ID, i.Status, i.Err)
	}
	a.info = i
	if i.Status != proc.Running {
		a.state, a.text = "idle", ""
	}
	h.sendApp(a)
}

func (h *Hub) fromApp(a *app, f deck.FromApp) {
	var lines []scene.Line
	var err error
	switch f.T {
	case "scene":
		if f.Scene != nil {
			lines, err = a.scene.Replace(*f.Scene)
		}
	case "set":
		lines, err = a.scene.Set(f.ID, f.Props)
	case "del":
		lines, err = a.scene.Del(f.IDs)
	case "screen":
		lines, err = a.scene.Show(f.Screen)
	case "toast":
		if h.up {
			h.send(wire.Sys, "toast", map[string]any{"app": a.m.ID, "text": f.Text})
		}
	case "badge":
		wait := f.State == "wait" && a.state != "wait"
		a.state, a.text = f.State, f.Text
		h.sendApp(a)
		if wait && h.up && h.cfg.Attention(a.m.ID) {
			h.send(wire.Sys, "attention", map[string]any{"app": a.m.ID, "text": a.m.Name + " needs you"})
		}
	default:
		err = fmt.Errorf("unknown message %q", f.T)
	}
	if err != nil {
		log.Printf("%s: %v", a.m.ID, err)
		return
	}
	if h.up {
		for _, l := range lines {
			h.send(a.m.ID, l.Verb, l.Body)
		}
	}
}

func (h *Hub) app(id string) *app {
	i := slices.IndexFunc(h.apps, func(a *app) bool { return a.m.ID == id })
	if i < 0 {
		return nil
	}
	return h.apps[i]
}

// ---- link ------------------------------------------------------------------------------------------

// connect looks for the deck, hands the connection over and starts again when it ends.
func (h *Hub) connect() {
	last := ""
	for !h.stop.Load() {
		l, err := link.Open(h.o.Link)
		if err != nil {
			if s := err.Error(); s != last {
				log.Printf("waiting for the deck: %v", err)
				last = s
			}
			time.Sleep(retryEvery)
			continue
		}
		last = ""
		log.Printf("connected to %s", l.Name)
		out := make(chan []byte, 512)
		gone := make(chan struct{})
		var gen int
		h.Do(func() { gen = h.attach(l, out) })
		go func() {
			for b := range out {
				if _, err := l.Write(b); err != nil {
					_ = l.Close()
					break
				}
			}
			for range out {
			}
		}()
		go func() {
			defer close(gone)
			r := bufio.NewReaderSize(l, 1<<16)
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				m, ok := wire.Decode(line[:len(line)-1])
				if !ok && h.o.Verbose {
					log.Printf("bad line, %d bytes: %.60q … %.40q", len(line), line, line[max(0, len(line)-40):])
				}
				h.posts <- func() {
					if h.gen == gen && h.l != nil {
						h.line(m, ok)
					}
				}
			}
		}()
		<-gone
		_ = l.Close()
		h.Do(func() {
			if h.gen == gen {
				h.drop("link lost")
			}
		})
		time.Sleep(500 * time.Millisecond)
	}
}

func (h *Hub) attach(l *link.Link, out chan []byte) int {
	h.gen++
	h.l, h.out, h.up, h.lastRX = l, out, false, time.Now()
	h.hello()
	return h.gen
}

// drop forgets the connection.
func (h *Hub) drop(why string) {
	if h.l == nil {
		return
	}
	log.Printf("disconnected: %s", why)
	_ = h.l.Close()
	close(h.out)
	h.l, h.out, h.up = nil, nil, false
	h.show("")
}

func (h *Hub) send(channel, verb string, body any) {
	if h.l == nil {
		return
	}
	b, err := wire.Encode(h.seq[channel], channel, verb, body)
	if err != nil {
		log.Printf("%s %s: %v", channel, verb, err)
		return
	}
	select {
	case h.out <- b:
		h.seq[channel]++
	default:
		// the deck isn't taking lines: let it ask for a snapshot when it does
		h.seq[channel]++
	}
}

// hello starts the handshake over; both sides reset their sequences.
func (h *Hub) hello() {
	h.helloAt = time.Now()
	clear(h.seq)
	clear(h.rx)
	h.send(wire.Sys, "hello", map[string]any{"proto": wire.Proto, "version": h.o.Version, "host": h.o.Host})
}

func (h *Hub) tick() {
	if h.l == nil {
		return
	}
	now := time.Now()
	if !h.up {
		if now.Sub(h.helloAt) > helloEvery {
			h.hello()
		}
		return
	}
	if now.Sub(h.lastRX) > linkTimeout {
		log.Print("the deck stopped answering")
		h.up = false
		h.show("")
		h.hello()
		return
	}
	if now.Sub(h.helloAt) > keepalive {
		h.helloAt = now // also paces the keepalive
		next := map[string]uint32{}
		for _, a := range h.apps {
			if n, ok := h.seq[a.m.ID]; ok {
				next[a.m.ID] = n
			}
		}
		h.send(wire.Sys, "ping", map[string]any{"seq": next})
	}
}

func (h *Hub) line(m wire.Msg, ok bool) {
	if !ok {
		h.bad++ // the boot ROM prints to the same port
		return
	}
	if m.Channel == wire.Sys && m.Verb == "hello" {
		h.helloFrom(m)
		return
	}
	if !h.up {
		return
	}
	h.lastRX = time.Now()
	if n, seen := h.rx[m.Channel]; seen && n != m.Seq {
		log.Printf("%s: lost %d lines from the deck", m.Channel, m.Seq-n)
	}
	h.rx[m.Channel] = m.Seq + 1
	if m.Channel == wire.Sys {
		h.sys(m)
		return
	}
	h.fromDeck(m)
}

func (h *Hub) helloFrom(m wire.Msg) {
	var fw Firmware
	if json.Unmarshal(m.Body, &fw) != nil || fw.Device != "deck-os" {
		return
	}
	if !fw.Ack { // it rebooted, or had given us up
		h.up = false
		h.hello()
		return
	}
	if h.up { // the answer to a hello sent twice: the deck started its sequences over
		clear(h.rx)
		h.rx[wire.Sys] = m.Seq + 1
		return
	}
	h.fw = fw
	if fw.Proto != wire.Proto {
		why := fmt.Sprintf("firmware %s speaks protocol %d, deckd %s speaks %d", fw.FW, fw.Proto, h.o.Version, wire.Proto)
		if why != h.refused {
			log.Print(why)
			h.refused = why
		}
		return
	}
	h.refused = ""
	h.up, h.lastRX = true, time.Now()
	h.rx[wire.Sys] = m.Seq + 1
	log.Printf("deck ready: firmware %s, %dx%d", fw.FW, fw.W, fw.H)
	h.power()
	h.sendApps()
	for _, a := range h.apps {
		h.snapshot(a)
	}
	h.sendIcons()
}

func (h *Hub) power() {
	if h.up {
		h.send(wire.Sys, "power", map[string]any{"locked": h.locked})
	}
}

func (h *Hub) snapshot(a *app) {
	for _, l := range a.scene.Snapshot() {
		h.send(a.m.ID, l.Verb, l.Body)
	}
}

func (h *Hub) sendIcons() {
	for _, a := range h.apps {
		ic := a.icon
		if ic.Hash == "" || slices.Contains(h.fw.Icons, ic.Hash) {
			continue
		}
		h.fw.Icons = append(h.fw.Icons, ic.Hash)
		for off := 0; off < len(ic.Data); off += 2400 {
			part := ic.Data[off:min(off+2400, len(ic.Data))]
			h.send(wire.Sys, "icon", map[string]any{
				"hash": ic.Hash, "off": off, "data": base64.StdEncoding.EncodeToString(part),
			})
		}
	}
}

func (h *Hub) appBody(a *app) map[string]any {
	meta := ""
	switch {
	case a.info.Status == proc.Running:
		meta = "running since " + a.info.Started.Format("15:04")
	case a.info.Crashes > 1:
		meta = fmt.Sprintf("stopped %d times", a.info.Crashes)
	}
	cut := func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:n])
		}
		return s
	}
	return map[string]any{
		"id": a.m.ID, "name": a.m.Name, "short": a.m.ShortName, "accent": a.m.Accent, "mono": a.m.Monogram,
		"icon": a.icon.Hash, "desc": a.m.Description, "version": a.m.Version, "state": a.state, "text": cut(a.text, 60),
		"status": string(a.info.Status), "meta": meta, "error": cut(a.info.Err, 160), "button": a.m.Button,
		"home_after": a.m.HomeAfterMS(),
	}
}

func (h *Hub) sendApps() {
	h.send(wire.Sys, "apps.begin", map[string]any{})
	for _, a := range h.apps {
		h.send(wire.Sys, "app", h.appBody(a))
	}
	h.send(wire.Sys, "apps.commit", map[string]any{})
}

func (h *Hub) sendApp(a *app) {
	if h.up && slices.Contains(h.apps, a) {
		h.send(wire.Sys, "app", h.appBody(a))
	}
}

// show makes an app the visible one, "" for none.
func (h *Hub) show(id string) {
	if id == h.visible {
		return
	}
	if a := h.app(h.visible); a != nil {
		a.p.Show(false)
	}
	h.visible = id
	if a := h.app(id); a != nil {
		a.p.Show(true)
	}
}

func (h *Hub) sys(m wire.Msg) {
	var b struct {
		App     string `json:"app"`
		Channel string `json:"channel"`
		Part    int    `json:"part"`
		Data    string `json:"data"`
		End     bool   `json:"end"`
	}
	_ = json.Unmarshal(m.Body, &b)
	switch m.Verb {
	case "open":
		h.show(b.App)
	case "close":
		if h.visible == b.App {
			h.show("")
		}
	case "restart":
		if a := h.app(b.App); a != nil {
			log.Printf("%s: restart asked from the deck", b.App)
			a.p.Restart()
		}
	case "resync":
		if b.Channel == wire.Sys {
			h.power()
			h.sendApps()
		} else if a := h.app(b.Channel); a != nil {
			h.snapshot(a)
		}
	case "stats":
		h.stats = m.Body
	case "shot":
		if b.Part == 0 {
			h.shot = nil
		}
		d, _ := base64.StdEncoding.DecodeString(b.Data)
		h.shot = append(h.shot, d...)
		if b.End && h.shotTo != nil {
			h.shotTo <- h.shot
			h.shotTo = nil
		}
	}
}

func (h *Hub) fromDeck(m wire.Msg) {
	a := h.app(m.Channel)
	if a == nil {
		return
	}
	switch m.Verb {
	case "home":
		a.p.Send(deck.ToApp{T: "home"})
	case "ev":
		var e struct {
			Obj  string `json:"obj"`
			Kind string `json:"kind"`
			Rev  uint64 `json:"rev"`
		}
		if json.Unmarshal(m.Body, &e) != nil {
			return
		}
		if e.Kind != "button" && !a.scene.Has(e.Obj) {
			log.Printf("%s: %s on %q, which is gone", a.m.ID, e.Kind, e.Obj)
			return
		}
		a.p.Send(deck.ToApp{T: "event", Kind: e.Kind, Obj: e.Obj, Rev: e.Rev, Stale: e.Rev != a.scene.Rev})
	}
}

var lastLog atomic.Value

func (h *Hub) logOnce(s string) {
	if lastLog.Load() != s {
		lastLog.Store(s)
		log.Print(s)
	}
}

// ---- debugging ---------------------------------------------------------------------------------------

// Status is what `deckd status` prints.
func (h *Hub) Status() map[string]any {
	var out map[string]any
	h.Do(func() {
		apps := []map[string]any{}
		for _, a := range h.apps {
			apps = append(apps, map[string]any{"id": a.m.ID, "status": a.info.Status, "error": a.info.Err,
				"badge": a.state, "text": a.text, "rev": a.scene.Rev, "objects": len(a.scene.Objects)})
		}
		name := ""
		if h.l != nil {
			name = h.l.Name
		}
		out = map[string]any{"up": h.up, "link": name, "firmware": h.fw.FW, "visible": h.visible, "bad": h.bad,
			"stats": h.stats, "apps": apps}
	})
	return out
}

// Inject sends a debugging line (touch, button) to the deck.
func (h *Hub) Inject(verb string, body any) {
	h.Do(func() {
		if h.up {
			h.send(wire.Sys, verb, body)
		}
	})
}

// Shot asks the deck for a screenshot: pairs of little-endian uint16, a count and an RGB565 colour.
func (h *Hub) Shot(timeout time.Duration) ([]byte, error) {
	ch := make(chan []byte, 1)
	h.Do(func() {
		h.shotTo = ch
		if h.up {
			h.send(wire.Sys, "shot", map[string]any{})
		}
	})
	select {
	case b := <-ch:
		return b, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("no screenshot after %s", timeout)
	}
}
