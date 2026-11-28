// Command macro-pad is a deck-os app: buttons for the active Mac app, set up in macro-pad.toml.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

func main() {
	a, err := deck.Connect()
	if err != nil {
		fmt.Fprintln(os.Stderr, "macro-pad:", err)
		os.Exit(1)
	}
	timeout := 30 * time.Second
	switch v := a.Init.Settings["shell_timeout"].(type) {
	case float64:
		if v > 0 {
			timeout = time.Duration(v * float64(time.Second))
		}
	}
	var r Runner = real{timeout}
	front := frontApp
	if a.Init.Simulate {
		r = simulated{}
		// the "active app" of a simulation is whatever this file says
		path := filepath.Join(a.Init.ConfigDir, "front-app")
		front = func() string {
			b, _ := os.ReadFile(path)
			return strings.TrimSpace(string(b))
		}
	}
	p := NewPad(a, r)
	path := filepath.Join(a.Init.ConfigDir, "macro-pad.toml")
	p.Configure(Load(path))
	go func() {
		seen := modTime(path)
		for n := 0; ; n++ {
			p.Front(front())
			if n%4 == 0 {
				if t := modTime(path); t != seen {
					seen = t
					p.Configure(Load(path))
				}
			}
			time.Sleep(400 * time.Millisecond)
		}
	}()
	if err := a.Run(p.Handle); err != nil {
		fmt.Fprintln(os.Stderr, "macro-pad:", err)
		os.Exit(1)
	}
}

func modTime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

var bundleRE = regexp.MustCompile(`(?i)"(?:CF|LS)?bundleid(?:entifier)?"="([^"]+)"`)

// frontApp is the bundle id of the active app.
func frontApp() string {
	asn, err := exec.Command("/usr/bin/lsappinfo", "front").Output()
	if err != nil {
		return ""
	}
	out, err := exec.Command("/usr/bin/lsappinfo", "info", "-only", "bundleid", strings.TrimSpace(string(asn))).Output()
	if err != nil {
		return ""
	}
	if m := bundleRE.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return ""
}
