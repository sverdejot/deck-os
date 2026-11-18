package wire

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// The same vectors run against the deck's implementation (crates/deck-ui/tests/wire.rs).
func TestVectors(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		CRC   [][2]string
		Lines []struct {
			Name, Line, Raw, CRC, Channel, Verb string
			Pad                                 int
			OK                                  bool
			Seq                                 uint32
			Body                                any
		}
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.CRC {
		if got := fmt.Sprintf("%04x", CRC16([]byte(c[0]))); got != c[1] {
			t.Errorf("crc(%q) = %s, want %s", c[0], got, c[1])
		}
	}
	for _, l := range v.Lines {
		line := l.Line
		if l.Pad > 0 {
			line = "0\ta\tb\t\"\""
			line = strings.Replace(line, `""`, `"`+strings.Repeat("x", l.Pad-len(line)-6)+`"`, 1)
		}
		crc := l.CRC
		if crc == "" {
			crc = fmt.Sprintf("%04x", CRC16([]byte(line)))
		}
		line += "\t" + crc
		if l.Raw != "" {
			line = l.Raw
		}
		m, ok := Decode([]byte(line))
		if ok != l.OK {
			t.Errorf("%s: ok = %v", l.Name, ok)
			continue
		}
		if !ok || l.Pad > 0 {
			continue
		}
		var body any
		_ = json.Unmarshal(m.Body, &body)
		if m.Seq != l.Seq || m.Channel != l.Channel || m.Verb != l.Verb || !reflect.DeepEqual(body, l.Body) {
			t.Errorf("%s: got %+v", l.Name, m)
		}
		again, err := Encode(m.Seq, m.Channel, m.Verb, m.Body)
		if err != nil {
			t.Errorf("%s: %v", l.Name, err)
		} else if m2, ok := Decode(again[:len(again)-1]); !ok || m2.Seq != m.Seq {
			t.Errorf("%s: does not round-trip", l.Name)
		}
	}
}
