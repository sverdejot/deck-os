// Command agent-deck is a deck-os app: the Claude Code sessions open on this Mac.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

func main() {
	d, err := deck.Connect()
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-deck:", err)
		os.Exit(1)
	}
	var src Source = live{}
	if d.Init.Simulate {
		src = newSample()
	}
	a := NewApp(d, src)
	go func() {
		for {
			a.Poll()
			time.Sleep(time.Second)
		}
	}()
	if err := d.Run(a.Handle); err != nil {
		fmt.Fprintln(os.Stderr, "agent-deck:", err)
		os.Exit(1)
	}
}
