// Package proc runs an app's process: starts it, talks JSON lines with it, restarts it when it
// dies and kills it when it hangs.
package proc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sverdejot/deck-os/host/internal/manifest"
	"github.com/sverdejot/deck-os/sdk/go/deck"
)

// Timing of the lifecycle; tests shorten it.
type Timing struct {
	BackoffMin, BackoffMax time.Duration
	Crashes                int // this many…
	CrashWindow            time.Duration
	PingEvery, PingTimeout time.Duration
	TermGrace              time.Duration
	Linger                 time.Duration // a foreground app lives on this long after it is hidden
}

// Default timing.
var Default = Timing{
	BackoffMin: time.Second, BackoffMax: 30 * time.Second,
	Crashes: 5, CrashWindow: 5 * time.Minute,
	PingEvery: 3 * time.Second, PingTimeout: 10 * time.Second,
	TermGrace: 3 * time.Second, Linger: 30 * time.Second,
}

// Status of an app's process.
type Status string

const (
	Stopped Status = "stopped"
	Running Status = "running"
	Error   Status = "error"
)

// Info is what the launcher tells about the process.
type Info struct {
	Status  Status
	Err     string
	Started time.Time
	Crashes int
}

// Proc supervises one app.
type Proc struct {
	M      manifest.Manifest
	LogDir string
	T      Timing
	// Init builds the first message for a new process.
	Init func() (deck.ToApp, error)
	// Message and Changed run on the supervisor's goroutine: hand over and return.
	Message func(deck.FromApp)
	Changed func(Info)

	mu      sync.Mutex
	wanted  bool // should be running
	visible bool
	reset   bool // start over from an error
	hideAt  time.Time
	stdin   io.Writer
	wake    chan struct{}
	quit    chan struct{}
	done    chan struct{}
}

// Start begins supervising.
func (p *Proc) Start() {
	p.wake = make(chan struct{}, 1)
	p.quit = make(chan struct{})
	p.done = make(chan struct{})
	p.wanted = p.M.Lifecycle == "always"
	go p.run()
}

// Stop ends the process and the supervision.
func (p *Proc) Stop() {
	close(p.quit)
	<-p.done
}

// Show tells whether the app is on view.
func (p *Proc) Show(visible bool) {
	p.mu.Lock()
	p.visible = visible
	if visible {
		p.wanted = true
	} else {
		p.hideAt = time.Now()
	}
	p.mu.Unlock()
	p.poke()
	if visible {
		p.Send(deck.ToApp{T: "appear"})
	} else {
		p.Send(deck.ToApp{T: "disappear"})
	}
}

// Restart kills the process, if any, and starts it again, whatever happened before.
func (p *Proc) Restart() {
	p.mu.Lock()
	p.wanted, p.reset = true, true
	p.mu.Unlock()
	p.poke()
}

// Send writes to the process; dropped if it isn't running.
func (p *Proc) Send(m deck.ToApp) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stdin != nil {
		_, _ = p.stdin.Write(append(b, '\n'))
	}
}

func (p *Proc) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Proc) sleep(d time.Duration) (woken bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return false
	case <-p.wake:
		return true
	case <-p.quit:
		return true
	}
}

func (p *Proc) quitting() bool {
	select {
	case <-p.quit:
		return true
	default:
		return false
	}
}

func (p *Proc) run() {
	defer close(p.done)
	var crashes []time.Time
	backoff := p.T.BackoffMin
	info := Info{Status: Stopped}
	p.Changed(info)
	for !p.quitting() {
		p.mu.Lock()
		want := p.wanted && (info.Status != Error || p.reset)
		if want && p.reset {
			p.reset = false
			crashes, backoff = nil, p.T.BackoffMin
		}
		p.mu.Unlock()
		if !want {
			p.sleep(time.Hour)
			continue
		}
		began := time.Now()
		info = Info{Status: Running, Started: began, Err: info.Err}
		err := p.once(func() { p.Changed(info) })
		if p.quitting() {
			break
		}
		p.mu.Lock()
		asked := p.reset || !p.wanted
		p.mu.Unlock()
		if asked {
			info = Info{Status: Stopped}
			p.Changed(info)
			continue
		}
		now := time.Now()
		if now.Sub(began) > p.T.CrashWindow {
			backoff = p.T.BackoffMin
		}
		crashes = append(crashes, now)
		for len(crashes) > 0 && now.Sub(crashes[0]) > p.T.CrashWindow {
			crashes = crashes[1:]
		}
		info = Info{Status: Stopped, Err: err.Error(), Crashes: len(crashes)}
		if len(crashes) >= p.T.Crashes {
			info.Status = Error
			p.Changed(info)
			continue
		}
		p.Changed(info)
		p.sleep(backoff)
		backoff = min(backoff*2, p.T.BackoffMax)
	}
	info.Status = Stopped
	p.Changed(info)
}

// once runs the process until it ends, and says why it did.
func (p *Proc) once(started func()) error {
	init, err := p.Init()
	if err != nil {
		return err
	}
	name := p.M.Command[0]
	if strings.HasPrefix(name, ".") || strings.Contains(name, "/") && !filepath.IsAbs(name) {
		name = filepath.Join(p.M.Dir, name)
	}
	cmd := exec.Command(name, p.M.Command[1:]...)
	cmd.Dir = p.M.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so its children die with it
	if err := os.MkdirAll(p.LogDir, 0o755); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(p.LogDir, p.M.ID+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd.Stderr = logf
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// writes never block the hub: a stuck app is cut off instead
	q := &queue{ch: make(chan []byte, 256)}
	go q.drain(in)
	p.mu.Lock()
	p.stdin = q
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.stdin = nil
		p.mu.Unlock()
		close(q.ch)
	}()
	p.Send(init)
	p.mu.Lock()
	visible := p.visible
	p.mu.Unlock()
	if visible {
		p.Send(deck.ToApp{T: "appear"})
	}
	started()

	pong := make(chan struct{}, 1)
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var m deck.FromApp
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				fmt.Fprintf(logf, "deckd: bad message: %v\n", err)
				continue
			}
			if m.T == "pong" {
				select {
				case pong <- struct{}{}:
				default:
				}
				continue
			}
			p.Message(m)
		}
	}()
	exited := make(chan error, 1)
	go func() {
		<-read
		exited <- cmd.Wait()
	}()

	ping := time.NewTicker(p.T.PingEvery)
	defer ping.Stop()
	last := time.Now()
	for {
		select {
		case err := <-exited:
			if err == nil {
				return fmt.Errorf("exit status 0")
			}
			return err
		case <-pong:
			last = time.Now()
		case <-ping.C:
			if time.Since(last) > p.T.PingTimeout {
				p.kill(cmd, exited)
				return fmt.Errorf("stopped responding")
			}
			p.Send(deck.ToApp{T: "ping"})
		case <-p.wake:
		case <-p.quit:
			p.kill(cmd, exited)
			return nil
		}
		p.mu.Lock()
		if p.M.Lifecycle == "foreground" && !p.visible && time.Since(p.hideAt) > p.T.Linger {
			p.wanted = false
		}
		stop := p.reset || !p.wanted
		p.mu.Unlock()
		if stop {
			p.kill(cmd, exited)
			return nil
		}
	}
}

// kill ends the process group: SIGTERM, and SIGKILL if it doesn't go.
func (p *Proc) kill(cmd *exec.Cmd, exited <-chan error) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-exited:
		return
	case <-time.After(p.T.TermGrace):
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	<-exited
}

type queue struct{ ch chan []byte }

func (q *queue) Write(b []byte) (int, error) {
	select {
	case q.ch <- b:
	default: // the app isn't reading: the ping will catch it
	}
	return len(b), nil
}

func (q *queue) drain(w io.WriteCloser) {
	for b := range q.ch {
		if _, err := w.Write(b); err != nil {
			break
		}
	}
	_ = w.Close()
	for range q.ch {
	}
}
