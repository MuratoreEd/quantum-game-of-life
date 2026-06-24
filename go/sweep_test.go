package main

import (
	"context"
	"encoding/csv"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// --- Stats -----------------------------------------------------------------

func TestConnectedComponents(t *testing.T) {
	s := NewStats(40, 40)
	grid := make([]uint8, 40*40)
	set := func(x, y int) { grid[y*40+x] = 1 }
	// Two separate 2x2 blocks.
	for _, p := range []Pt{{2, 2}, {3, 2}, {2, 3}, {3, 3}} {
		set(p.X, p.Y)
	}
	for _, p := range []Pt{{20, 20}, {21, 20}, {20, 21}, {21, 21}} {
		set(p.X, p.Y)
	}
	count, largest := s.connectedComponents(grid)
	if count != 2 {
		t.Fatalf("components = %d, want 2", count)
	}
	if largest != 4 {
		t.Fatalf("largest = %d, want 4", largest)
	}
}

func TestCenterAndSpreadSingleCell(t *testing.T) {
	s := NewStats(40, 40)
	grid := make([]uint8, 40*40)
	grid[15*40+10] = 1 // (x=10, y=15)
	cx, cy, spread := s.centerAndSpread(grid)
	if math.Abs(cx-10) > 1e-6 || math.Abs(cy-15) > 1e-6 {
		t.Fatalf("center = (%v, %v), want (10, 15)", cx, cy)
	}
	if math.Abs(spread) > 1e-6 {
		t.Fatalf("single-cell spread = %v, want 0", spread)
	}
}

func TestPoissonBinomialSumsToOne(t *testing.T) {
	probs := [8]float64{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8}
	dp := poissonBinomial8(probs)
	sum := 0.0
	for _, p := range dp {
		sum += p
	}
	if math.Abs(sum-1.0) > 1e-9 {
		t.Fatalf("poisson-binomial sums to %v, want 1", sum)
	}
}

// --- Float formatting (CSV compatibility) ----------------------------------

func TestPyFloat(t *testing.T) {
	cases := map[float64]string{
		1.0:      "1.0",
		0.0:      "0.0",
		0.05:     "0.05",
		13.5:     "13.5",
		28.0:     "28.0",
		0.033333: "0.033333",
		1.266667: "1.266667",
		1.5:      "1.5",
	}
	for in, want := range cases {
		if got := pyFloat(in); got != want {
			t.Errorf("pyFloat(%v) = %q, want %q", in, got, want)
		}
	}
}

// --- Axes / configs --------------------------------------------------------

func TestLinspace(t *testing.T) {
	tp := linspace(0.0, 0.3, 10)
	if math.Abs(tp[1]-0.033333) > 1e-6 {
		t.Errorf("linspace tunneling_prob[1] = %v, want 0.033333", tp[1])
	}
	td := linspace(0.2, 5.0, 10)
	if math.Abs(td[2]-1.266667) > 1e-6 {
		t.Errorf("linspace tunneling_decay[2] = %v, want 1.266667", td[2])
	}
	if len(tp) != 10 {
		t.Errorf("linspace length = %d, want 10", len(tp))
	}
}

func TestBuildConfigsIndexOrder(t *testing.T) {
	// Two axes of 10 (tunneling_prob outer, tunneling_decay inner) — the layout
	// produced by a cells-only seed. config_index = idx_tp*10 + idx_td.
	axes := []Axis{
		{"tunneling_prob", linspace(0.0, 0.3, 10)},
		{"tunneling_decay", linspace(0.2, 5.0, 10)},
	}
	configs := buildConfigs(axes)
	if len(configs) != 100 {
		t.Fatalf("configs = %d, want 100", len(configs))
	}
	c := configs[12]
	if c.IdxTunnelingProb != 1 || c.IdxTunnelingDecay != 2 {
		t.Fatalf("config[12] idx = (%d, %d), want (1, 2)", c.IdxTunnelingProb, c.IdxTunnelingDecay)
	}
	if math.Abs(c.TunnelingProb-0.033333) > 1e-6 || math.Abs(c.TunnelingDecay-1.266667) > 1e-6 {
		t.Fatalf("config[12] values = (%v, %v)", c.TunnelingProb, c.TunnelingDecay)
	}
	// Unswept axes carry -1 (empty CSV cell) and base values.
	if c.IdxCollapseProb != -1 || c.CollapseProb != baseCollapseProb {
		t.Fatalf("config[12] collapse should be unswept/base, got idx=%d val=%v", c.IdxCollapseProb, c.CollapseProb)
	}
}

func TestDetectAxesCellsOnly(t *testing.T) {
	seed := &Seed{Width: 120, Height: 80, Cells: [][2]int{{60, 35}}}
	axes, _ := detectAxes(seed, 10, false)
	if len(axes) != 2 || axes[0].Name != "tunneling_prob" || axes[1].Name != "tunneling_decay" {
		t.Fatalf("cells-only axes = %+v, want [tunneling_prob, tunneling_decay]", axes)
	}
}

// --- Seed round-trip -------------------------------------------------------

func TestSeedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rt.json")
	orig := &Seed{
		Name: "rt", Width: 120, Height: 80,
		Cells:      [][2]int{{1, 2}, {3, 4}},
		Superposed: []SeedSuper{{5, 6, 0.5}},
		Entangled:  []SeedEnt{{7, 8, 9, 10, "anti"}},
	}
	if err := orig.writeFile(path); err != nil {
		t.Fatal(err)
	}
	got, err := loadSeedFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Width != 120 || got.Height != 80 || len(got.Cells) != 2 || len(got.Superposed) != 1 || len(got.Entangled) != 1 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if got.Superposed[0].Amp != 0.5 || got.Entangled[0].Mode != "anti" {
		t.Fatalf("round-trip detail mismatch: %+v", got)
	}
}

func TestLoadPythonSeedFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "py.json")
	// Exactly the format the Python server writes.
	os.WriteFile(path, []byte(`{"name":"py","width":120,"height":80,"cells":[[60,35],[58,36]],"superposed":[],"entangled":[]}`), 0644)
	seed, err := loadSeedFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed.Cells) != 2 || seed.Cells[0] != [2]int{60, 35} {
		t.Fatalf("python seed parse failed: %+v", seed.Cells)
	}
}

// --- Full sweep smoke test -------------------------------------------------

func TestRunSweepProducesCSV(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sweep.csv")
	seed := &Seed{
		Name: "smoke", Width: 40, Height: 40,
		Cells: [][2]int{{10, 10}, {11, 10}, {10, 11}, {11, 11}}, // a block
	}

	var plans, dones int
	emit := func(typ string, payload map[string]any) {
		switch typ {
		case "plan":
			plans++
		case "done":
			dones++
		case "error":
			t.Errorf("sweep error: %v", payload["message"])
		}
	}

	// Cells-only seed -> 2 axes; divisions=3 -> 9 configs.
	runSweep(context.Background(), seed, 3, 50, 2, out, false, false, emit, nil)

	if plans != 1 || dones != 1 {
		t.Fatalf("emit counts: plans=%d dones=%d, want 1/1", plans, dones)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 10 { // header + 9 configs
		t.Fatalf("CSV rows = %d, want 10 (header + 9)", len(rows))
	}
	if len(rows[0]) != len(FIELDNAMES) {
		t.Fatalf("CSV columns = %d, want %d", len(rows[0]), len(FIELDNAMES))
	}
	for i, h := range FIELDNAMES {
		if rows[0][i] != h {
			t.Fatalf("CSV header[%d] = %q, want %q", i, rows[0][i], h)
		}
	}
}

// --- Resume -----------------------------------------------------------------

func blockSeed() *Seed {
	return &Seed{
		Name: "block", Width: 40, Height: 40,
		Cells: [][2]int{{10, 10}, {11, 10}, {10, 11}, {11, 11}},
	}
}

func readConfigIndices(t *testing.T, path string) []int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := -1
	for i, h := range rows[0] {
		if h == "config_index" {
			col = i
		}
	}
	var out []int
	for _, r := range rows[1:] {
		n, _ := strconv.Atoi(r[col])
		out = append(out, n)
	}
	return out
}

func TestInferFromCSV(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "block.csv")
	nop := func(string, map[string]any) {}
	runSweep(context.Background(), blockSeed(), 3, 50, 2, out, false, false, nop, nil)

	name, div, maxGens, full, err := inferFromCSV(out)
	if err != nil {
		t.Fatal(err)
	}
	if name != "block" {
		t.Errorf("inferred seed_name = %q, want block", name)
	}
	if div != 3 {
		t.Errorf("inferred divisions = %d, want 3", div)
	}
	if full {
		t.Errorf("inferred full = true, want false (cells-only adaptive sweep)")
	}
	if maxGens < 1 {
		t.Errorf("inferred max_gens = %d, want >= 1", maxGens)
	}
}

func TestMetaRoundTrip(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "block.csv")
	nop := func(string, map[string]any) {}
	// A fresh run must drop a meta sidecar.
	runSweep(context.Background(), blockSeed(), 4, 123, 2, out, false, false, nop, nil)

	m, ok := readMeta(out)
	if !ok {
		t.Fatal("no meta sidecar written for fresh sweep")
	}
	if m.SeedName != "block" || m.Divisions != 4 || m.MaxGens != 123 || m.Full {
		t.Fatalf("meta = %+v, want {block 4 123 false}", m)
	}
}

func TestResumeCompletesWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "block.csv")
	nop := func(string, map[string]any) {}

	// Full run: 3x3 = 9 configs.
	runSweep(context.Background(), blockSeed(), 3, 50, 2, out, false, false, nop, nil)
	full := readConfigIndices(t, out)
	if len(full) != 9 {
		t.Fatalf("initial run produced %d rows, want 9", len(full))
	}

	// Truncate to header + first 5 data rows to simulate an interrupted sweep.
	f, _ := os.Open(out)
	rows, _ := csv.NewReader(f).ReadAll()
	f.Close()
	kept := rows[:6] // header + 5
	wf, _ := os.Create(out)
	w := csv.NewWriter(wf)
	w.UseCRLF = true
	w.WriteAll(kept)
	w.Flush()
	wf.Close()
	if got := readConfigIndices(t, out); len(got) != 5 {
		t.Fatalf("after truncation got %d rows, want 5", len(got))
	}

	// Resume: must append exactly the 4 missing configs.
	runSweep(context.Background(), blockSeed(), 3, 50, 2, out, false, true, nop, nil)

	final := readConfigIndices(t, out)
	seen := map[int]bool{}
	for _, idx := range final {
		if seen[idx] {
			t.Fatalf("duplicate config_index %d after resume", idx)
		}
		seen[idx] = true
	}
	if len(seen) != 9 {
		t.Fatalf("after resume have %d unique configs, want 9", len(seen))
	}
	for i := 0; i < 9; i++ {
		if !seen[i] {
			t.Fatalf("config_index %d missing after resume", i)
		}
	}
}

func TestResolveResumeMetaAndFallback(t *testing.T) {
	dir := t.TempDir()
	seedsDir = filepath.Join(dir, "seeds")
	resultsDir = filepath.Join(dir, "results")
	os.MkdirAll(seedsDir, 0755)
	os.MkdirAll(resultsDir, 0755)

	seed := blockSeed()
	if err := seed.writeFile(filepath.Join(seedsDir, "block.json")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(resultsDir, "block.csv")
	nop := func(string, map[string]any) {}
	runSweep(context.Background(), seed, 3, 77, 2, out, false, false, nop, nil)

	// With meta: exact divisions and max_gens.
	gotSeed, div, maxGens, full, err := resolveResume(out)
	if err != nil {
		t.Fatal(err)
	}
	if gotSeed == nil || div != 3 || maxGens != 77 || full {
		t.Fatalf("meta resolve = (%v, %d, %d, %v), want (seed, 3, 77, false)", gotSeed != nil, div, maxGens, full)
	}

	// Without meta: falls back to CSV inference (divisions still 3).
	os.Remove(metaPathFor(out))
	gotSeed, div, _, full, err = resolveResume(out)
	if err != nil {
		t.Fatal(err)
	}
	if gotSeed == nil || div != 3 || full {
		t.Fatalf("fallback resolve = (%v, %d, %v), want (seed, 3, false)", gotSeed != nil, div, full)
	}

	// Missing seed file must produce a clear error.
	os.Remove(filepath.Join(seedsDir, "block.json"))
	os.Remove(metaPathFor(out))
	if _, _, _, _, err := resolveResume(out); err == nil {
		t.Fatal("expected error when seed file is missing")
	}
}

func TestRunSweepCancellation(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cancel.csv")
	seed := &Seed{
		Name: "cancel", Width: 40, Height: 40,
		Cells: [][2]int{{10, 10}, {11, 10}, {10, 11}, {11, 11}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before starting

	var dones int
	emit := func(typ string, payload map[string]any) {
		if typ == "done" {
			dones++
		}
	}
	// Should return promptly without emitting "done".
	runSweep(ctx, seed, 5, 1000, 2, out, false, false, emit, nil)
	if dones != 0 {
		t.Fatalf("cancelled sweep emitted done %d times, want 0", dones)
	}
}
