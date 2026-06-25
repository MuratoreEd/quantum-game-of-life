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

// --- Stats helpers ---------------------------------------------------------

func TestConnectedComponents(t *testing.T) {
	s := NewStats(40, 40)
	grid := make([]int8, 40*40)
	set := func(x, y int) { grid[y*40+x] = 1 }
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
	grid := make([]int8, 40*40)
	grid[15*40+10] = 1 // (x=10, y=15)
	cx, cy, spread := s.centerAndSpread(grid)
	if math.Abs(cx-10) > 1e-6 || math.Abs(cy-15) > 1e-6 {
		t.Fatalf("center=(%v,%v), want (10,15)", cx, cy)
	}
	if math.Abs(spread) > 1e-6 {
		t.Fatalf("single-cell spread=%v, want 0", spread)
	}
}

// --- Float formatting ------------------------------------------------------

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
	tp := linspace(0.5, 5.0, 10)
	if math.Abs(tp[0]-0.5) > 1e-6 || math.Abs(tp[9]-5.0) > 1e-6 {
		t.Errorf("linspace endpoints: got %v..%v, want 0.5..5.0", tp[0], tp[9])
	}
	if len(tp) != 10 {
		t.Errorf("linspace length = %d, want 10", len(tp))
	}
}

func TestBuildConfigsIndexOrder(t *testing.T) {
	axes := []Axis{
		{"temperature", linspace(0.5, 5.0, 10)},
		{"transverse_field", linspace(0.0, 3.0, 10)},
	}
	configs := buildConfigs(axes)
	if len(configs) != 100 {
		t.Fatalf("configs = %d, want 100", len(configs))
	}
	// config[12] = T-index 1, Γ-index 2 (last axis varies fastest)
	c := configs[12]
	if c.IdxTemperature != 1 || c.IdxTransField != 2 {
		t.Fatalf("config[12] idx=(%d,%d), want (1,2)", c.IdxTemperature, c.IdxTransField)
	}
	// Unswept axes carry -1 and base defaults
	if c.IdxCoupling != -1 || c.Coupling != baseCoupling {
		t.Fatalf("config[12] coupling should be unswept/base, got idx=%d val=%v",
			c.IdxCoupling, c.Coupling)
	}
}

func TestDetectAxesDefault(t *testing.T) {
	seed := &Seed{Width: 120, Height: 80, Cells: [][2]int{{60, 35}}}
	axes, _ := detectAxes(seed, 10, false)
	if len(axes) != 2 || axes[0].Name != "temperature" || axes[1].Name != "transverse_field" {
		t.Fatalf("default axes = %+v, want [temperature, transverse_field]", axes)
	}
}

func TestDetectAxesFull(t *testing.T) {
	seed := &Seed{Width: 40, Height: 40}
	axes, _ := detectAxes(seed, 5, true)
	if len(axes) != 4 {
		t.Fatalf("full axes = %d, want 4", len(axes))
	}
}

// --- Seed round-trip -------------------------------------------------------

func TestSeedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rt.json")
	orig := &Seed{Name: "rt", Width: 120, Height: 80, Cells: [][2]int{{1, 2}, {3, 4}}}
	if err := orig.writeFile(path); err != nil {
		t.Fatal(err)
	}
	got, err := loadSeedFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Width != 120 || got.Height != 80 || len(got.Cells) != 2 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}

func TestLoadOldSeedFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "old.json")
	os.WriteFile(path, []byte(`{"name":"old","width":120,"height":80,`+
		`"cells":[[60,35],[58,36]],"superposed":[],"entangled":[]}`), 0644)
	seed, err := loadSeedFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed.Cells) != 2 || seed.Cells[0] != [2]int{60, 35} {
		t.Fatalf("old seed parse failed: %+v", seed.Cells)
	}
}

// --- Full sweep smoke test -------------------------------------------------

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

func TestRunSweepProducesCSV(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sweep.csv")
	seed := blockSeed()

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

	// 2 axes (T × Γ), divisions=3 → 9 configs.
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
	if len(rows) != 10 {
		t.Fatalf("CSV rows = %d, want 10 (header+9)", len(rows))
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

// --- Resume ----------------------------------------------------------------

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
		t.Errorf("inferred full = true, want false")
	}
	if maxGens < 1 {
		t.Errorf("inferred max_gens = %d, want >= 1", maxGens)
	}
}

func TestMetaRoundTrip(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "block.csv")
	nop := func(string, map[string]any) {}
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

	runSweep(context.Background(), blockSeed(), 3, 50, 2, out, false, false, nop, nil)
	if got := readConfigIndices(t, out); len(got) != 9 {
		t.Fatalf("initial run produced %d rows, want 9", len(got))
	}

	// Truncate to header + first 5 rows.
	f, _ := os.Open(out)
	rows, _ := csv.NewReader(f).ReadAll()
	f.Close()
	wf, _ := os.Create(out)
	w := csv.NewWriter(wf)
	w.UseCRLF = true
	w.WriteAll(rows[:6])
	w.Flush()
	wf.Close()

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

	gotSeed, div, maxGens, full, err := resolveResume(out)
	if err != nil {
		t.Fatal(err)
	}
	if gotSeed == nil || div != 3 || maxGens != 77 || full {
		t.Fatalf("meta resolve=(%v,%d,%d,%v), want (seed,3,77,false)", gotSeed != nil, div, maxGens, full)
	}

	os.Remove(metaPathFor(out))
	gotSeed, div, _, full, err = resolveResume(out)
	if err != nil {
		t.Fatal(err)
	}
	if gotSeed == nil || div != 3 || full {
		t.Fatalf("fallback resolve=(%v,%d,%v), want (seed,3,false)", gotSeed != nil, div, full)
	}

	os.Remove(filepath.Join(seedsDir, "block.json"))
	os.Remove(metaPathFor(out))
	if _, _, _, _, err := resolveResume(out); err == nil {
		t.Fatal("expected error when seed file is missing")
	}
}

func TestRunSweepCancellation(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cancel.csv")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var dones int
	emit := func(typ string, _ map[string]any) {
		if typ == "done" {
			dones++
		}
	}
	runSweep(ctx, blockSeed(), 5, 1000, 2, out, false, false, emit, nil)
	if dones != 0 {
		t.Fatalf("cancelled sweep emitted done %d times, want 0", dones)
	}
}
