package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const steadyThresh = 5 // consecutive unchanged gens => fixed point (deterministic only)

// paramOrder is the canonical sweep-axis order; it fixes config_index numbering
// (the last axis varies fastest, matching Python's itertools.product).
var paramOrder = []string{
	"tunneling_prob", "tunneling_decay", "collapse_prob",
	"entanglement_strength", "quantum_strength",
}

// ranges are the inclusive (min, max) sweep ranges per parameter.
var ranges = map[string][2]float64{
	"tunneling_prob":        {0.0, 0.3},
	"tunneling_decay":       {0.2, 5.0},
	"collapse_prob":         {0.0, 1.0},
	"entanglement_strength": {0.0, 1.0},
	"quantum_strength":      {0.0, 1.0},
}

// baseParams are the neutral defaults applied to every config; swept axes
// override these.
const (
	baseTunnelingProb   = 0.0
	baseTunnelingDecay  = 1.5
	baseCollapseProb    = 0.05
	baseEntStrength     = 1.0
	baseQuantumStrength = 1.0
)

// FIELDNAMES is the CSV column order (matches the Python sweep exactly).
var FIELDNAMES = []string{
	"seed_name", "config_index",
	"p_tunneling_prob", "p_tunneling_decay", "p_collapse_prob",
	"p_entanglement_strength", "p_quantum_strength",
	"idx_tunneling_prob", "idx_tunneling_decay", "idx_collapse_prob",
	"idx_entanglement_strength", "idx_quantum_strength",
	"generations_run", "termination", "detected_period",
	"gens_to_extinct", "gens_to_stable",
	"population", "density", "expected_population", "mean_population",
	"superposed", "mean_amplitude", "amplitude_entropy_bits", "entangled_pairs",
	"components", "largest_component", "center_x", "center_y", "spread",
	"phase", "steady_generations",
	"peak_population", "peak_expected_population", "peak_superposed",
	"total_births", "total_deaths", "total_collapses",
	"total_tunnel_in", "total_tunnel_out", "total_entanglement_fires",
}

// ---------------------------------------------------------------------------
// Seed
// ---------------------------------------------------------------------------

type SeedSuper struct {
	X, Y int
	Amp  float64
}

type SeedEnt struct {
	X1, Y1, X2, Y2 int
	Mode           string
}

type Seed struct {
	Name          string
	Width, Height int
	Cells         [][2]int
	Superposed    []SeedSuper
	Entangled     []SeedEnt
}

// seedJSON is the on-disk representation, using the mixed-array format that the
// original Python tooling reads and writes.
type seedJSON struct {
	Name       string  `json:"name"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Cells      [][]any `json:"cells"`
	Superposed [][]any `json:"superposed"`
	Entangled  [][]any `json:"entangled"`
}

func loadSeedFile(path string) (*Seed, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sj seedJSON
	if err := json.Unmarshal(data, &sj); err != nil {
		return nil, err
	}
	seed := &Seed{Name: sj.Name, Width: sj.Width, Height: sj.Height}
	if seed.Name == "" {
		seed.Name = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	for _, c := range sj.Cells {
		if len(c) >= 2 {
			seed.Cells = append(seed.Cells, [2]int{toInt(c[0]), toInt(c[1])})
		}
	}
	for _, sp := range sj.Superposed {
		if len(sp) >= 3 {
			seed.Superposed = append(seed.Superposed, SeedSuper{toInt(sp[0]), toInt(sp[1]), toFloat(sp[2])})
		}
	}
	for _, en := range sj.Entangled {
		if len(en) >= 4 {
			mode := "correlated"
			if len(en) > 4 {
				if m, ok := en[4].(string); ok {
					mode = m
				}
			}
			seed.Entangled = append(seed.Entangled, SeedEnt{toInt(en[0]), toInt(en[1]), toInt(en[2]), toInt(en[3]), mode})
		}
	}
	return seed, nil
}

// writeFile serializes the seed to seeds/<name>.json in the Python-compatible
// mixed-array format, with empty collections as [] rather than null.
func (s *Seed) writeFile(path string) error {
	cells := make([][2]int, 0, len(s.Cells))
	cells = append(cells, s.Cells...)
	superposed := make([][3]any, 0, len(s.Superposed))
	for _, sp := range s.Superposed {
		superposed = append(superposed, [3]any{sp.X, sp.Y, sp.Amp})
	}
	entangled := make([][5]any, 0, len(s.Entangled))
	for _, en := range s.Entangled {
		entangled = append(entangled, [5]any{en.X1, en.Y1, en.X2, en.Y2, en.Mode})
	}
	dto := struct {
		Name       string   `json:"name"`
		Width      int      `json:"width"`
		Height     int      `json:"height"`
		Cells      [][2]int `json:"cells"`
		Superposed [][3]any `json:"superposed"`
		Entangled  [][5]any `json:"entangled"`
	}{s.Name, s.Width, s.Height, cells, superposed, entangled}
	data, err := json.Marshal(dto)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func applySeed(e *Engine, seed *Seed) {
	for _, c := range seed.Cells {
		e.SetCell(c[0], c[1], true)
	}
	for _, sp := range seed.Superposed {
		e.SetSuperposition(sp.X, sp.Y, sp.Amp)
	}
	for _, en := range seed.Entangled {
		e.AddEntanglement(en.X1, en.Y1, en.X2, en.Y2, en.Mode)
	}
}

// ---------------------------------------------------------------------------
// Axes and configs
// ---------------------------------------------------------------------------

type Axis struct {
	Name   string
	Values []float64
}

func linspace(a, b float64, n int) []float64 {
	if n <= 1 {
		return []float64{roundN(a, 6)}
	}
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		out[i] = roundN(a+(b-a)*float64(i)/float64(n-1), 6)
	}
	return out
}

func detectAxes(seed *Seed, divisions int, full bool) ([]Axis, []string) {
	var notes []string
	var axes []Axis

	if full {
		for _, name := range paramOrder {
			r := ranges[name]
			axes = append(axes, Axis{name, linspace(r[0], r[1], divisions)})
		}
		notes = append(notes, fmt.Sprintf("full grid: all %d params x %d divisions", len(axes), divisions))
		return axes, notes
	}

	hasCells := len(seed.Cells) > 0 || len(seed.Superposed) > 0
	hasSup := len(seed.Superposed) > 0
	hasEnt := len(seed.Entangled) > 0

	if hasCells {
		r := ranges["tunneling_prob"]
		axes = append(axes, Axis{"tunneling_prob", linspace(r[0], r[1], divisions)})
		r = ranges["tunneling_decay"]
		axes = append(axes, Axis{"tunneling_decay", linspace(r[0], r[1], divisions)})
	} else {
		notes = append(notes, "seed is empty: nothing to sweep")
	}
	if hasSup {
		r := ranges["collapse_prob"]
		axes = append(axes, Axis{"collapse_prob", linspace(r[0], r[1], divisions)})
	} else {
		notes = append(notes, "collapse_prob held fixed (no superposed cells in seed)")
	}
	if hasEnt {
		r := ranges["entanglement_strength"]
		axes = append(axes, Axis{"entanglement_strength", linspace(r[0], r[1], divisions)})
	} else {
		notes = append(notes, "entanglement_strength held fixed (no entangled pairs in seed)")
	}
	notes = append(notes, "quantum_strength held at 1.0 (redundant with tunneling/entanglement)")
	return axes, notes
}

// Config is one point in the parameter sweep. Idx fields are -1 when the axis is
// not swept (rendered as an empty CSV cell).
type Config struct {
	Index                                                                                    int
	TunnelingProb, TunnelingDecay, CollapseProb, EntanglementStrength, QuantumStrength       float64
	IdxTunnelingProb, IdxTunnelingDecay, IdxCollapseProb, IdxEntStrength, IdxQuantumStrength int
}

func (cfg *Config) setAxis(name string, value float64, idx int) {
	switch name {
	case "tunneling_prob":
		cfg.TunnelingProb, cfg.IdxTunnelingProb = value, idx
	case "tunneling_decay":
		cfg.TunnelingDecay, cfg.IdxTunnelingDecay = value, idx
	case "collapse_prob":
		cfg.CollapseProb, cfg.IdxCollapseProb = value, idx
	case "entanglement_strength":
		cfg.EntanglementStrength, cfg.IdxEntStrength = value, idx
	case "quantum_strength":
		cfg.QuantumStrength, cfg.IdxQuantumStrength = value, idx
	}
}

// buildConfigs enumerates the Cartesian product of all axes. The last axis
// varies fastest so config_index matches Python's itertools.product ordering
// (required for --resume compatibility).
func buildConfigs(axes []Axis) []Config {
	total := 1
	for _, a := range axes {
		total *= len(a.Values)
	}
	configs := make([]Config, 0, total)
	for i := 0; i < total; i++ {
		cfg := Config{
			Index:                i,
			TunnelingProb:        baseTunnelingProb,
			TunnelingDecay:       baseTunnelingDecay,
			CollapseProb:         baseCollapseProb,
			EntanglementStrength: baseEntStrength,
			QuantumStrength:      baseQuantumStrength,
			IdxTunnelingProb:     -1,
			IdxTunnelingDecay:    -1,
			IdxCollapseProb:      -1,
			IdxEntStrength:       -1,
			IdxQuantumStrength:   -1,
		}
		rem := i
		for a := len(axes) - 1; a >= 0; a-- {
			n := len(axes[a].Values)
			j := rem % n
			rem /= n
			cfg.setAxis(axes[a].Name, axes[a].Values[j], j)
		}
		configs = append(configs, cfg)
	}
	return configs
}

// ---------------------------------------------------------------------------
// Per-config run
// ---------------------------------------------------------------------------

func newRNGForConfig() *mrand.Rand {
	// math/rand/v2's top-level source is auto-seeded at startup, so each config
	// gets an independent, non-reproducible stream (matching Python's unseeded
	// random module).
	return mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64()))
}

func idxStr(i int) string {
	if i < 0 {
		return ""
	}
	return strconv.Itoa(i)
}

func runConfig(ctx context.Context, seed *Seed, cfg Config, maxGens int) []string {
	e := NewEngine(seed.Width, seed.Height, newRNGForConfig())
	applySeed(e, seed)
	e.TunnelingProb = cfg.TunnelingProb
	e.TunnelingDecay = cfg.TunnelingDecay
	e.CollapseProb = cfg.CollapseProb
	e.EntanglementStrength = cfg.EntanglementStrength
	e.QuantumStrength = cfg.QuantumStrength
	e.StatsLight = true

	// A config is deterministic (so fixed-point / cycle detection is valid) only
	// when no stochastic source is active.
	effTunnel := cfg.TunnelingProb * cfg.QuantumStrength
	effEnt := cfg.EntanglementStrength * cfg.QuantumStrength
	deterministic := effTunnel == 0.0 && len(seed.Superposed) == 0 &&
		(len(seed.Entangled) == 0 || effEnt == 0.0)

	sumPop := 0
	termination := "max_gens"
	gensToExtinct := -1
	gensToStable := -1

	for g := 1; g <= maxGens; g++ {
		if g&255 == 0 && ctx.Err() != nil {
			break
		}
		res := e.Step()
		s := res.Stats
		sumPop += s.Population

		if s.Population == 0 && s.Superposed == 0 {
			termination = "extinct"
			gensToExtinct = g
			break
		}
		if deterministic && (s.Period > 0 || s.SteadyGenerations >= steadyThresh) {
			if s.Period > 1 {
				termination = "cycle"
			} else {
				termination = "fixed_point"
			}
			gensToStable = g
			break
		}
	}

	final := e.Stats.Finalize(e.Grid)
	gensRun := e.Generation
	meanPop := 0.0
	if gensRun > 0 {
		meanPop = roundN(float64(sumPop)/float64(gensRun), 3)
	}

	gensExtinctStr := ""
	if gensToExtinct >= 0 {
		gensExtinctStr = strconv.Itoa(gensToExtinct)
	}
	gensStableStr := ""
	if gensToStable >= 0 {
		gensStableStr = strconv.Itoa(gensToStable)
	}

	deref := func(p *int) int {
		if p == nil {
			return 0
		}
		return *p
	}
	derefF := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}

	return []string{
		seed.Name,
		strconv.Itoa(cfg.Index),
		pyFloat(cfg.TunnelingProb),
		pyFloat(cfg.TunnelingDecay),
		pyFloat(cfg.CollapseProb),
		pyFloat(cfg.EntanglementStrength),
		pyFloat(cfg.QuantumStrength),
		idxStr(cfg.IdxTunnelingProb),
		idxStr(cfg.IdxTunnelingDecay),
		idxStr(cfg.IdxCollapseProb),
		idxStr(cfg.IdxEntStrength),
		idxStr(cfg.IdxQuantumStrength),
		strconv.Itoa(gensRun),
		termination,
		strconv.Itoa(final.Period),
		gensExtinctStr,
		gensStableStr,
		strconv.Itoa(final.Population),
		pyFloat(final.Density),
		pyFloat(final.ExpectedPopulation),
		pyFloat(meanPop),
		strconv.Itoa(final.Superposed),
		pyFloat(final.MeanAmplitude),
		pyFloat(final.AmplitudeEntropyBits),
		strconv.Itoa(final.EntangledPairs),
		strconv.Itoa(deref(final.Components)),
		strconv.Itoa(deref(final.LargestComponent)),
		pyFloat(derefF(final.CenterX)),
		pyFloat(derefF(final.CenterY)),
		pyFloat(derefF(final.Spread)),
		final.Phase,
		strconv.Itoa(final.SteadyGenerations),
		strconv.Itoa(final.PeakPopulation),
		pyFloat(final.PeakExpectedPopulation),
		strconv.Itoa(final.PeakSuperposed),
		strconv.Itoa(final.TotalBirths),
		strconv.Itoa(final.TotalDeaths),
		strconv.Itoa(final.TotalCollapses),
		strconv.Itoa(final.TotalTunnelIn),
		strconv.Itoa(final.TotalTunnelOut),
		strconv.Itoa(final.TotalEntanglementFires),
	}
}

// ---------------------------------------------------------------------------
// Sweep driver (in-process worker pool)
// ---------------------------------------------------------------------------

func defaultWorkers() int {
	n := runtime.NumCPU() - 2
	if n < 1 {
		n = 1
	}
	return n
}

func loadDoneIndices(outPath string) map[int]bool {
	done := make(map[int]bool)
	f, err := os.Open(outPath)
	if err != nil {
		return done
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 1 {
		return done
	}
	header := rows[0]
	col := -1
	for i, h := range header {
		if h == "config_index" {
			col = i
			break
		}
	}
	if col < 0 {
		return done
	}
	for _, row := range rows[1:] {
		if col < len(row) {
			if idx, err := strconv.Atoi(row[col]); err == nil {
				done[idx] = true
			}
		}
	}
	return done
}

// ---------------------------------------------------------------------------
// Resume metadata
// ---------------------------------------------------------------------------

// sweepMeta is a small sidecar written next to each CSV so a sweep can be
// resumed exactly (seed, grid resolution, and cap), without re-deriving them.
type sweepMeta struct {
	SeedName  string `json:"seed_name"`
	Divisions int    `json:"divisions"`
	MaxGens   int    `json:"max_gens"`
	Full      bool   `json:"full"`
}

func metaPathFor(csvPath string) string {
	return strings.TrimSuffix(csvPath, ".csv") + ".meta.json"
}

func writeMeta(csvPath, seedName string, divisions, maxGens int, full bool) {
	data, err := json.Marshal(sweepMeta{seedName, divisions, maxGens, full})
	if err == nil {
		os.WriteFile(metaPathFor(csvPath), data, 0644)
	}
}

func readMeta(csvPath string) (sweepMeta, bool) {
	data, err := os.ReadFile(metaPathFor(csvPath))
	if err != nil {
		return sweepMeta{}, false
	}
	var m sweepMeta
	if json.Unmarshal(data, &m) != nil {
		return sweepMeta{}, false
	}
	return m, true
}

// inferFromCSV reconstructs the sweep parameters from a finished/partial CSV
// when no meta sidecar exists (e.g. CSVs produced before resume support). The
// seed name, swept-axis sizes, full-mode flag, and generation cap are all
// recoverable from the rows the workers already wrote.
func inferFromCSV(csvPath string) (seedName string, divisions, maxGens int, full bool, err error) {
	f, err := os.Open(csvPath)
	if err != nil {
		return
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return
	}
	if len(rows) < 2 {
		err = fmt.Errorf("CSV %q has no data rows", filepath.Base(csvPath))
		return
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[h] = i
	}
	get := func(row []string, name string) string {
		if i, ok := col[name]; ok && i < len(row) {
			return row[i]
		}
		return ""
	}
	idxCols := []string{
		"idx_tunneling_prob", "idx_tunneling_decay", "idx_collapse_prob",
		"idx_entanglement_strength", "idx_quantum_strength",
	}
	maxIdx := -1
	for _, row := range rows[1:] {
		if seedName == "" {
			seedName = get(row, "seed_name")
		}
		for _, ic := range idxCols {
			if v := get(row, ic); v != "" {
				if n, e := strconv.Atoi(v); e == nil && n > maxIdx {
					maxIdx = n
				}
			}
		}
		if g, e := strconv.Atoi(get(row, "generations_run")); e == nil && g > maxGens {
			maxGens = g
		}
	}
	divisions = maxIdx + 1
	if divisions < 2 {
		divisions = 2
	}
	// Only full-mode sweeps vary quantum_strength, so its presence is a reliable
	// signal that all five axes were swept (matters for config_index alignment).
	full = false
	for _, row := range rows[1:] {
		if get(row, "idx_quantum_strength") != "" {
			full = true
			break
		}
	}
	if maxGens < 1 {
		maxGens = 10000
	}
	return
}

// emitFunc receives progress events. The server wraps each as a sweep_<type>
// broadcast; the CLI renders human-readable progress.
type emitFunc func(typ string, payload map[string]any)

// runSweep executes the full parameter sweep with a goroutine worker pool,
// streaming rows to outPath and progress via emit. mgr (if non-nil) is marked
// finished on return. It honours ctx cancellation.
func runSweep(ctx context.Context, seed *Seed, divisions, maxGens, workers int,
	outPath string, full, resume bool, emit emitFunc, mgr *SweepManager) {

	if mgr != nil {
		defer mgr.finish()
	}

	axes, notes := detectAxes(seed, divisions, full)
	configs := buildConfigs(axes)
	totalAll := len(configs)

	done := map[int]bool{}
	if resume {
		done = loadDoneIndices(outPath)
	}
	pending := make([]Config, 0, len(configs))
	for _, c := range configs {
		if resume && done[c.Index] {
			continue
		}
		pending = append(pending, c)
	}

	// Record how to resume this CSV later (fresh runs only — never clobber the
	// original parameters when appending to an existing sweep).
	if !resume {
		writeMeta(outPath, seed.Name, divisions, maxGens, full)
	}

	axesMap := map[string]any{}
	for _, a := range axes {
		axesMap[a.Name] = len(a.Values)
	}
	emit("plan", map[string]any{
		"seed": seed.Name, "axes": axesMap, "notes": notes,
		"total": totalAll, "pending": len(pending), "skipped": len(done),
		"max_gens": maxGens, "workers": workers, "out": outPath,
	})

	if len(pending) == 0 {
		emit("done", map[string]any{
			"total": totalAll, "rows": len(done), "out": outPath, "elapsed": 0.0,
		})
		return
	}

	writeHeader := !(resume && fileExists(outPath))
	flag := os.O_CREATE | os.O_WRONLY
	if resume && fileExists(outPath) {
		flag |= os.O_APPEND
	} else {
		flag |= os.O_TRUNC
	}
	f, err := os.OpenFile(outPath, flag, 0644)
	if err != nil {
		emit("error", map[string]any{"message": err.Error()})
		return
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.UseCRLF = true
	if writeHeader {
		w.Write(FIELDNAMES)
		w.Flush()
	}

	jobs := make(chan Config)
	results := make(chan []string, workers)

	// Workers
	workerDone := make(chan struct{}, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer func() { workerDone <- struct{}{} }()
			for cfg := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- runConfig(ctx, seed, cfg, maxGens)
			}
		}()
	}
	// Feeder
	go func() {
		defer close(jobs)
		for _, c := range pending {
			select {
			case jobs <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	// Closer
	go func() {
		for i := 0; i < workers; i++ {
			<-workerDone
		}
		close(results)
	}()

	start := time.Now()
	var lastEmit time.Time
	doneCount := 0
	for row := range results {
		w.Write(row)
		doneCount++
		now := time.Now()
		if now.Sub(lastEmit) >= 400*time.Millisecond || doneCount == len(pending) {
			w.Flush()
			elapsed := now.Sub(start).Seconds()
			rate := 0.0
			if elapsed > 0 {
				rate = float64(doneCount) / elapsed
			}
			eta := 0.0
			if rate > 0 {
				eta = float64(len(pending)-doneCount) / rate
			}
			emit("progress", map[string]any{
				"done": doneCount, "total": len(pending),
				"elapsed": roundN(elapsed, 1), "eta": roundN(eta, 1), "rate": roundN(rate, 2),
			})
			lastEmit = now
		}
	}
	w.Flush()

	if ctx.Err() != nil {
		// Cancelled: the cancel handler already emitted sweep_error.
		return
	}
	elapsed := time.Since(start).Seconds()
	emit("done", map[string]any{
		"total": totalAll, "rows": doneCount + len(done),
		"out": outPath, "elapsed": roundN(elapsed, 1),
	})
}

// ---------------------------------------------------------------------------
// CLI entry point: `quantumgol sweep --seed ... [flags]`
// ---------------------------------------------------------------------------

func runSweepCLI(args []string) {
	fs := flag.NewFlagSet("sweep", flag.ExitOnError)
	seedPath := fs.String("seed", "", "path to seed JSON (required)")
	outPath := fs.String("out", "", "output CSV path")
	divisions := fs.Int("divisions", 10, "values per parameter axis")
	maxGens := fs.Int("max-gens", 10000, "generation cap per config")
	workers := fs.Int("workers", defaultWorkers(), "parallel workers")
	full := fs.Bool("full", false, "brute-force the full 5-parameter grid")
	resume := fs.Bool("resume", false, "skip configs already present in --out")
	fs.Parse(args)

	if *seedPath == "" {
		fmt.Fprintln(os.Stderr, "error: --seed is required")
		os.Exit(2)
	}
	seed, err := loadSeedFile(*seedPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading seed: %v\n", err)
		os.Exit(1)
	}
	if seed.Width == 0 || seed.Height == 0 {
		fmt.Fprintln(os.Stderr, "error: seed missing width/height")
		os.Exit(1)
	}

	out := *outPath
	if out == "" {
		ts := time.Now().Format("20060102_150405")
		out = filepath.Join("results", fmt.Sprintf("%s_%s.csv", seed.Name, ts))
	}
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "error creating output dir: %v\n", err)
		os.Exit(1)
	}

	emit := cliEmitter()
	runSweep(context.Background(), seed, *divisions, *maxGens, *workers, out, *full, *resume, emit, nil)
}

// cliEmitter renders sweep progress to stderr with a live progress bar.
func cliEmitter() emitFunc {
	isTTY := isTerminal(os.Stderr)
	return func(typ string, payload map[string]any) {
		switch typ {
		case "plan":
			fmt.Fprintf(os.Stderr, "Sweep '%v': %v configs (%v to run, %v done), <= %v gens, %v workers\n",
				payload["seed"], payload["total"], payload["pending"], payload["skipped"],
				payload["max_gens"], payload["workers"])
			if notes, ok := payload["notes"].([]string); ok {
				for _, n := range notes {
					fmt.Fprintf(os.Stderr, "  - %s\n", n)
				}
			}
			fmt.Fprintf(os.Stderr, "Output: %v\n", payload["out"])
		case "progress":
			if !isTTY {
				return
			}
			done := toInt(payload["done"])
			total := toInt(payload["total"])
			elapsed := toFloat(payload["elapsed"])
			eta := toFloat(payload["eta"])
			width := 28
			frac := 1.0
			if total > 0 {
				frac = float64(done) / float64(total)
			}
			filled := int(frac * float64(width))
			bar := strings.Repeat("#", filled) + strings.Repeat("-", width-filled)
			fmt.Fprintf(os.Stderr, "\r[%s] %d/%d (%5.1f%%)  elapsed %6.0fs  eta %6.0fs ",
				bar, done, total, frac*100, elapsed, eta)
		case "done":
			if isTTY {
				fmt.Fprintln(os.Stderr)
			}
			fmt.Fprintf(os.Stderr, "Done in %vs · %v rows → %v\n",
				payload["elapsed"], payload["rows"], payload["out"])
		case "error":
			fmt.Fprintf(os.Stderr, "\nError: %v\n", payload["message"])
		}
	}
}
