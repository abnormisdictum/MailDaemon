package mfa

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// A minimal QR code encoder: byte mode, error correction level M, versions
// 1-15 (up to 412 bytes), which is plenty for an otpauth:// link.

type qrVersion struct {
	ecPerBlock     int
	g1Blocks, g1DC int // blocks in group 1 and data codewords in each
	g2Blocks, g2DC int
	align          []int
}

var qrVersions = [...]qrVersion{
	1:  {10, 1, 16, 0, 0, nil},
	2:  {16, 1, 28, 0, 0, []int{6, 18}},
	3:  {26, 1, 44, 0, 0, []int{6, 22}},
	4:  {18, 2, 32, 0, 0, []int{6, 26}},
	5:  {24, 2, 43, 0, 0, []int{6, 30}},
	6:  {16, 4, 27, 0, 0, []int{6, 34}},
	7:  {18, 4, 31, 0, 0, []int{6, 22, 38}},
	8:  {22, 2, 38, 2, 39, []int{6, 24, 42}},
	9:  {22, 3, 36, 2, 37, []int{6, 26, 46}},
	10: {26, 4, 43, 1, 44, []int{6, 28, 50}},
	11: {30, 1, 50, 4, 51, []int{6, 30, 54}},
	12: {22, 6, 36, 2, 37, []int{6, 32, 58}},
	13: {22, 8, 37, 1, 38, []int{6, 34, 62}},
	14: {24, 4, 40, 5, 41, []int{6, 26, 46, 66}},
	15: {24, 5, 41, 5, 42, []int{6, 26, 48, 70}},
}

func (v qrVersion) dataCodewords() int { return v.g1Blocks*v.g1DC + v.g2Blocks*v.g2DC }

// QR is a square of modules; true is dark.
type QR struct {
	Size    int
	modules [][]bool
}

// Dark reports whether the module at column x, row y is dark.
func (q *QR) Dark(x, y int) bool { return q.modules[y][x] }

// EncodeQR encodes data as a QR code.
func EncodeQR(data []byte) (*QR, error) {
	ver := 0
	for v := 1; v < len(qrVersions); v++ {
		countBits := 8
		if v >= 10 {
			countBits = 16
		}
		if 4+countBits+8*len(data) <= 8*qrVersions[v].dataCodewords() {
			ver = v
			break
		}
	}
	if ver == 0 {
		return nil, errors.New("qr: data too long")
	}
	v := qrVersions[ver]

	// Bit stream: mode, length, data, terminator, padding.
	var bits []bool
	put := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, val>>i&1 == 1)
		}
	}
	put(0b0100, 4)
	if ver >= 10 {
		put(len(data), 16)
	} else {
		put(len(data), 8)
	}
	for _, b := range data {
		put(int(b), 8)
	}
	capBits := 8 * v.dataCodewords()
	put(0, min(4, capBits-len(bits)))
	put(0, (8-len(bits)%8)%8)
	for pad := 0xEC; len(bits) < capBits; pad ^= 0xEC ^ 0x11 {
		put(pad, 8)
	}
	codewords := make([]byte, len(bits)/8)
	for i, b := range bits {
		if b {
			codewords[i/8] |= 0x80 >> (i % 8)
		}
	}

	// Split into blocks, add error correction, interleave.
	div := rsDivisor(v.ecPerBlock)
	var blocks, ecs [][]byte
	off := 0
	for i := range v.g1Blocks + v.g2Blocks {
		n := v.g1DC
		if i >= v.g1Blocks {
			n = v.g2DC
		}
		blk := codewords[off : off+n]
		off += n
		blocks = append(blocks, blk)
		ecs = append(ecs, rsRemainder(blk, div))
	}
	var final []byte
	for i := range max(v.g1DC, v.g2DC) {
		for _, b := range blocks {
			if i < len(b) {
				final = append(final, b[i])
			}
		}
	}
	for i := range v.ecPerBlock {
		for _, e := range ecs {
			final = append(final, e[i])
		}
	}

	size := 4*ver + 17
	q := &qrBuilder{size: size, mod: grid(size), fn: grid(size)}
	q.functionPatterns(ver, v.align)
	q.placeData(final)

	best, bestScore := -1, 0
	var bestGrid [][]bool
	for mask := range 8 {
		q.applyMask(mask)
		q.formatBits(mask)
		if score := q.penalty(); best < 0 || score < bestScore {
			best, bestScore = mask, score
			bestGrid = clone(q.mod)
		}
		q.applyMask(mask) // undo
	}
	return &QR{Size: size, modules: bestGrid}, nil
}

func grid(n int) [][]bool {
	g := make([][]bool, n)
	for i := range g {
		g[i] = make([]bool, n)
	}
	return g
}

func clone(g [][]bool) [][]bool {
	c := grid(len(g))
	for i := range g {
		copy(c[i], g[i])
	}
	return c
}

type qrBuilder struct {
	size    int
	mod, fn [][]bool // module colors; whether a module is a function pattern
}

func (q *qrBuilder) set(x, y int, dark bool) { q.mod[y][x], q.fn[y][x] = dark, true }

func (q *qrBuilder) functionPatterns(ver int, align []int) {
	n := q.size
	for i := range n {
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	for _, c := range [][2]int{{3, 3}, {n - 4, 3}, {3, n - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x >= 0 && x < n && y >= 0 && y < n {
					d := max(abs(dx), abs(dy))
					q.set(x, y, d != 2 && d != 4)
				}
			}
		}
	}
	last := len(align) - 1
	for i, ax := range align {
		for j, ay := range align {
			if (i == 0 && j == 0) || (i == 0 && j == last) || (i == last && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.set(ax+dx, ay+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	q.formatBits(0) // reserves the format areas
	if ver >= 7 {
		rem := ver
		for range 12 {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		b := ver<<12 | rem
		for i := range 18 {
			dark := b>>i&1 == 1
			a, c := n-11+i%3, i/3
			q.set(a, c, dark)
			q.set(c, a, dark)
		}
	}
}

func (q *qrBuilder) formatBits(mask int) {
	data := 0<<3 | mask // level M
	rem := data
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	b := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return b>>i&1 == 1 }
	n := q.size
	for i := 0; i <= 5; i++ {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true) // the dark module
}

func (q *qrBuilder) placeData(data []byte) {
	n, i := q.size, 0
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		upward := (right+1)&2 == 0
		for vert := range n {
			y := vert
			if upward {
				y = n - 1 - vert
			}
			for j := range 2 {
				x := right - j
				if !q.fn[y][x] && i < len(data)*8 {
					q.mod[y][x] = data[i>>3]>>(7-i&7)&1 == 1
					i++
				}
			}
		}
	}
}

func (q *qrBuilder) applyMask(mask int) {
	for y := range q.size {
		for x := range q.size {
			if q.fn[y][x] {
				continue
			}
			var inv bool
			switch mask {
			case 0:
				inv = (x+y)%2 == 0
			case 1:
				inv = y%2 == 0
			case 2:
				inv = x%3 == 0
			case 3:
				inv = (x+y)%3 == 0
			case 4:
				inv = (x/3+y/2)%2 == 0
			case 5:
				inv = x*y%2+x*y%3 == 0
			case 6:
				inv = (x*y%2+x*y%3)%2 == 0
			case 7:
				inv = ((x+y)%2+x*y%3)%2 == 0
			}
			q.mod[y][x] = q.mod[y][x] != inv
		}
	}
}

// penalty scores a masked symbol by the standard's four rules; lower is better.
func (q *qrBuilder) penalty() int {
	n, score := q.size, 0
	at := func(x, y int, row bool) bool {
		if row {
			return q.mod[y][x]
		}
		return q.mod[x][y]
	}
	for _, row := range []bool{true, false} {
		for y := range n {
			run := 1
			for x := 1; x <= n; x++ {
				if x < n && at(x, y, row) == at(x-1, y, row) {
					run++
					continue
				}
				if run >= 5 {
					score += run - 2
				}
				run = 1
			}
			// Finder-like 1:1:3:1:1 patterns with four light modules on a side.
			for x := 0; x+7 <= n; x++ {
				p := [7]bool{true, false, true, true, true, false, true}
				match := true
				for k := range 7 {
					if at(x+k, y, row) != p[k] {
						match = false
						break
					}
				}
				if !match {
					continue
				}
				light := func(from, to int) bool {
					for k := from; k < to; k++ {
						if k >= 0 && k < n && at(k, y, row) {
							return false
						}
					}
					return true
				}
				if light(x-4, x) || light(x+7, x+11) {
					score += 40
				}
			}
		}
	}
	dark := 0
	for y := range n {
		for x := range n {
			if q.mod[y][x] {
				dark++
			}
			if x+1 < n && y+1 < n {
				c := q.mod[y][x]
				if q.mod[y][x+1] == c && q.mod[y+1][x] == c && q.mod[y+1][x+1] == c {
					score += 3
				}
			}
		}
	}
	total := n * n
	k := (abs(dark*20-total*10) + total - 1) / total
	return score + (k-1)*10
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// ---- Reed-Solomon over GF(256), polynomial 0x11D ----

func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x1D
		z ^= (y >> i & 1) * x
	}
	return z
}

func rsDivisor(degree int) []byte {
	res := make([]byte, degree)
	res[degree-1] = 1
	root := byte(1)
	for range degree {
		for j := range res {
			res[j] = gfMul(res[j], root)
			if j+1 < len(res) {
				res[j] ^= res[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	return res
}

func rsRemainder(data, div []byte) []byte {
	res := make([]byte, len(div))
	for _, b := range data {
		factor := b ^ res[0]
		copy(res, res[1:])
		res[len(res)-1] = 0
		for i := range res {
			res[i] ^= gfMul(div[i], factor)
		}
	}
	return res
}

// SVG renders the code with a four-module quiet zone.
func (q *QR) SVG() string {
	n := q.Size + 8
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, n, n)
	fmt.Fprintf(&sb, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n)
	for y := range q.Size {
		for x := range q.Size {
			if q.modules[y][x] {
				fmt.Fprintf(&sb, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String()
}

// DataURI renders the code as an SVG data: URI for an <img>.
func (q *QR) DataURI() string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(q.SVG()))
}
