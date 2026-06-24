package main

import (
	"math"
	mrand "math/rand/v2"
	"sort"
)

// Pt is a grid coordinate used as a map key for quantum overlay state.
type Pt struct{ X, Y int }

// Entangle records a cell's entangled partner and the entanglement mode.
type Entangle struct {
	Partner Pt
	Mode    string
}

// Engine holds the full simulation state: a classical toroidal Conway grid plus
// a quantum overlay (superposed cells + entangled pairs) and tuning parameters.
//
// The grid is a flat row-major []uint8 (0/1), indexed y*Width+x. This is
// cache-friendly, hashes directly for period detection, and sums neighbours
// arithmetically — the Go equivalent of the original NumPy bool array.
type Engine struct {
	Width, Height int
	Grid          []uint8
	Running       bool
	Speed         float64
	Generation    int

	// Quantum overlay
	QCells    map[Pt]float64  // superposition amplitudes in (0,1)
	Entangled map[Pt]Entangle // symmetric: both endpoints are keys

	// Tuning parameters
	QuantumStrength      float64
	CollapseProb         float64
	TunnelingProb        float64
	TunnelingDecay       float64
	EntanglementStrength float64

	Stats      *Stats
	StatsLight bool // batch sweeps skip per-step spatial stats

	rng *mrand.Rand

	// Reusable buffers to cut per-step allocation.
	next           []uint8
	xm, xp, ym, yp []int // precomputed toroidal neighbour indices

	// Tunneling scratch, reused across steps.
	tunOffsets   []tunnelOffset // sorted offsets, cached by radius
	tunOffsetsR  int            // radius the cached offsets were built for
	minD2        []int32        // nearest-alive squared distance per cell (-1 = unset)
	minD2Touched []int          // indices set this pass (for cheap reset)
}

func NewEngine(width, height int, rng *mrand.Rand) *Engine {
	e := &Engine{
		Width:                width,
		Height:               height,
		Grid:                 make([]uint8, width*height),
		next:                 make([]uint8, width*height),
		Speed:                10.0,
		QCells:               make(map[Pt]float64),
		Entangled:            make(map[Pt]Entangle),
		QuantumStrength:      1.0,
		CollapseProb:         0.05,
		TunnelingProb:        0.0,
		TunnelingDecay:       1.5,
		EntanglementStrength: 1.0,
		Stats:                NewStats(width, height),
		rng:                  rng,
	}
	e.buildWrapTables()
	return e
}

func (e *Engine) buildWrapTables() {
	W, H := e.Width, e.Height
	e.xm = make([]int, W)
	e.xp = make([]int, W)
	e.ym = make([]int, H)
	e.yp = make([]int, H)
	for x := 0; x < W; x++ {
		e.xm[x] = (x - 1 + W) % W
		e.xp[x] = (x + 1) % W
	}
	for y := 0; y < H; y++ {
		e.ym[y] = (y - 1 + H) % H
		e.yp[y] = (y + 1) % H
	}
}

func (e *Engine) xWrap(x int) int { return ((x % e.Width) + e.Width) % e.Width }
func (e *Engine) yWrap(y int) int { return ((y % e.Height) + e.Height) % e.Height }

// -------------------------------------------------------------------------
// Vectorized-equivalent classical step
// -------------------------------------------------------------------------

// classicalStep writes the full B3/S23 toroidal Conway successor of e.Grid into
// dst. dst must be the same length as e.Grid and is fully overwritten.
func (e *Engine) classicalStep(dst []uint8) {
	W, H := e.Width, e.Height
	g := e.Grid
	for y := 0; y < H; y++ {
		up := e.ym[y] * W
		mid := y * W
		dn := e.yp[y] * W
		for x := 0; x < W; x++ {
			xl := e.xm[x]
			xr := e.xp[x]
			n := g[up+xl] + g[up+x] + g[up+xr] +
				g[mid+xl] + g[mid+xr] +
				g[dn+xl] + g[dn+x] + g[dn+xr]
			var ns uint8
			if n == 3 || (n == 2 && g[mid+x] == 1) {
				ns = 1
			}
			dst[mid+x] = ns
		}
	}
}

// -------------------------------------------------------------------------
// Quantum math helpers
// -------------------------------------------------------------------------

// neighborProbs returns the alive-probability of each of the 8 Moore
// neighbours, using amplitudes for superposed cells and 0/1 for classical.
func (e *Engine) neighborProbs(x, y int) [8]float64 {
	var probs [8]float64
	W := e.Width
	i := 0
	for dy := -1; dy <= 1; dy++ {
		ny := e.yWrap(y + dy)
		for dx := -1; dx <= 1; dx++ {
			if dx == 0 && dy == 0 {
				continue
			}
			nx := e.xWrap(x + dx)
			if amp, ok := e.QCells[Pt{nx, ny}]; ok {
				probs[i] = amp
			} else if e.Grid[ny*W+nx] == 1 {
				probs[i] = 1.0
			} else {
				probs[i] = 0.0
			}
			i++
		}
	}
	return probs
}

// poissonBinomial8 returns P(count=k) for k=0..8 where neighbour i is alive
// independently with probability probs[i].
func poissonBinomial8(probs [8]float64) [9]float64 {
	var dp [9]float64
	dp[0] = 1.0
	for _, p := range probs {
		for k := 8; k >= 1; k-- {
			dp[k] = dp[k]*(1.0-p) + dp[k-1]*p
		}
		dp[0] *= 1.0 - p
	}
	return dp
}

func clampAmp(p float64) float64 {
	if p < 1e-6 {
		return 1e-6
	}
	if p > 1-1e-6 {
		return 1 - 1e-6
	}
	return p
}

// -------------------------------------------------------------------------
// Main step
// -------------------------------------------------------------------------

// StepResult is returned to the server for broadcasting deltas to clients.
type StepResult struct {
	Changes  [][3]any // (x, y, bool)
	QChanges [][3]any // (x, y, float64) or (x, y, nil)
	Stats    *Snapshot
}

func (e *Engine) Step() *StepResult {
	W, H := e.Width, e.Height
	hasQ := len(e.QCells) > 0

	// In light mode (batch sweeps) the delta slices are never consumed, so we
	// only materialize them when a client needs them or entanglement does (it
	// propagates from the prior change list). Counts are always tracked.
	recordDeltas := !e.StatsLight
	needChanges := recordDeltas || len(e.Entangled) > 0

	changes := make([][3]any, 0, 16)
	qChanges := make([][3]any, 0, 8)
	births, deaths := 0, 0

	// 1. Vectorized classical step into the scratch buffer.
	newGrid := e.next
	e.classicalStep(newGrid)

	// 2. Override the quantum-influenced region (superposed cells + their Moore
	//    neighbours) with the probabilistic path. Skipped entirely when there is
	//    no superposition (the common case), keeping the classical path tight.
	var newQ map[Pt]float64
	if hasQ {
		newQ = make(map[Pt]float64, len(e.QCells))
		influenced := make(map[Pt]struct{}, len(e.QCells)*9)
		for q := range e.QCells {
			for dy := -1; dy <= 1; dy++ {
				ny := e.yWrap(q.Y + dy)
				for dx := -1; dx <= 1; dx++ {
					influenced[Pt{e.xWrap(q.X + dx), ny}] = struct{}{}
				}
			}
		}
		for pt := range influenced {
			x, y := pt.X, pt.Y
			idx := y*W + x
			current := e.Grid[idx] == 1
			if amp, ok := e.QCells[pt]; ok {
				// Superposed cell: evolve amplitude, freeze classical state.
				dist := poissonBinomial8(e.neighborProbs(x, y))
				pNext := clampAmp(amp*(dist[2]+dist[3]) + (1.0-amp)*dist[3])
				newQ[pt] = pNext
				if current {
					newGrid[idx] = 1
				} else {
					newGrid[idx] = 0
				}
				if recordDeltas {
					qChanges = append(qChanges, [3]any{x, y, pNext})
				}
			} else {
				// Classical neighbour of a superposed cell: probabilistic step.
				dist := poissonBinomial8(e.neighborProbs(x, y))
				var pAlive float64
				if current {
					pAlive = dist[2] + dist[3]
				} else {
					pAlive = dist[3]
				}
				if e.rng.Float64() < pAlive {
					newGrid[idx] = 1
				} else {
					newGrid[idx] = 0
				}
			}
		}
	} else {
		newQ = make(map[Pt]float64)
	}

	// 3. Collect changes from the classical diff. Superposed cells are frozen
	//    above (new == old) so they never appear here.
	for idx := 0; idx < W*H; idx++ {
		if newGrid[idx] != e.Grid[idx] {
			ns := newGrid[idx] == 1
			if ns {
				births++
			} else {
				deaths++
			}
			if needChanges {
				changes = append(changes, [3]any{idx % W, idx / W, ns})
			}
		}
	}

	// Swap buffers: e.Grid becomes the new generation, e.next is recycled.
	e.Grid, e.next = newGrid, e.Grid
	e.QCells = newQ

	tunnelIn, tunnelOut := 0, 0
	if e.TunnelingProb > 0.0 {
		var tc [][3]any
		tc, tunnelIn, tunnelOut = e.tunnelingPass(needChanges)
		if needChanges {
			changes = append(changes, tc...)
		}
		births += tunnelIn
		deaths += tunnelOut
	}

	entFires := 0
	if len(e.Entangled) > 0 {
		ec, fires := e.entanglementPass(changes)
		for _, c := range ec {
			if c[2].(bool) {
				births++
			} else {
				deaths++
			}
		}
		if recordDeltas {
			changes = append(changes, ec...)
		}
		entFires = fires
	}

	collapses := 0
	if len(e.QCells) > 0 {
		cc, qr, n, cb, cd := e.collapsePass(recordDeltas)
		births += cb
		deaths += cd
		if recordDeltas {
			changes = append(changes, cc...)
			qChanges = append(qChanges, qr...)
		}
		collapses = n
	}

	e.Generation++

	snap := e.Stats.Record(e.Grid, e.QCells, e.Entangled, e.Generation, recordCounts{
		births: births, deaths: deaths, collapses: collapses,
		tunnelIn: tunnelIn, tunnelOut: tunnelOut, entFires: entFires,
	}, e.StatsLight)

	return &StepResult{Changes: changes, QChanges: qChanges, Stats: snap}
}

// -------------------------------------------------------------------------
// Quantum passes
// -------------------------------------------------------------------------

type tunnelOffset struct{ dx, dy, d2 int }

// tunnelOffsetsFor returns offsets within radius maxR, sorted ascending by
// squared distance (so the pull branch's first hit is the nearest alive cell).
// The result is cached on the engine and rebuilt only when the radius changes —
// the radius depends solely on tunneling_decay, which is constant for a config.
func (e *Engine) tunnelOffsetsFor(maxR int) []tunnelOffset {
	if e.tunOffsets != nil && e.tunOffsetsR == maxR {
		return e.tunOffsets
	}
	offsets := make([]tunnelOffset, 0, (2*maxR+1)*(2*maxR+1)-1)
	for dy := -maxR; dy <= maxR; dy++ {
		for dx := -maxR; dx <= maxR; dx++ {
			if dx == 0 && dy == 0 {
				continue
			}
			offsets = append(offsets, tunnelOffset{dx, dy, dx*dx + dy*dy})
		}
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i].d2 < offsets[j].d2 })
	e.tunOffsets = offsets
	e.tunOffsetsR = maxR
	return offsets
}

func (e *Engine) tunnelingPass(recordChanges bool) ([][3]any, int, int) {
	eff := e.TunnelingProb * e.QuantumStrength
	if eff <= 0.0 {
		return nil, 0, 0
	}
	W, H := e.Width, e.Height
	decay := e.TunnelingDecay
	maxR := int(math.Ceil(4.0 / math.Max(decay, 0.1)))
	if maxR < 1 {
		maxR = 1
	}

	aliveCount := 0
	for _, v := range e.Grid {
		aliveCount += int(v)
	}
	if aliveCount == 0 {
		return nil, 0, 0
	}
	deadCount := W*H - aliveCount
	hasQ := len(e.QCells) > 0
	isSup := func(x, y int) bool {
		if !hasQ {
			return false
		}
		_, ok := e.QCells[Pt{x, y}]
		return ok
	}

	offsets := e.tunnelOffsetsFor(maxR)

	// minD2 is a flat per-cell nearest-alive distance map (-1 = unset). Only the
	// touched entries are reset afterwards, so it stays O(touched) per step.
	if e.minD2 == nil {
		e.minD2 = make([]int32, W*H)
		for i := range e.minD2 {
			e.minD2[i] = -1
		}
	}
	minD2 := e.minD2
	touched := e.minD2Touched[:0]

	fullScan := len(offsets)
	avgPullScan := math.Min(float64(fullScan), float64(W*H)/float64(aliveCount+1))

	if float64(aliveCount)*float64(fullScan) <= float64(deadCount)*avgPullScan {
		// Push: broadcast influence outward from each alive cell.
		for y := 0; y < H; y++ {
			row := y * W
			for x := 0; x < W; x++ {
				if e.Grid[row+x] == 0 || isSup(x, y) {
					continue
				}
				for _, o := range offsets {
					nx := e.xWrap(x + o.dx)
					ny := e.yWrap(y + o.dy)
					ni := ny*W + nx
					if e.Grid[ni] == 1 || isSup(nx, ny) {
						continue
					}
					d2 := int32(o.d2)
					if minD2[ni] < 0 {
						minD2[ni] = d2
						touched = append(touched, ni)
					} else if d2 < minD2[ni] {
						minD2[ni] = d2
					}
				}
			}
		}
	} else {
		// Pull: each dead cell scans for its nearest alive cell.
		for y := 0; y < H; y++ {
			row := y * W
			for x := 0; x < W; x++ {
				if e.Grid[row+x] == 1 || isSup(x, y) {
					continue
				}
				for _, o := range offsets {
					nx := e.xWrap(x + o.dx)
					ny := e.yWrap(y + o.dy)
					if e.Grid[ny*W+nx] == 1 && !isSup(nx, ny) {
						idx := row + x
						minD2[idx] = int32(o.d2)
						touched = append(touched, idx)
						break
					}
				}
			}
		}
	}

	var changes [][3]any
	tunnelIn := 0
	for _, idx := range touched {
		p := eff * math.Exp(-decay*math.Sqrt(float64(minD2[idx])))
		if e.rng.Float64() < p {
			e.Grid[idx] = 1
			if recordChanges {
				changes = append(changes, [3]any{idx % W, idx / W, true})
			}
			tunnelIn++
		}
		minD2[idx] = -1 // reset for next pass
	}
	e.minD2Touched = touched[:0]

	// Tunnel-out: each non-superposed alive cell decays with a small probability.
	// Reads the grid after tunnel-in, so a freshly tunnelled cell may decay.
	tunnelOut := 0
	pOut := eff * 0.05
	if pOut > 0.0 {
		for y := 0; y < H; y++ {
			row := y * W
			for x := 0; x < W; x++ {
				idx := row + x
				if e.Grid[idx] == 1 && !isSup(x, y) && e.rng.Float64() < pOut {
					e.Grid[idx] = 0
					if recordChanges {
						changes = append(changes, [3]any{x, y, false})
					}
					tunnelOut++
				}
			}
		}
	}

	return changes, tunnelIn, tunnelOut
}

func (e *Engine) entanglementPass(prior [][3]any) ([][3]any, int) {
	eff := e.EntanglementStrength * e.QuantumStrength
	if eff <= 0.0 {
		return nil, 0
	}
	W := e.Width
	var newChanges [][3]any
	resolved := make(map[Pt]struct{})
	fires := 0

	for _, ch := range prior {
		pos := Pt{ch[0].(int), ch[1].(int)}
		newState := ch[2].(bool)
		ent, ok := e.Entangled[pos]
		if !ok {
			continue
		}
		if _, done := resolved[pos]; done {
			continue
		}
		partner := ent.Partner
		if _, done := resolved[partner]; done {
			continue
		}
		if _, sup := e.QCells[partner]; sup {
			continue
		}
		if e.rng.Float64() > eff {
			continue
		}
		target := newState
		if ent.Mode != "correlated" {
			target = !newState
		}
		pi := partner.Y*W + partner.X
		if (e.Grid[pi] == 1) != target {
			if target {
				e.Grid[pi] = 1
			} else {
				e.Grid[pi] = 0
			}
			newChanges = append(newChanges, [3]any{partner.X, partner.Y, target})
			fires++
		}
		resolved[pos] = struct{}{}
		resolved[partner] = struct{}{}
	}
	return newChanges, fires
}

func (e *Engine) collapsePass(recordChanges bool) ([][3]any, [][3]any, int, int, int) {
	W := e.Width
	var changes, qRemovals [][3]any
	births, deaths := 0, 0

	var toCollapse []Pt
	for pos := range e.QCells {
		if e.rng.Float64() < e.CollapseProb {
			toCollapse = append(toCollapse, pos)
		}
	}
	for _, pos := range toCollapse {
		amp := e.QCells[pos]
		delete(e.QCells, pos)
		newState := e.rng.Float64() < amp
		idx := pos.Y*W + pos.X
		if (e.Grid[idx] == 1) != newState {
			if newState {
				e.Grid[idx] = 1
				births++
			} else {
				e.Grid[idx] = 0
				deaths++
			}
			if recordChanges {
				changes = append(changes, [3]any{pos.X, pos.Y, newState})
			}
		}
		if recordChanges {
			qRemovals = append(qRemovals, [3]any{pos.X, pos.Y, nil})
		}
	}
	return changes, qRemovals, len(toCollapse), births, deaths
}

// -------------------------------------------------------------------------
// Mutation helpers
// -------------------------------------------------------------------------

func (e *Engine) SetCell(x, y int, alive bool) {
	if x < 0 || x >= e.Width || y < 0 || y >= e.Height {
		return
	}
	if alive {
		e.Grid[y*e.Width+x] = 1
	} else {
		e.Grid[y*e.Width+x] = 0
	}
	delete(e.QCells, Pt{x, y})
}

func (e *Engine) SetSuperposition(x, y int, amplitude float64) {
	if x < 0 || x >= e.Width || y < 0 || y >= e.Height {
		return
	}
	if amplitude <= 0.0 {
		delete(e.QCells, Pt{x, y})
	} else {
		e.QCells[Pt{x, y}] = clampAmp(amplitude)
	}
}

func (e *Engine) AddEntanglement(x1, y1, x2, y2 int, mode string) {
	a, b := Pt{x1, y1}, Pt{x2, y2}
	if a == b {
		return
	}
	e.RemoveEntanglement(x1, y1)
	e.RemoveEntanglement(x2, y2)
	e.Entangled[a] = Entangle{b, mode}
	e.Entangled[b] = Entangle{a, mode}
}

func (e *Engine) RemoveEntanglement(x, y int) {
	pos := Pt{x, y}
	if ent, ok := e.Entangled[pos]; ok {
		delete(e.Entangled, pos)
		delete(e.Entangled, ent.Partner)
	}
}

func (e *Engine) Clear() {
	for i := range e.Grid {
		e.Grid[i] = 0
	}
	e.QCells = make(map[Pt]float64)
	e.Entangled = make(map[Pt]Entangle)
	e.Generation = 0
	e.Stats.Reset()
}

// FullState returns the complete board for a full_state broadcast. All slices
// are non-nil so they marshal to JSON arrays (the client iterates msg.cells
// without a null guard).
func (e *Engine) FullState() ([][2]int, [][3]any, [][5]any) {
	W := e.Width
	cells := make([][2]int, 0, len(e.Grid)/8)
	for i, v := range e.Grid {
		if v == 1 {
			cells = append(cells, [2]int{i % W, i / W})
		}
	}
	superposed := make([][3]any, 0, len(e.QCells))
	for pt, amp := range e.QCells {
		superposed = append(superposed, [3]any{pt.X, pt.Y, amp})
	}
	entangled := make([][5]any, 0, len(e.Entangled)/2)
	for pt, ent := range e.Entangled {
		p := ent.Partner
		if pt.X < p.X || (pt.X == p.X && pt.Y < p.Y) {
			entangled = append(entangled, [5]any{pt.X, pt.Y, p.X, p.Y, ent.Mode})
		}
	}
	return cells, superposed, entangled
}
