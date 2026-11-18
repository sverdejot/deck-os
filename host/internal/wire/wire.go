// Package wire is the line protocol between deckd and the deck:
// seq TAB channel TAB verb TAB json TAB crc16 LF (see docs/protocol.md).
package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

const (
	Proto   = 1
	MaxLine = 4096
	Sys     = "sys"
)

// ErrTooLong is returned for a line over MaxLine.
var ErrTooLong = errors.New("line too long")

// Msg is one line.
type Msg struct {
	Seq     uint32
	Channel string
	Verb    string
	Body    json.RawMessage
}

// CRC16 is CCITT-FALSE.
func CRC16(b []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, c := range b {
		crc ^= uint16(c) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// Encode builds a line, LF included.
func Encode(seq uint32, channel, verb string, body any) ([]byte, error) {
	var j bytes.Buffer
	enc := json.NewEncoder(&j)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	b := fmt.Appendf(nil, "%d\t%s\t%s\t%s", seq, channel, verb, bytes.TrimRight(j.Bytes(), "\n"))
	b = fmt.Appendf(b, "\t%04x\n", CRC16(b))
	if len(b) > MaxLine {
		return nil, ErrTooLong
	}
	return b, nil
}

// Decode parses a line without its LF; ok is false if it is malformed, too long or fails its CRC.
func Decode(line []byte) (m Msg, ok bool) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line)+1 > MaxLine {
		return m, false
	}
	tab := bytes.LastIndexByte(line, '\t')
	if tab < 0 || len(line)-tab-1 != 4 {
		return m, false
	}
	crc, err := strconv.ParseUint(string(line[tab+1:]), 16, 16)
	if err != nil || uint16(crc) != CRC16(line[:tab]) {
		return m, false
	}
	f := bytes.SplitN(line[:tab], []byte("\t"), 4)
	if len(f) != 4 || len(f[1]) == 0 || len(f[2]) == 0 || !json.Valid(f[3]) {
		return m, false
	}
	seq, err := strconv.ParseUint(string(f[0]), 10, 32)
	if err != nil {
		return m, false
	}
	return Msg{uint32(seq), string(f[1]), string(f[2]), bytes.Clone(f[3])}, true
}
