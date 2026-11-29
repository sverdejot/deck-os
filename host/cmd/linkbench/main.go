// Command linkbench measures the USB link: it loads both directions for a while and
// counts damaged lines. Stop deckd first. The firmware must be built with the same DECK_BAUD.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sverdejot/deck-os/host/internal/link"
	"github.com/sverdejot/deck-os/host/internal/wire"
)

func main() {
	baud := flag.Int("baud", link.DefaultBaud, "serial speed")
	port := flag.String("port", "", "serial port")
	load := flag.Duration("for", 30*time.Second, "how long")
	size := flag.Int("size", 3900, "bytes of each line's body")
	shotsToo := flag.Bool("shots", true, "ask for screenshots meanwhile (they stall the deck's loop)")
	big := flag.Bool("scene", false, "only time snapshots of the biggest scene (64 objects, 62 KB)")
	flag.Parse()
	l, err := link.Open(link.Options{Port: *port, Baud: *baud, Transport: "usb"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer l.Close()
	var seq uint32
	send := func(verb string, body any) int {
		b, err := wire.Encode(seq, wire.Sys, verb, body)
		if err != nil {
			panic(err)
		}
		seq++
		n, _ := l.Write(b)
		return n
	}
	type stats struct {
		Good, Bad int
		FrameUS   int `json:"frame_us"`
		IntFree   int `json:"int_free"`
		IntBlock  int `json:"int_block"`
		IntMin    int `json:"int_min"`
		PsramFree int `json:"psram_free"`
	}
	ready := make(chan bool, 16)
	pong := make(chan time.Time, 1024)
	st := make(chan stats, 64)
	shot := make(chan bool, 16)
	var rxBytes, rxGood, rxBad atomic.Int64
	go func() {
		r := bufio.NewReaderSize(l, 1<<16)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			m, ok := wire.Decode(line[:len(line)-1])
			if !ok {
				rxBad.Add(1)
				continue
			}
			rxGood.Add(1)
			rxBytes.Add(int64(len(line)))
			switch m.Verb {
			case "hello":
				ready <- true
			case "pong":
				pong <- time.Now()
			case "stats":
				var s stats
				_ = json.Unmarshal(m.Body, &s)
				st <- s
			case "shot":
				if strings.Contains(string(m.Body), `"end":true`) {
					shot <- true
				}
			}
		}
	}()
	up := false
	for range 8 {
		seq = 0
		_, _ = l.Write([]byte("\n"))
		send("hello", map[string]any{"proto": wire.Proto, "version": "bench", "host": "linkbench"})
		select {
		case <-ready:
			up = true
		case <-time.After(1200 * time.Millisecond):
		}
		if up {
			break
		}
	}
	if !up {
		fmt.Printf("%d baud: no deck-os answered (%d damaged lines)\n", *baud, rxBad.Load())
		os.Exit(1)
	}
	time.Sleep(300 * time.Millisecond)
	for len(ready) > 0 {
		<-ready
	}
	// round trips, one at a time
	var rtt []time.Duration
	for range 200 {
		t := time.Now()
		send("ping", map[string]any{})
		select {
		case at := <-pong:
			rtt = append(rtt, at.Sub(t))
		case <-time.After(time.Second):
		}
	}
	slices.Sort(rtt)
	if len(rtt) > 0 {
		fmt.Printf("round trip: p50 %s, p95 %s, max %s (%d of 200)\n", rtt[len(rtt)/2].Round(100*time.Microsecond),
			rtt[len(rtt)*95/100].Round(100*time.Microsecond), rtt[len(rtt)-1].Round(100*time.Microsecond), len(rtt))
	}
	if *big {
		send("apps.begin", map[string]any{})
		send("app", map[string]any{"id": "bench", "name": "bench", "status": "running", "accent": "blue"})
		send("apps.commit", map[string]any{})
		for rev := 1; rev <= 5; rev++ {
			t, n := time.Now(), uint32(0)
			line := func(verb string, body any) {
				b, err := wire.Encode(n, "bench", verb, body)
				if err != nil {
					panic(err)
				}
				n++
				_, _ = l.Write(b)
			}
			line("begin", map[string]any{"rev": rev, "screen": "grid", "home": "grid"})
			line("obj", map[string]any{"id": "grid", "type": "grid"})
			for i := range 63 {
				line("obj", map[string]any{"id": fmt.Sprintf("t%d", i), "type": "tile", "parent": "grid", "title": fmt.Sprintf("tile %d", i),
					"sub": "sub", "state": "idle", "accent": "blue", "mono": "A", "confirm": false, "header": strings.Repeat("y", 850)})
			}
			line("commit", map[string]any{})
			sent := time.Since(t)
			send("ping", map[string]any{"seq": map[string]uint32{"bench": n}})
			select {
			case at := <-pong:
				fmt.Printf("snapshot sent in %s, applied in %s\n", sent.Round(time.Millisecond), at.Sub(t).Round(time.Millisecond))
			case <-time.After(20 * time.Second):
				fmt.Println("no pong")
			}
			time.Sleep(500 * time.Millisecond)
		}
		var s stats
		for t := time.Now(); time.Since(t) < 12*time.Second; time.Sleep(time.Second) {
			send("ping", map[string]any{})
			for len(st) > 0 {
				s = <-st
			}
		}
		fmt.Printf("frame %d µs; internal %d free, %d largest block, %d lowest; %d damaged\n", s.FrameUS, s.IntFree, s.IntBlock, s.IntMin, s.Bad)
		return
	}
	rxBad.Store(0)
	rxGood.Store(0)
	rxBytes.Store(0)
	var first stats
	select {
	case first = <-st:
	case <-time.After(7 * time.Second):
	}
	pad := strings.Repeat("x", *size)
	t0 := time.Now()
	sent, lines := 0, 0
	shots := 0
	if *shotsToo {
		send("shot", map[string]any{})
	}
	for time.Since(t0) < *load {
		sent += send("noop", map[string]any{"pad": pad})
		lines++
		select {
		case <-shot:
			shots++
			send("shot", map[string]any{})
			lines++
		default:
		}
		for len(st) > 1 {
			<-st
		}
	}
	el := time.Since(t0)
	// let the buffers empty, then take the newest counts
	time.Sleep(8 * time.Second)
	send("ping", map[string]any{})
	time.Sleep(6 * time.Second)
	last := first
	for len(st) > 0 {
		last = <-st
	}
	fmt.Printf("%d baud, %s\n", *baud, el.Round(time.Second))
	fmt.Printf("to the deck: %d lines, %d KB/s; the deck counted %d good, %d damaged\n", lines,
		sent/1024/max(1, int(el.Seconds())), last.Good-first.Good, last.Bad-first.Bad)
	fmt.Printf("from the deck: %d good, %d damaged, %d KB, %d screenshots\n", rxGood.Load(), rxBad.Load(), rxBytes.Load()/1024, shots)
	fmt.Printf("memory: internal %d free, %d largest block, %d lowest; PSRAM %d free\n", last.IntFree, last.IntBlock, last.IntMin, last.PsramFree)
}
