// Package mac is what deckd asks macOS.
package mac

/*
#cgo LDFLAGS: -framework CoreGraphics -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>

static int deck_locked(void) {
	CFDictionaryRef d = CGSessionCopyCurrentDictionary();
	if (!d) return 0;
	CFBooleanRef v = CFDictionaryGetValue(d, CFSTR("CGSSessionScreenIsLocked"));
	int locked = v && CFBooleanGetValue(v);
	CFRelease(d);
	return locked;
}
*/
import "C"

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Locked: the screen is locked.
func Locked() bool { return C.deck_locked() != 0 }

// Name of this Mac, short enough for the deck.
func Name() string {
	out, err := exec.Command("scutil", "--get", "ComputerName").Output()
	if n := strings.TrimSpace(string(out)); err == nil && n != "" {
		return n
	}
	return "Mac"
}

func service(app string) string { return "deck-os/" + app }

// Secret reads an app's secret from the Keychain.
func Secret(app, field string) (string, error) {
	out, err := exec.Command("security", "find-generic-password", "-s", service(app), "-a", field, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("no secret %s for %s (deckd secret set %s %s)", field, app, app, field)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// SetSecret asks for a secret on the terminal (it never travels in arguments) and stores it.
func SetSecret(app, field string) error {
	c := exec.Command("security", "add-generic-password", "-U", "-s", service(app), "-a", field, "-w")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}
