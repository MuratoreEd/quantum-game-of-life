package main

import (
	"math"
	mrand "math/rand/v2"
)

// Pt is a 2D grid coordinate.
type Pt struct{ X, Y int }

// Engine holds the 2D transverse-field Ising model (TFIM) state.
//
// Each cell is a spin: +1 (up / "alive") or -1 (down / "dead").
// The grid is flat row-major []int8, indexed y*Width+x.
// One generation = Width*Height Metropolis spin-flip attempts (one sweep).
//
// Physics: H = -J Σ_{<ij>} s_i s_j - Γ Σ_i σ^x_i - B Σ_i s_i
// The transverse field Γ is approximated as an independent per-attempt
// quantum flip channel, giving qualitatively correct TFIM phase diagram.
type Engine struct {
	Width, Height int
	Grid          []int8 // spins: +1 or -1
	Running       bool
	Speed         float64
	Generation    int

	// TFIM parameters
	Coupling        float64 // J  — neighbour coupling (>0 ferromagnetic; T_c≈2.27 at J=1)
	Temperature     float64 // T  — thermal energy kT (k=1)
	TransverseField float64 // Γ  — per-attempt quantum flip probability
	ExternalField   float64 // B  — longitudinal bias field

	Stats      *Stats
	StatsLight bool

	rng *mrand.Rand

	xm, xp, ym, yp []int // precomputed toroidal neighbour indices
}

func NewEngine(width, height int, rng *mrand.Rand) *Engine {
	e := &Engine{
		Width:           width,
		Height:          height,
		Grid:            make([]int8, width*height),
		Speed:           10.0,
		Coupling:        1.0,
		Temperature:     2.5,
		TransverseField: 0.0,
		ExternalField:   0.0,
		Stats:           NewStats(width, height),
		rng:             rng,
	}
	e.buildWrapTables()
	e.randomize()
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

// randomize sets all spins to random ±1 (infinite-temperature / hot start).
func (e *Engine) randomize() {
	for i := range e.Grid {
		if e.rng.IntN(2) == 0 {
			e.Grid[i] = 1
		} else {
			e.Grid[i] = -1
		}
	}
}

// -------------------------------------------------------------------------
// StepResult — diff broadcast to clients after each step.
// -------------------------------------------------------------------------

type StepResult struct {
	Changes [][3]any // [x, y, bool]: spin flipped — true = now +1, false = now -1
	Stats   *Snapshot
}

// recordCounts carries per-step tallies from Step to Stats.Record.
type recordCounts struct {
	births, deaths int
	magnetization  float64 // M = (Σ s_i) / N ∈ [-1, 1]
	energy         float64 // E/N = (-J Σ_{<ij>} s_i s_j - B Σ s_i) / N
}

// -------------------------------------------------------------------------
// Step: one Metropolis sweep = Width*Height random spin-flip attempts
// -------------------------------------------------------------------------

func (e *Engine) Step() *StepResult {
	W, H := e.Width, e.Height
	N := W * H

	recordDeltas := !e.StatsLight
	var changes [][3]any
	if recordDeltas {
		changes = make([][3]any, 0, 32)
	}
	births, deaths := 0, 0

	var invT float64
	if e.Temperature > 1e-10 {
		invT = 1.0 / e.Temperature
	}
	J := e.Coupling
	B := e.ExternalField
	Gamma := e.TransverseField

	for i := 0; i < N; i++ {
		idx := e.rng.IntN(N)
		x, y := idx%W, idx/W
		s := int(e.Grid[idx])

		// 4-neighbour (von Neumann) sum — standard for square-lattice Ising.
		nsum := int(e.Grid[e.ym[y]*W+x]) + int(e.Grid[e.yp[y]*W+x]) +
			int(e.Grid[y*W+e.xm[x]]) + int(e.Grid[y*W+e.xp[x]])

		// ΔE = 2 s_i (J Σ_j s_j + B)
		dE := 2.0 * float64(s) * (J*float64(nsum) + B)

		// Metropolis thermal acceptance.
		var pFlip float64
		if dE <= 0 {
			pFlip = 1.0
		} else if e.Temperature < 1e-10 {
			pFlip = 0.0
		} else {
			pFlip = math.Exp(-dE * invT)
		}

		// Transverse-field quantum channel: independent spin-flip with prob Γ.
		// Models quantum tunneling between |↑⟩ and |↓⟩ in the mean-field picture.
		if Gamma > 0 {
			pQ := Gamma
			if pQ > 1 {
				pQ = 1
			}
			pFlip = 1.0 - (1.0-pFlip)*(1.0-pQ)
		}

		if e.rng.Float64() < pFlip {
			ns := int8(-s)
			e.Grid[idx] = ns
			if ns == 1 {
				births++
			} else {
				deaths++
			}
			if recordDeltas {
				changes = append(changes, [3]any{x, y, ns == 1})
			}
		}
	}

	// Post-sweep observables: O(N) scan after all flip attempts.
	var sumS int
	for _, s := range e.Grid {
		sumS += int(s)
	}
	mag := float64(sumS) / float64(N)

	// Energy: count each unique pair once (right + down neighbours per site).
	var pairSum float64
	for y := 0; y < H; y++ {
		row := y * W
		for x := 0; x < W; x++ {
			sf := float64(e.Grid[row+x])
			pairSum += sf * float64(e.Grid[row+e.xp[x]])
			pairSum += sf * float64(e.Grid[e.yp[y]*W+x])
		}
	}
	eng := (-J*pairSum - B*float64(sumS)) / float64(N)

	e.Generation++
	snap := e.Stats.Record(e.Grid, e.Generation, recordCounts{
		births: births, deaths: deaths,
		magnetization: mag, energy: eng,
	}, e.StatsLight)

	return &StepResult{Changes: changes, Stats: snap}
}

// -------------------------------------------------------------------------
// Mutation helpers
// -------------------------------------------------------------------------

// SetCell sets a spin: alive=true → +1, alive=false → -1.
func (e *Engine) SetCell(x, y int, alive bool) {
	if x < 0 || x >= e.Width || y < 0 || y >= e.Height {
		return
	}
	if alive {
		e.Grid[y*e.Width+x] = 1
	} else {
		e.Grid[y*e.Width+x] = -1
	}
}

// Clear resets all spins to −1 and zeroes generation/stats.
func (e *Engine) Clear() {
	for i := range e.Grid {
		e.Grid[i] = -1
	}
	e.Generation = 0
	e.Stats.Reset()
}

// FullState returns the +1 spin positions as cells for the full_state broadcast.
// The superposed/entangled slices are empty but non-nil for wire-format compat.
func (e *Engine) FullState() ([][2]int, [][3]any, [][5]any) {
	W := e.Width
	cells := make([][2]int, 0, len(e.Grid)/4)
	for i, s := range e.Grid {
		if s == 1 {
			cells = append(cells, [2]int{i % W, i / W})
		}
	}
	return cells, [][3]any{}, [][5]any{}
}
