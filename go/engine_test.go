package main

import (
	mrand "math/rand/v2"
	"testing"
)

func testEngine(w, h int) *Engine {
	// Fixed-seed RNG for reproducible quantum tests.
	return NewEngine(w, h, mrand.New(mrand.NewPCG(1, 2)))
}

func aliveSet(e *Engine) map[Pt]bool {
	out := map[Pt]bool{}
	for i, v := range e.Grid {
		if v == 1 {
			out[Pt{i % e.Width, i / e.Width}] = true
		}
	}
	return out
}

func population(e *Engine) int {
	n := 0
	for _, v := range e.Grid {
		n += int(v)
	}
	return n
}

// --- Classical correctness -------------------------------------------------

func TestBlockIsStillLife(t *testing.T) {
	e := testEngine(40, 40)
	block := []Pt{{10, 10}, {11, 10}, {10, 11}, {11, 11}}
	for _, p := range block {
		e.SetCell(p.X, p.Y, true)
	}
	for i := 0; i < 10; i++ {
		e.Step()
	}
	if got := population(e); got != 4 {
		t.Fatalf("block population = %d, want 4", got)
	}
	alive := aliveSet(e)
	for _, p := range block {
		if !alive[p] {
			t.Fatalf("block cell %v died", p)
		}
	}
	// A still life has period 1.
	if e.Stats.Snapshot.Period != 1 {
		t.Fatalf("block period = %d, want 1", e.Stats.Snapshot.Period)
	}
}

func TestBlinkerPeriod2(t *testing.T) {
	e := testEngine(40, 40)
	for _, p := range []Pt{{10, 10}, {11, 10}, {12, 10}} {
		e.SetCell(p.X, p.Y, true)
	}
	// Step 1: horizontal -> vertical.
	e.Step()
	want := map[Pt]bool{{11, 9}: true, {11, 10}: true, {11, 11}: true}
	if got := aliveSet(e); !sameSet(got, want) {
		t.Fatalf("blinker after 1 step = %v, want vertical %v", got, want)
	}
	// Step 2: vertical -> horizontal.
	e.Step()
	want = map[Pt]bool{{10, 10}: true, {11, 10}: true, {12, 10}: true}
	if got := aliveSet(e); !sameSet(got, want) {
		t.Fatalf("blinker after 2 steps = %v, want horizontal %v", got, want)
	}
	// Period is only detectable once a recorded state recurs: the gen-1 vertical
	// state reappears at gen 3, so the period (2) is reported from step 3 on.
	e.Step()
	if e.Stats.Snapshot.Period != 2 {
		t.Fatalf("blinker period = %d, want 2", e.Stats.Snapshot.Period)
	}
}

func TestGliderTranslates(t *testing.T) {
	e := testEngine(60, 60)
	glider := []Pt{{21, 20}, {22, 21}, {20, 22}, {21, 22}, {22, 22}}
	for _, p := range glider {
		e.SetCell(p.X, p.Y, true)
	}
	for i := 0; i < 4; i++ {
		e.Step()
	}
	if got := population(e); got != 5 {
		t.Fatalf("glider population = %d, want 5", got)
	}
	// After 4 generations the glider is translated by (+1, +1).
	want := map[Pt]bool{}
	for _, p := range glider {
		want[Pt{p.X + 1, p.Y + 1}] = true
	}
	if got := aliveSet(e); !sameSet(got, want) {
		t.Fatalf("glider after 4 steps = %v, want %v", got, want)
	}
}

func TestToroidalWrap(t *testing.T) {
	// A blinker straddling the right/left edge must still oscillate.
	e := testEngine(5, 5)
	for _, p := range []Pt{{4, 2}, {0, 2}, {1, 2}} {
		e.SetCell(p.X, p.Y, true)
	}
	e.Step()
	// Vertical blinker centred on x=0: (0,1),(0,2),(0,3).
	want := map[Pt]bool{{0, 1}: true, {0, 2}: true, {0, 3}: true}
	if got := aliveSet(e); !sameSet(got, want) {
		t.Fatalf("wrapped blinker = %v, want %v", got, want)
	}
}

// --- Change-delta format ---------------------------------------------------

func TestChangesReproduceGrid(t *testing.T) {
	e := testEngine(40, 40)
	for _, p := range []Pt{{10, 10}, {11, 10}, {12, 10}} {
		e.SetCell(p.X, p.Y, true)
	}
	// Mirror grid that we mutate purely by applying the change deltas.
	mirror := map[Pt]bool{{10, 10}: true, {11, 10}: true, {12, 10}: true}
	for i := 0; i < 6; i++ {
		res := e.Step()
		for _, ch := range res.Changes {
			x, ok1 := ch[0].(int)
			y, ok2 := ch[1].(int)
			alive, ok3 := ch[2].(bool)
			if !ok1 || !ok2 || !ok3 {
				t.Fatalf("change %v has wrong element types", ch)
			}
			if alive {
				mirror[Pt{x, y}] = true
			} else {
				delete(mirror, Pt{x, y})
			}
		}
		if !sameSet(aliveSet(e), mirror) {
			t.Fatalf("after step %d, change deltas diverged from grid", i+1)
		}
	}
}

func TestEmptyChangesMarshalAsArray(t *testing.T) {
	e := testEngine(10, 10) // empty board
	res := e.Step()
	if res.Changes == nil || res.QChanges == nil {
		t.Fatalf("Changes/QChanges must be non-nil (so they marshal to [])")
	}
	data := string(jsonMust(changesMsgForTest(res)))
	if !contains(data, `"cells":[]`) || !contains(data, `"q_changes":[]`) {
		t.Fatalf("empty deltas did not marshal to []: %s", data)
	}
}

// --- Quantum passes --------------------------------------------------------

func TestSuperpositionPreservedWhenCollapseZero(t *testing.T) {
	e := testEngine(40, 40)
	e.CollapseProb = 0.0
	for _, p := range []Pt{{10, 10}, {11, 10}, {10, 11}, {11, 11}} {
		e.SetCell(p.X, p.Y, true)
	}
	e.SetSuperposition(20, 20, 0.5)
	for i := 0; i < 20; i++ {
		e.Step()
	}
	if amp, ok := e.QCells[Pt{20, 20}]; !ok {
		t.Fatalf("superposed cell vanished with collapse_prob=0")
	} else if amp <= 0 || amp >= 1 {
		t.Fatalf("amplitude %v left (0,1)", amp)
	}
}

func TestCollapseAtProbOne(t *testing.T) {
	e := testEngine(40, 40)
	e.CollapseProb = 1.0
	e.SetSuperposition(20, 20, 0.999)
	res := e.Step()
	if len(e.QCells) != 0 {
		t.Fatalf("collapse_prob=1 left %d superposed cells", len(e.QCells))
	}
	if res.Stats.Collapses != 1 {
		t.Fatalf("collapses = %d, want 1", res.Stats.Collapses)
	}
	// A q_change removal (x, y, nil) must be emitted.
	found := false
	for _, q := range res.QChanges {
		if q[0].(int) == 20 && q[1].(int) == 20 && q[2] == nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("no removal q_change emitted on collapse: %v", res.QChanges)
	}
}

func TestTunnelingProducesEvents(t *testing.T) {
	e := testEngine(40, 40)
	e.TunnelingProb = 0.3
	e.TunnelingDecay = 1.5
	for _, p := range []Pt{{20, 20}, {21, 20}, {20, 21}, {21, 21}} {
		e.SetCell(p.X, p.Y, true)
	}
	for i := 0; i < 30; i++ {
		e.Step()
	}
	total := e.Stats.totalTunnelIn + e.Stats.totalTunnelOut
	if total == 0 {
		t.Fatalf("expected some tunneling events with prob=0.3, got 0")
	}
}

func TestEntanglementFires(t *testing.T) {
	e := testEngine(40, 40)
	e.EntanglementStrength = 1.0
	// A blinker drives changes at (12,10); entangle that cell with a distant one.
	for _, p := range []Pt{{10, 10}, {11, 10}, {12, 10}} {
		e.SetCell(p.X, p.Y, true)
	}
	e.AddEntanglement(12, 10, 30, 30, "correlated")
	fired := false
	for i := 0; i < 6; i++ {
		res := e.Step()
		if res.Stats.EntanglementFires > 0 {
			fired = true
		}
	}
	if !fired {
		t.Fatalf("entanglement never fired over 6 steps")
	}
}

// --- helpers ---------------------------------------------------------------

func sameSet(a, b map[Pt]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func changesMsgForTest(res *StepResult) changesMsg {
	return changesMsg{Type: "changes", Cells: res.Changes, QChanges: res.QChanges, Gen: 1, Stats: res.Stats}
}
