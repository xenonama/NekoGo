// Command png2ico converts one square PNG into a clean multi-size Windows
// ICO file (16, 24, 32, 48, 64, 72, 96, 128 and 256 px). The small entries
// are 32-bit DIBs with an AND mask; the larger ones are PNG-compressed
// (supported since Windows Vista). Every entry is downscaled with an
// area-averaging filter in premultiplied alpha, so no source pixel can be
// rotated, mislabelled or stretched.
//
// Standard library only.
//
// Usage:
//
//	go run ./script/png2ico.go -in gui/frontend/src/assets/app.png -out gui/app.ico
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// icoSizes is the complete icon size set embedded in gui/app.ico. 256 is
// the largest dimension Windows ICO entries can encode (0 in the header).
var icoSizes = []int{16, 24, 32, 48, 64, 72, 96, 128, 256}

func main() {
	in := flag.String("in", "", "input PNG path")
	out := flag.String("out", "", "output ICO path")
	flag.Parse()
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "png2ico:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	if in == "" || out == "" {
		return fmt.Errorf("both -in and -out are required")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("decode PNG: %w", err)
	}
	b := src.Bounds()
	if b.Dx() < 16 || b.Dy() < 16 {
		return fmt.Errorf("PNG is %dx%d, expected at least 16x16", b.Dx(), b.Dy())
	}
	if b.Dx() != b.Dy() {
		return fmt.Errorf("PNG is %dx%d, expected a square icon", b.Dx(), b.Dy())
	}

	type entry struct {
		size int
		data []byte
	}
	entries := make([]entry, 0, len(icoSizes))
	for _, size := range icoSizes {
		img := resizeArea(src, size)
		var payload []byte
		if size <= 48 {
			payload = encodeDIB(img)
		} else {
			var pngBuf bytes.Buffer
			if err := png.Encode(&pngBuf, img); err != nil {
				return fmt.Errorf("encode %dpx PNG: %w", size, err)
			}
			payload = pngBuf.Bytes()
		}
		entries = append(entries, entry{size: size, data: payload})
	}

	buf := new(bytes.Buffer)
	// ICONDIR: reserved=0, type=1 (icon), count.
	buf.Write([]byte{0, 0, 1, 0})
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(entries)))
	offset := 6 + 16*len(entries)
	for _, e := range entries {
		dim := byte(e.size)
		if e.size >= 256 {
			dim = 0 // 0 means 256 in ICO directory entries
		}
		buf.WriteByte(dim) // bWidth
		buf.WriteByte(dim) // bHeight
		buf.WriteByte(0)   // bColorCount (0 = true colour)
		buf.WriteByte(0)   // bReserved
		_ = binary.Write(buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(buf, binary.LittleEndian, uint32(len(e.data)))
		_ = binary.Write(buf, binary.LittleEndian, uint32(offset))
		offset += len(e.data)
	}
	for _, e := range entries {
		buf.Write(e.data)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("png2ico: %s (%dx%d) -> %s (%d entries, %d bytes)\n",
		in, b.Dx(), b.Dy(), out, len(entries), buf.Len())
	return nil
}

// resizeArea downscales src to size x size by exact area averaging in
// premultiplied-alpha space. This preserves edge coverage and avoids the
// colour halos or jagged diagonals a nearest/bilinear point sampler gives
// at 16-48 px.
func resizeArea(src image.Image, size int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	// Copy into a flat straight-alpha RGBA buffer once.
	type px struct{ r, g, b, a float64 }
	srcPix := make([]px, sw*sh)
	const max = float64(0xff) // color.NRGBA channels are 0..255
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			c := color.NRGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)).(color.NRGBA)
			srcPix[y*sw+x] = px{float64(c.R) / max, float64(c.G) / max, float64(c.B) / max, float64(c.A) / max}
		}
	}
	scaleX := float64(sw) / float64(size)
	scaleY := float64(sh) / float64(size)
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	for dy := 0; dy < size; dy++ {
		fy0 := float64(dy) * scaleY
		fy1 := float64(dy+1) * scaleY
		for dx := 0; dx < size; dx++ {
			fx0 := float64(dx) * scaleX
			fx1 := float64(dx+1) * scaleX
			var r, g, b, a, wsum float64
			for sy := int(math.Floor(fy0)); sy < int(math.Ceil(fy1)) && sy < sh; sy++ {
				if sy < 0 {
					continue
				}
				wy := math.Min(fy1, float64(sy+1)) - math.Max(fy0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := int(math.Floor(fx0)); sx < int(math.Ceil(fx1)) && sx < sw; sx++ {
					if sx < 0 {
						continue
					}
					wx := math.Min(fx1, float64(sx+1)) - math.Max(fx0, float64(sx))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					p := srcPix[sy*sw+sx]
					// Accumulate premultiplied colour; weight alpha separately.
					r += p.r * p.a * w
					g += p.g * p.a * w
					b += p.b * p.a * w
					a += p.a * w
					wsum += w
				}
			}
			var nr, ng, nb, na uint8
			if wsum > 0 && a > 0 {
				nr = clamp8(r / a)
				ng = clamp8(g / a)
				nb = clamp8(b / a)
				na = clamp8(a / wsum)
			}
			i := out.PixOffset(dx, dy)
			out.Pix[i+0] = nr
			out.Pix[i+1] = ng
			out.Pix[i+2] = nb
			out.Pix[i+3] = na
		}
	}
	return out
}

func clamp8(v float64) uint8 {
	v = math.Round(v * 255)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// encodeDIB writes a 32-bit BI_RGB bottom-up icon bitmap (BITMAPINFOHEADER
// + BGRA pixel rows + 1-bit AND mask) as used by classic Windows icons for
// the small sizes.
func encodeDIB(img *image.NRGBA) []byte {
	n := img.Bounds().Dx()
	maskStride := ((n + 31) / 32) * 4
	maskSize := maskStride * n
	xorSize := n * n * 4
	buf := new(bytes.Buffer)
	// BITMAPINFOHEADER (40 bytes)
	_ = binary.Write(buf, binary.LittleEndian, uint32(40))
	_ = binary.Write(buf, binary.LittleEndian, int32(n))
	_ = binary.Write(buf, binary.LittleEndian, int32(n*2)) // XOR + AND heights
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(buf, binary.LittleEndian, uint32(0)) // BI_RGB
	_ = binary.Write(buf, binary.LittleEndian, uint32(xorSize+maskSize))
	buf.Write(make([]byte, 16)) // resolution + palette fields = 0
	// XOR pixels, bottom-up BGRA.
	for y := n - 1; y >= 0; y-- {
		for x := 0; x < n; x++ {
			i := img.PixOffset(x, y)
			buf.Write([]byte{img.Pix[i+2], img.Pix[i+1], img.Pix[i+0], img.Pix[i+3]})
		}
	}
	// AND mask, bottom-up, 1 = transparent.
	for y := n - 1; y >= 0; y-- {
		row := make([]byte, maskStride)
		for x := 0; x < n; x++ {
			if img.Pix[img.PixOffset(x, y)+3] == 0 {
				row[x/8] |= 1 << uint(7-x%8)
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}
