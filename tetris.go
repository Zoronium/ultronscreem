package ultronscreem

import (
	"fmt"
	"math/bits"
	"math/rand/v2"
)

const (
	width, height = 10, 20
	fullRow       = 1<<width - 1
	// From here on the server deals only S and Z. Switching late is beatable: at
	// 9000 the solver in tetris_test.go wins about 1% of games.
	squeezeScore = 5000
	maxMoves     = 5000
)

var targetScore = 10000 // a variable only so a test can reach it

var lineScore = [5]int{0, 40, 100, 300, 1200}

// A shape is one rotation: row bitmasks, top row first, bit 0 = leftmost column.
type shape struct {
	rows []uint16
	w    int
}

const pieceNames = "IOTJLSZ"
const pieceS, pieceZ = 5, 6

var pieces = [7][]shape{
	{{[]uint16{0b1111}, 4}, {[]uint16{1, 1, 1, 1}, 1}},
	{{[]uint16{0b11, 0b11}, 2}},
	{{[]uint16{0b010, 0b111}, 3}, {[]uint16{0b01, 0b11, 0b01}, 2}, {[]uint16{0b111, 0b010}, 3}, {[]uint16{0b10, 0b11, 0b10}, 2}},
	{{[]uint16{0b001, 0b111}, 3}, {[]uint16{0b11, 0b01, 0b01}, 2}, {[]uint16{0b111, 0b100}, 3}, {[]uint16{0b10, 0b10, 0b11}, 2}},
	{{[]uint16{0b100, 0b111}, 3}, {[]uint16{0b01, 0b01, 0b11}, 2}, {[]uint16{0b111, 0b001}, 3}, {[]uint16{0b11, 0b10, 0b10}, 2}},
	{{[]uint16{0b110, 0b011}, 3}, {[]uint16{0b01, 0b11, 0b10}, 2}},
	{{[]uint16{0b011, 0b110}, 3}, {[]uint16{0b10, 0b11, 0b01}, 2}},
}

type board [height]uint16 // row 0 is the top

// drop hard-drops s with its left edge at column x and returns lines cleared.
// ok is false when the piece does not fit at the top.
func (b *board) drop(s shape, x int) (lines int, ok bool) {
	fits := func(y int) bool {
		if y+len(s.rows) > height {
			return false
		}
		for i, r := range s.rows {
			if b[y+i]&(r<<x) != 0 {
				return false
			}
		}
		return true
	}
	if !fits(0) {
		return 0, false
	}
	y := 0
	for fits(y + 1) {
		y++
	}
	for i, r := range s.rows {
		b[y+i] |= r << x
	}
	to := height - 1
	for from := height - 1; from >= 0; from-- {
		if b[from] == fullRow {
			lines++
			continue
		}
		b[to] = b[from]
		to--
	}
	for ; to >= 0; to-- {
		b[to] = 0
	}
	return lines, true
}

// quality rates a board, higher is better: the well-known El-Tetris-style
// weights over aggregate height, holes and bumpiness.
func (b *board) quality() float64 {
	var heights [width]int
	var seen uint16
	holes := 0
	for y, row := range b {
		holes += bits.OnesCount16(seen &^ row)
		for fresh := row &^ seen; fresh != 0; fresh &= fresh - 1 {
			heights[bits.TrailingZeros16(fresh)] = height - y
		}
		seen |= row
	}
	sum, bumps := 0, 0
	for i, h := range heights {
		sum += h
		if i > 0 {
			d := h - heights[i-1]
			bumps += max(d, -d)
		}
	}
	return -0.51*float64(sum) - 0.36*float64(holes) - 0.18*float64(bumps)
}

// best returns the strongest placement of piece p, or ok=false if none fits.
func (b *board) best(p int) (move [2]int, score float64, ok bool) {
	for r, s := range pieces[p] {
		for x := 0; x+s.w <= width; x++ {
			c := *b
			lines, fit := c.drop(s, x)
			if !fit {
				continue
			}
			if q := c.quality() + 0.76*float64(lines); !ok || q > score {
				move, score, ok = [2]int{r, x}, q, true
			}
		}
	}
	return
}

type game struct {
	board board
	score int
	piece int
	over  bool
	rng   *rand.Rand
}

func newGame(seed [32]byte) *game {
	g := &game{rng: rand.New(rand.NewChaCha8(seed))}
	g.deal()
	return g
}

func (g *game) deal() {
	if g.score < squeezeScore {
		g.piece = g.rng.IntN(len(pieces))
	} else {
		_, s, sOK := g.board.best(pieceS)
		_, z, zOK := g.board.best(pieceZ)
		g.piece = pieceS
		if !zOK || sOK && z < s {
			g.piece = pieceZ
		}
		// Always dealing the worse piece can settle into a cycle (ZZSSZ...) that
		// a good player survives forever. Random picks break it.
		if g.rng.IntN(4) == 0 {
			g.piece = pieceS + g.rng.IntN(2)
		}
	}
	_, _, fits := g.board.best(g.piece)
	g.over = !fits
}

func (g *game) play(m [2]int) error {
	r, x := m[0], m[1]
	if g.over {
		return fmt.Errorf("game is over")
	}
	if r < 0 || r >= len(pieces[g.piece]) || x < 0 || x > width-pieces[g.piece][r].w {
		return fmt.Errorf("piece %c cannot be placed at rotation %d, column %d", pieceNames[g.piece], r, x)
	}
	lines, ok := g.board.drop(pieces[g.piece][r], x)
	if !ok {
		g.over = true // topped out
		return nil
	}
	g.score += lineScore[lines]
	g.deal()
	return nil
}
