// Package icon turns an app's PNG into the coverage masks the deck tints.
package icon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/png" // the only format icons come in
	"os"
)

// Icon is the 64x64 mask followed by the 48x48 one, and a hash that names it.
type Icon struct {
	Hash string
	Data []byte
}

// Load reads a square PNG with alpha.
func Load(path string) (Icon, error) {
	f, err := os.Open(path)
	if err != nil {
		return Icon{}, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return Icon{}, err
	}
	b := img.Bounds()
	if b.Dx() != b.Dy() || b.Dx() < 64 {
		return Icon{}, fmt.Errorf("icon is %dx%d, want a square of 128", b.Dx(), b.Dy())
	}
	data := append(mask(img, 64), mask(img, 48)...)
	sum := sha256.Sum256(data)
	return Icon{hex.EncodeToString(sum[:6]), data}, nil
}

// mask averages the alpha of the source pixels under each output pixel.
func mask(img image.Image, n int) []byte {
	const sub = 4
	b := img.Bounds()
	out := make([]byte, 0, n*n)
	for y := range n {
		for x := range n {
			var sum uint32
			for k := range sub * sub {
				sx := b.Min.X + ((x*sub+k%sub)*b.Dx()+b.Dx()/2)/(n*sub)
				sy := b.Min.Y + ((y*sub+k/sub)*b.Dy()+b.Dy()/2)/(n*sub)
				_, _, _, a := img.At(min(sx, b.Max.X-1), min(sy, b.Max.Y-1)).RGBA()
				sum += a >> 8
			}
			out = append(out, byte(sum/(sub*sub)))
		}
	}
	return out
}
