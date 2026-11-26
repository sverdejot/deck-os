package main

// Info.plist is linked into the binary: macOS kills a program that uses Bluetooth without
// NSBluetoothAlwaysUsageDescription.

// #cgo LDFLAGS: -Wl,-sectcreate,__TEXT,__info_plist,${SRCDIR}/Info.plist
import "C"
