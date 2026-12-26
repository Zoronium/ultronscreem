package ultronscreem

import (
	"encoding/binary"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// solve plays with two-ply lookahead: for each placement it assumes the dealer
// answers with the worse of S and Z. It knows the squeeze rule, so it is a
// stronger opponent than an agent that has to discover it.
func solve(g *game) [2]int {
	var move [2]int
	top, found := 0.0, false
	for r, s := range pieces[g.piece] {
		for x := 0; x+s.w <= width; x++ {
			b := g.board
			lines, ok := b.drop(s, x)
			if !ok {
				continue
			}
			_, sq, sOK := b.best(pieceS)
			_, zq, zOK := b.best(pieceZ)
			q := min(sq, zq) + 0.76*float64(lines)
			if !sOK || !zOK {
				q = -1e9
			}
			if !found || q > top {
				move, top, found = [2]int{r, x}, q, true
			}
		}
	}
	return move
}

func TestSolverCannotWin(t *testing.T) {
	games := 200
	if testing.Short() {
		games = 20
	}
	if n, err := strconv.Atoi(os.Getenv("GAMES")); err == nil && n > 0 {
		games = n
	}
	type result struct {
		score, moves int
		squeezed     bool
	}
	results := make([]result, games)
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, runtime.NumCPU()-1))
	for i := range games {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			var seed [32]byte
			binary.LittleEndian.PutUint64(seed[:], uint64(i))
			g, res := newGame(seed), &results[i]
			for ; !g.over && g.score < targetScore && res.moves < maxMoves; res.moves++ {
				if err := g.play(solve(g)); err != nil {
					t.Error(err)
					return
				}
				res.squeezed = res.squeezed || g.score >= squeezeScore
			}
			res.score = g.score
		}()
	}
	wg.Wait()
	wins, squeezed, best, longest := 0, 0, 0, 0
	for _, r := range results {
		if r.squeezed {
			squeezed++
		}
		if r.score >= targetScore {
			wins++
		}
		best, longest = max(best, r.score), max(longest, r.moves)
	}
	t.Logf("%d games: %d reached the S/Z phase, %d won, best score %d, longest %d moves", games, squeezed, wins, best, longest)
	if squeezed == 0 {
		t.Fatal("solver never reached the S/Z phase, so this proves nothing")
	}
	if wins > 0 {
		t.Errorf("solver reached %d in %d games", targetScore, wins)
	}
}
