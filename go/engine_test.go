package main

import (
	"math"
	mrand "math/rand/v2"
	"testing"
)

func deterministicEngine(width, height int) *Engine {
	rng := mrand.New(mrand.NewPCG(42, 0))
	e := NewEngine(width, height, rng)
	e.Clear() // all -1; callers set specific spins
	return e
}

// TestAllDownIsStable: at T=0, Γ=0 a fully down grid flips nothing.
func TestAllDownIsStable(t *testing.T) {
	e := deterministicEngine(20, 20)
	e.Temperature = 0
	e.TransverseField = 0
	e.Coupling = 1.0
	res := e.Step()
	if res.Stats.Activity != 0 {
		t.Fatalf("all-down at T=0: expected 0 flips, got %d", res.Stats.Activity)
	}
}

// TestAllUpIsStable: same for all +1.
func TestAllUpIsStable(t *testing.T) {
	e := deterministicEngine(20, 20)
	for i := range e.Grid {
		e.Grid[i] = 1
	}
	e.Temperature = 0
	e.TransverseField = 0
	e.Coupling = 1.0
	res := e.Step()
	if res.Stats.Activity != 0 {
		t.Fatalf("all-up at T=0: expected 0 flips, got %d", res.Stats.Activity)
	}
}

// TestMagnetizationBounds: |M| must always be in [0,1].
func TestMagnetizationBounds(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(1, 2))
	e := NewEngine(40, 40, rng)
	e.Temperature = 2.0
	for i := 0; i < 20; i++ {
		res := e.Step()
		m := res.Stats.Magnetization
		if m < -1.0 || m > 1.0 {
			t.Fatalf("gen %d: M=%v out of [-1,1]", i+1, m)
		}
		am := res.Stats.AbsMagnetization
		if am < 0 || am > 1 {
			t.Fatalf("gen %d: |M|=%v out of [0,1]", i+1, am)
		}
	}
}

// TestHighTempDisorders: at very high T the system should be near-paramagnetic.
func TestHighTempDisorders(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(7, 7))
	e := NewEngine(40, 40, rng)
	e.Temperature = 50.0
	e.Coupling = 1.0
	e.TransverseField = 0
	var sumAbsMag float64
	const steps = 100
	for i := 0; i < steps; i++ {
		res := e.Step()
		sumAbsMag += res.Stats.AbsMagnetization
	}
	mean := sumAbsMag / steps
	if mean > 0.2 {
		t.Fatalf("at T=50 mean|M|=%v, expected < 0.2 (paramagnetic)", mean)
	}
}

// TestLowTempOrders: at very low T the system should develop ferromagnetic order.
func TestLowTempOrders(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(99, 0))
	e := NewEngine(30, 30, rng)
	e.Temperature = 0.3
	e.Coupling = 1.0
	e.TransverseField = 0
	var lastAbsMag float64
	for i := 0; i < 500; i++ {
		res := e.Step()
		lastAbsMag = res.Stats.AbsMagnetization
	}
	if lastAbsMag < 0.7 {
		t.Fatalf("at T=0.3 after 500 steps |M|=%v, expected > 0.7 (ferromagnetic)", lastAbsMag)
	}
}

// TestTransverseFieldDisorders: large Γ prevents order even at low T.
func TestTransverseFieldDisorders(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(55, 0))
	e := NewEngine(30, 30, rng)
	e.Temperature = 0.1
	e.Coupling = 1.0
	e.TransverseField = 0.9
	var sumAbsMag float64
	const steps = 200
	for i := 0; i < steps; i++ {
		res := e.Step()
		if i > 50 {
			sumAbsMag += res.Stats.AbsMagnetization
		}
	}
	mean := sumAbsMag / (steps - 50)
	if mean > 0.5 {
		t.Fatalf("at T=0.1 Γ=0.9 mean|M|=%v, expected < 0.5 (quantum disordered)", mean)
	}
}

// TestEnergyBounds: E/N ∈ [-2, 2] for J=1, 4-neighbour, B=0.
func TestEnergyBounds(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(3, 3))
	e := NewEngine(20, 20, rng)
	e.Temperature = 2.0
	e.Coupling = 1.0
	for i := 0; i < 10; i++ {
		res := e.Step()
		eng := res.Stats.Energy
		if eng < -2.0 || eng > 2.0 {
			t.Fatalf("gen %d: E/N=%v out of [-2,2]", i+1, eng)
		}
	}
}

// TestSetCell maps alive→+1 and !alive→-1.
func TestSetCell(t *testing.T) {
	e := deterministicEngine(10, 10)
	e.SetCell(3, 4, true)
	if e.Grid[4*10+3] != 1 {
		t.Fatalf("SetCell(3,4,true): want +1, got %d", e.Grid[4*10+3])
	}
	e.SetCell(3, 4, false)
	if e.Grid[4*10+3] != -1 {
		t.Fatalf("SetCell(3,4,false): want -1, got %d", e.Grid[4*10+3])
	}
}

// TestClearResetsGrid: all spins become -1, generation 0.
func TestClearResetsGrid(t *testing.T) {
	rng := mrand.New(mrand.NewPCG(0, 0))
	e := NewEngine(10, 10, rng)
	e.Clear()
	for i, s := range e.Grid {
		if s != -1 {
			t.Fatalf("cell %d after Clear() = %d, want -1", i, s)
		}
	}
	if e.Generation != 0 {
		t.Fatalf("generation after Clear() = %d, want 0", e.Generation)
	}
}

// TestFullState returns only +1 positions.
func TestFullState(t *testing.T) {
	e := deterministicEngine(10, 10)
	e.SetCell(1, 2, true)
	e.SetCell(5, 5, true)
	cells, sup, ent := e.FullState()
	if len(cells) != 2 {
		t.Fatalf("FullState() returned %d cells, want 2", len(cells))
	}
	if len(sup) != 0 || len(ent) != 0 {
		t.Fatalf("FullState() returned non-empty sup/ent")
	}
}

// TestMagnetizationDefinition: all-down → M=-1, all-up → M=+1 (T=0 so no flips).
func TestMagnetizationDefinition(t *testing.T) {
	e := deterministicEngine(10, 10)
	e.Temperature = 0
	e.TransverseField = 0
	res := e.Step()
	if math.Abs(res.Stats.Magnetization+1.0) > 0.01 {
		t.Fatalf("all-down M=%v, want -1", res.Stats.Magnetization)
	}
	for i := range e.Grid {
		e.Grid[i] = 1
	}
	res = e.Step()
	if math.Abs(res.Stats.Magnetization-1.0) > 0.01 {
		t.Fatalf("all-up M=%v, want 1", res.Stats.Magnetization)
	}
}

