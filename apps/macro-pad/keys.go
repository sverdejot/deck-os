package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework ApplicationServices -framework AppKit
#include <AppKit/AppKit.h>
#include <ApplicationServices/ApplicationServices.h>

static int deck_trusted(void) { return AXIsProcessTrusted(); }

static void deck_key(int code, unsigned long long flags) {
	for (int down = 1; down >= 0; down--) {
		CGEventRef e = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)code, down);
		CGEventSetFlags(e, (CGEventFlags)flags);
		CGEventPost(kCGHIDEventTap, e);
		CFRelease(e);
	}
}

// The keys of the keyboard's top row (brightness, media, volume) are system events, not key codes.
static void deck_media(int key) {
	@autoreleasepool {
		for (int down = 1; down >= 0; down--) {
			int state = down ? 0xa : 0xb;
			NSEvent *e = [NSEvent otherEventWithType:NSEventTypeSystemDefined location:NSZeroPoint
				modifierFlags:(state << 8) timestamp:0 windowNumber:0 context:nil subtype:8
				data1:(key << 16) | (state << 8) data2:-1];
			CGEventPost(kCGHIDEventTap, e.CGEvent);
		}
	}
}
*/
import "C"

import (
	"errors"
	"fmt"
	"strings"
)

var modifiers = map[string]uint64{
	"cmd": 1 << 20, "alt": 1 << 19, "opt": 1 << 19, "ctrl": 1 << 18, "shift": 1 << 17, "fn": 1 << 23,
}

// Virtual key codes of the ANSI layout.
var keyCodes = map[string]int{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13,
	"e": 14, "r": 15, "y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25,
	"7": 26, "-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35, "return": 36,
	"l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42, ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "tab": 48,
	"space": 49, "`": 50, "delete": 51, "escape": 53, "f5": 96, "f6": 97, "f7": 98, "f3": 99, "f8": 100,
	"f9": 101, "f11": 103, "f13": 105, "f14": 107, "f10": 109, "f12": 111, "f15": 113, "home": 115, "pageup": 116,
	"f4": 118, "end": 119, "f2": 120, "pagedown": 121, "f1": 122, "left": 123, "right": 124, "down": 125, "up": 126,
}

// parseKeys reads "cmd+alt+k".
func parseKeys(s string) (mods uint64, key int, err error) {
	parts := strings.Split(strings.ToLower(strings.ReplaceAll(s, " ", "")), "+")
	for _, p := range parts[:len(parts)-1] {
		m, ok := modifiers[p]
		if !ok {
			return 0, 0, fmt.Errorf("unknown modifier %q in %q", p, s)
		}
		mods |= m
	}
	key, ok := keyCodes[parts[len(parts)-1]]
	if !ok {
		return 0, 0, fmt.Errorf("unknown key in %q", s)
	}
	return mods, key, nil
}

func sendKeys(mods uint64, key int) error {
	if C.deck_trusted() == 0 {
		return errors.New("needs Accessibility")
	}
	C.deck_key(C.int(key), C.ulonglong(mods))
	return nil
}

// Key types of IOKit's ev_keymap.h.
var mediaKeys = map[string]int{
	"volume-up": 0, "volume-down": 1, "brightness-up": 2, "brightness-down": 3, "mute": 7,
	"play": 16, "next": 17, "previous": 18, "keyboard-light-up": 21, "keyboard-light-down": 22,
}

func sendMedia(name string) error {
	key, ok := mediaKeys[name]
	if !ok {
		return fmt.Errorf("unknown media key %q", name)
	}
	if C.deck_trusted() == 0 {
		return errors.New("needs Accessibility")
	}
	C.deck_media(C.int(key))
	return nil
}
