package main

import (
	"fmt"
	"hash/fnv"
	"math"
)

const (
	historyLen = 512
	hashBuffer = 64
	magEpsilon = 0.001 // |ΔM| below this → magnetization is steady
)

// Snapshot is the per-step statistics payload sent to clients and written to
// sweep CSV rows. Spatial fields are pointers so they marshal to null in light
// mode until Finalize fills them in.
type Snapshot struct {
	Generation int `json:"generation"`

	// Spin population
	Population     int     `json:"population"`
	Density        float64 `json:"density"`
	Births         int     `json:"births"`
	Deaths         int     `json:"deaths"`
	Activity       int     `json:"activity"`
	PeakPopulation int     `json:"peak_population"`

	// Ising order parameters
	Magnetization    float64 `json:"magnetization"`     // M = (Σ s_i)/N ∈ [-1,1]
	AbsMagnetization float64 `json:"abs_magnetization"` // |M|
	Energy           float64 `json:"energy"`            // E/N (per-site energy)

	// Cumulative
	TotalBirths int `json:"total_births"`
	TotalDeaths int `json:"total_deaths"`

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

// History holds sparkline buffers (only materialized outside light mode).
type History struct {
	Population    []int     `json:"population"`
	Activity      []int     `json:"activity"`
	Magnetization []float64 `json:"magnetization"`
	Energy        []float64 `json:"energy"`
}

type hashEntry struct {
	gen int
	h   uint64
}

// Stats tracks per-step statistics; one instance lives on each Engine.
type Stats struct {
	Width, Height int
	totalCells    int

	popHist *ring[int]
	actHist *ring[int]
	magHist *ring[float64]
	engHist *ring[float64]

	hashBuf        *ring[hashEntry]
	detectedPeriod int

	totalBirths, totalDeaths int
	peakPopulation           int

	steadyGenerations int
	lastMag           float64

	Snapshot *Snapshot
}

func NewStats(width, height int) *Stats {
	return &Stats{
		Width:      width,
		Height:     height,
		totalCells: width * height,
		popHist:    newRing[int](historyLen),
		actHist:    newRing[int](historyLen),
		magHist:    newRing[float64](historyLen),
		engHist:    newRing[float64](historyLen),
		hashBuf:    newRing[hashEntry](hashBuffer),
	}
}

// ------------------------------------------------------------------ helpers

func gridHash(grid []int8) uint64 {
	h := fnv.New64a()
	b := make([]byte, len(grid))
	for i, s := range grid {
		b[i] = byte(s + 1) // -1 → 0, +1 → 2
	}
	h.Write(b)
	return h.Sum64()
}

// connectedComponents counts clusters of +1 spins via toroidal Moore-neighbourhood flood fill.
func (s *Stats) connectedComponents(grid []int8) (int, int) {
	W, H := s.Width, s.Height
	visited := make([]bool, W*H)
	count, largest := 0, 0
	stack := make([]int, 0, 64)
	for start, v := range grid {
		if v != 1 || visited[start] {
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

// centerAndSpread computes the toroidal centre of mass and RMS distance from it
// for the +1 spin population.
func (s *Stats) centerAndSpread(grid []int8) (float64, float64, float64) {
	W, H := s.Width, s.Height
	n := 0
	var sinX, cosX, sinY, cosY float64
	for i, v := range grid {
		if v != 1 {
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
		if v != 1 {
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

func (s *Stats) phase(absMag float64, activity, period int) string {
	if period > 0 {
		return fmt.Sprintf("oscillating (p=%d)", period)
	}
	if activity == 0 {
		return "frozen"
	}
	if absMag > 0.7 {
		return "ferromagnetic"
	}
	if absMag < 0.2 {
		return "paramagnetic"
	}
	return "critical"
}

// ------------------------------------------------------------------- record

func (s *Stats) Record(grid []int8, generation int, c recordCounts, light bool) *Snapshot {
	population := 0
	for _, v := range grid {
		if v == 1 {
			population++
		}
	}
	density := 0.0
	if s.totalCells > 0 {
		density = float64(population) / float64(s.totalCells)
	}
	activity := c.births + c.deaths
	absMag := math.Abs(c.magnetization)

	var components, largest *int
	var cx, cy, spread *float64
	if !light {
		comp, larg := s.connectedComponents(grid)
		components, largest = &comp, &larg
		ccx, ccy, csp := s.centerAndSpread(grid)
		ccx, ccy, csp = roundN(ccx, 2), roundN(ccy, 2), roundN(csp, 2)
		cx, cy, spread = &ccx, &ccy, &csp
	}

	// Period detection via FNV hash of grid state.
	period := 0
	h := gridHash(grid)
	for i := s.hashBuf.size - 1; i >= 0; i-- {
		ent := s.hashBuf.at(i)
		if ent.h == h {
			period = generation - ent.gen
			break
		}
	}
	s.hashBuf.push(hashEntry{generation, h})
	s.detectedPeriod = period

	s.popHist.push(population)
	if !light {
		s.actHist.push(activity)
		s.magHist.push(c.magnetization)
		s.engHist.push(c.energy)
	}

	s.totalBirths += c.births
	s.totalDeaths += c.deaths
	if population > s.peakPopulation {
		s.peakPopulation = population
	}

	if math.Abs(c.magnetization-s.lastMag) < magEpsilon {
		s.steadyGenerations++
	} else {
		s.steadyGenerations = 0
	}
	s.lastMag = c.magnetization

	phase := s.phase(absMag, activity, period)

	snap := &Snapshot{
		Generation:        generation,
		Population:        population,
		Density:           roundN(density, 4),
		Births:            c.births,
		Deaths:            c.deaths,
		Activity:          activity,
		PeakPopulation:    s.peakPopulation,
		Magnetization:     roundN(c.magnetization, 4),
		AbsMagnetization:  roundN(absMag, 4),
		Energy:            roundN(c.energy, 4),
		TotalBirths:       s.totalBirths,
		TotalDeaths:       s.totalDeaths,
		Components:        components,
		LargestComponent:  largest,
		CenterX:           cx,
		CenterY:           cy,
		Spread:            spread,
		Phase:             phase,
		Period:            period,
		SteadyGenerations: s.steadyGenerations,
	}
	if !light {
		snap.History = &History{
			Population:    s.popHist.slice(),
			Activity:      s.actHist.slice(),
			Magnetization: roundSlice(s.magHist.slice(), 4),
			Energy:        roundSlice(s.engHist.slice(), 4),
		}
	}
	s.Snapshot = snap
	return snap
}

// Finalize fills in spatial stats skipped in light mode. Call once at sweep end.
func (s *Stats) Finalize(grid []int8) *Snapshot {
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
	s.magHist.clear()
	s.engHist.clear()
	s.hashBuf.clear()
	s.detectedPeriod = 0
	s.totalBirths, s.totalDeaths = 0, 0
	s.peakPopulation = 0
	s.steadyGenerations = 0
	s.lastMag = 0.0
	s.Snapshot = nil
}
