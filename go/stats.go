package main

import (
	"fmt"
	"hash/fnv"
	"math"
)

const (
	historyLen  = 512 // sparkline buffer size
	hashBuffer  = 64  // past grid hashes kept for period detection
	phaseWindow = 16  // window for growing/shrinking trend detection
)

// Snapshot is the per-step statistics payload sent to clients and used to build
// sweep CSV rows. Spatial fields are pointers so they marshal to null in light
// mode (batch sweeps) until Finalize fills them in.
type Snapshot struct {
	Generation int `json:"generation"`

	// Population
	Population             int     `json:"population"`
	Density                float64 `json:"density"`
	ExpectedPopulation     float64 `json:"expected_population"`
	Births                 int     `json:"births"`
	Deaths                 int     `json:"deaths"`
	Activity               int     `json:"activity"`
	PeakPopulation         int     `json:"peak_population"`
	PeakExpectedPopulation float64 `json:"peak_expected_population"`

	// Quantum state
	Superposed           int     `json:"superposed"`
	MeanAmplitude        float64 `json:"mean_amplitude"`
	AmplitudeEntropyBits float64 `json:"amplitude_entropy_bits"`
	EntangledPairs       int     `json:"entangled_pairs"`
	PeakSuperposed       int     `json:"peak_superposed"`

	// Per-step quantum events
	Collapses         int `json:"collapses"`
	TunnelIn          int `json:"tunnel_in"`
	TunnelOut         int `json:"tunnel_out"`
	EntanglementFires int `json:"entanglement_fires"`

	// Cumulative
	TotalBirths            int `json:"total_births"`
	TotalDeaths            int `json:"total_deaths"`
	TotalCollapses         int `json:"total_collapses"`
	TotalTunnelIn          int `json:"total_tunnel_in"`
	TotalTunnelOut         int `json:"total_tunnel_out"`
	TotalEntanglementFires int `json:"total_entanglement_fires"`

	// Spatial (null in light mode until Finalize)
	Components       *int     `json:"components"`
	LargestComponent *int     `json:"largest_component"`
	CenterX          *float64 `json:"center_x"`
	CenterY          *float64 `json:"center_y"`
	Spread           *float64 `json:"spread"`

	// Phase
	Phase             string `json:"phase"`
	Period            int    `json:"period"`
	SteadyGenerations int    `json:"steady_generations"`

	History *History `json:"history,omitempty"`
}

// History holds the sparkline buffers (only materialized outside light mode).
type History struct {
	Population         []int     `json:"population"`
	Activity           []int     `json:"activity"`
	Superposed         []int     `json:"superposed"`
	ExpectedPopulation []float64 `json:"expected_population"`
}

type hashEntry struct {
	gen int
	h   uint64
}

// recordCounts carries the per-step event tallies produced by Engine.Step.
type recordCounts struct {
	births, deaths, collapses, tunnelIn, tunnelOut, entFires int
}

// Stats tracks population, quantum, spatial, and temporal/phase statistics. One
// instance lives on each engine and is updated after every step.
type Stats struct {
	Width, Height int
	totalCells    int

	popHist *ring[int]
	actHist *ring[int]
	supHist *ring[int]
	expHist *ring[float64]

	hashBuf        *ring[hashEntry]
	detectedPeriod int

	totalBirths, totalDeaths, totalCollapses     int
	totalTunnelIn, totalTunnelOut, totalEntFires int
	peakPopulation, peakSuperposed               int
	peakExpectedPopulation                       float64

	steadyGenerations              int
	lastPopulation, lastSuperposed int

	Snapshot *Snapshot
}

func NewStats(width, height int) *Stats {
	return &Stats{
		Width:      width,
		Height:     height,
		totalCells: width * height,
		popHist:    newRing[int](historyLen),
		actHist:    newRing[int](historyLen),
		supHist:    newRing[int](historyLen),
		expHist:    newRing[float64](historyLen),
		hashBuf:    newRing[hashEntry](hashBuffer),
	}
}

// ------------------------------------------------------------------ helpers

func gridHash(grid []uint8) uint64 {
	h := fnv.New64a()
	h.Write(grid)
	return h.Sum64()
}

func amplitudeEntropy(q map[Pt]float64) float64 {
	total := 0.0
	for _, p := range q {
		if p > 0.0 && p < 1.0 {
			total += -(p*math.Log2(p) + (1.0-p)*math.Log2(1.0-p))
		}
	}
	return total
}

// connectedComponents performs a toroidal Moore-neighbourhood flood fill.
// Returns (component_count, largest_size).
func (s *Stats) connectedComponents(grid []uint8) (int, int) {
	W, H := s.Width, s.Height
	visited := make([]bool, W*H)
	count, largest := 0, 0
	stack := make([]int, 0, 64)
	for start, v := range grid {
		if v == 0 || visited[start] {
			continue
		}
		count++
		visited[start] = true
		stack = stack[:0]
		stack = append(stack, start)
		size := 0
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			size++
			cx, cy := cur%W, cur/W
			for dy := -1; dy <= 1; dy++ {
				ny := (cy + dy + H) % H
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dy == 0 {
						continue
					}
					nx := (cx + dx + W) % W
					ni := ny*W + nx
					if grid[ni] == 1 && !visited[ni] {
						visited[ni] = true
						stack = append(stack, ni)
					}
				}
			}
		}
		if size > largest {
			largest = size
		}
	}
	return count, largest
}

// centerAndSpread computes the toroidal centre of mass (circular mean) and the
// RMS distance from it.
func (s *Stats) centerAndSpread(grid []uint8) (float64, float64, float64) {
	W, H := s.Width, s.Height
	n := 0
	var sinX, cosX, sinY, cosY float64
	for i, v := range grid {
		if v == 0 {
			continue
		}
		x, y := i%W, i/W
		ax := (2.0 * math.Pi / float64(W)) * float64(x)
		ay := (2.0 * math.Pi / float64(H)) * float64(y)
		sinX += math.Sin(ax)
		cosX += math.Cos(ax)
		sinY += math.Sin(ay)
		cosY += math.Cos(ay)
		n++
	}
	if n == 0 {
		return 0.0, 0.0, 0.0
	}
	fn := float64(n)
	cxAng := math.Atan2(sinX/fn, cosX/fn)
	cyAng := math.Atan2(sinY/fn, cosY/fn)
	if cxAng < 0 {
		cxAng += 2.0 * math.Pi
	}
	if cyAng < 0 {
		cyAng += 2.0 * math.Pi
	}
	cx := cxAng * float64(W) / (2.0 * math.Pi)
	cy := cyAng * float64(H) / (2.0 * math.Pi)

	var sumSq float64
	for i, v := range grid {
		if v == 0 {
			continue
		}
		x, y := i%W, i/W
		dx := math.Abs(float64(x) - cx)
		dy := math.Abs(float64(y) - cy)
		dx = math.Min(dx, float64(W)-dx)
		dy = math.Min(dy, float64(H)-dy)
		sumSq += dx*dx + dy*dy
	}
	return cx, cy, math.Sqrt(sumSq / fn)
}

func (s *Stats) phase(population, activity, superposed, period int) string {
	if population == 0 && superposed == 0 {
		return "extinct"
	}
	if period > 0 {
		return fmt.Sprintf("oscillating (p=%d)", period)
	}
	if activity == 0 && superposed == 0 {
		return "stable"
	}
	n := s.popHist.size
	if n > phaseWindow {
		n = phaseWindow
	}
	if n >= 8 {
		recent := s.popHist.lastN(n)
		mid := n / 2
		a := 0.0
		for i := 0; i < mid; i++ {
			a += float64(recent[i])
		}
		a /= math.Max(float64(mid), 1)
		b := 0.0
		for i := mid; i < n; i++ {
			b += float64(recent[i])
		}
		b /= math.Max(float64(n-mid), 1)
		if b > a*1.05+0.5 {
			return "growing"
		}
		if b < a*0.95-0.5 {
			return "shrinking"
		}
	}
	return "active"
}

// ------------------------------------------------------------------- record

func (s *Stats) Record(grid []uint8, qCells map[Pt]float64, entangled map[Pt]Entangle,
	generation int, c recordCounts, light bool) *Snapshot {

	population := 0
	for _, v := range grid {
		population += int(v)
	}
	superposed := len(qCells)
	ampSum := 0.0
	for _, p := range qCells {
		ampSum += p
	}
	expectedPop := float64(population) + ampSum
	density := 0.0
	if s.totalCells > 0 {
		density = float64(population) / float64(s.totalCells)
	}
	meanAmp := 0.0
	if superposed > 0 {
		meanAmp = ampSum / float64(superposed)
	}
	ampEntropy := amplitudeEntropy(qCells)
	entangledPairs := len(entangled) / 2
	activity := c.births + c.deaths

	// Spatial — O(alive cells). Skipped in light mode; filled by Finalize.
	var components, largest *int
	var cx, cy, spread *float64
	if !light {
		comp, larg := s.connectedComponents(grid)
		components, largest = &comp, &larg
		ccx, ccy, csp := s.centerAndSpread(grid)
		ccx, ccy, csp = roundN(ccx, 2), roundN(ccy, 2), roundN(csp, 2)
		cx, cy, spread = &ccx, &ccy, &csp
	}

	// Period detection — valid only when no superposition is present. Walk
	// newest->oldest so the smallest matching period is reported.
	period := 0
	if superposed == 0 {
		h := gridHash(grid)
		for i := s.hashBuf.size - 1; i >= 0; i-- {
			ent := s.hashBuf.at(i)
			if ent.h == h {
				period = generation - ent.gen
				break
			}
		}
		s.hashBuf.push(hashEntry{generation, h})
	} else {
		s.hashBuf.clear()
	}
	s.detectedPeriod = period

	// Histories. Population is always tracked (needed for phase). The others
	// feed only sparklines, so they are skipped in light mode.
	s.popHist.push(population)
	if !light {
		s.actHist.push(activity)
		s.supHist.push(superposed)
		s.expHist.push(expectedPop)
	}

	// Cumulative
	s.totalBirths += c.births
	s.totalDeaths += c.deaths
	s.totalCollapses += c.collapses
	s.totalTunnelIn += c.tunnelIn
	s.totalTunnelOut += c.tunnelOut
	s.totalEntFires += c.entFires
	if population > s.peakPopulation {
		s.peakPopulation = population
	}
	if superposed > s.peakSuperposed {
		s.peakSuperposed = superposed
	}
	if expectedPop > s.peakExpectedPopulation {
		s.peakExpectedPopulation = expectedPop
	}

	// Steady-state run length
	if population == s.lastPopulation && superposed == s.lastSuperposed &&
		activity == 0 && c.collapses == 0 && c.tunnelIn == 0 && c.tunnelOut == 0 &&
		c.entFires == 0 {
		s.steadyGenerations++
	} else {
		s.steadyGenerations = 0
	}
	s.lastPopulation = population
	s.lastSuperposed = superposed

	phase := s.phase(population, activity, superposed, period)

	snap := &Snapshot{
		Generation:             generation,
		Population:             population,
		Density:                roundN(density, 4),
		ExpectedPopulation:     roundN(expectedPop, 2),
		Births:                 c.births,
		Deaths:                 c.deaths,
		Activity:               activity,
		PeakPopulation:         s.peakPopulation,
		PeakExpectedPopulation: roundN(s.peakExpectedPopulation, 2),
		Superposed:             superposed,
		MeanAmplitude:          roundN(meanAmp, 3),
		AmplitudeEntropyBits:   roundN(ampEntropy, 3),
		EntangledPairs:         entangledPairs,
		PeakSuperposed:         s.peakSuperposed,
		Collapses:              c.collapses,
		TunnelIn:               c.tunnelIn,
		TunnelOut:              c.tunnelOut,
		EntanglementFires:      c.entFires,
		TotalBirths:            s.totalBirths,
		TotalDeaths:            s.totalDeaths,
		TotalCollapses:         s.totalCollapses,
		TotalTunnelIn:          s.totalTunnelIn,
		TotalTunnelOut:         s.totalTunnelOut,
		TotalEntanglementFires: s.totalEntFires,
		Components:             components,
		LargestComponent:       largest,
		CenterX:                cx,
		CenterY:                cy,
		Spread:                 spread,
		Phase:                  phase,
		Period:                 period,
		SteadyGenerations:      s.steadyGenerations,
	}
	if !light {
		snap.History = &History{
			Population:         s.popHist.slice(),
			Activity:           s.actHist.slice(),
			Superposed:         s.supHist.slice(),
			ExpectedPopulation: roundSlice(s.expHist.slice(), 2),
		}
	}
	s.Snapshot = snap
	return snap
}

// Finalize fills in the spatial stats that light mode skipped. Call once at the
// end of a batch run; everything else in the snapshot is already correct.
func (s *Stats) Finalize(grid []uint8) *Snapshot {
	if s.Snapshot == nil {
		return s.Snapshot
	}
	comp, larg := s.connectedComponents(grid)
	cx, cy, sp := s.centerAndSpread(grid)
	cx, cy, sp = roundN(cx, 2), roundN(cy, 2), roundN(sp, 2)
	s.Snapshot.Components = &comp
	s.Snapshot.LargestComponent = &larg
	s.Snapshot.CenterX = &cx
	s.Snapshot.CenterY = &cy
	s.Snapshot.Spread = &sp
	return s.Snapshot
}

func (s *Stats) Reset() {
	s.popHist.clear()
	s.actHist.clear()
	s.supHist.clear()
	s.expHist.clear()
	s.hashBuf.clear()
	s.detectedPeriod = 0
	s.totalBirths, s.totalDeaths, s.totalCollapses = 0, 0, 0
	s.totalTunnelIn, s.totalTunnelOut, s.totalEntFires = 0, 0, 0
	s.peakPopulation, s.peakSuperposed = 0, 0
	s.peakExpectedPopulation = 0.0
	s.steadyGenerations = 0
	s.lastPopulation, s.lastSuperposed = 0, 0
	s.Snapshot = nil
}
