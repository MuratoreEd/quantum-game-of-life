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

// steadyThresh: consecutive steps with |ΔM| < magEpsilon → magnetization converged.
const steadyThresh = 50

// paramOrder fixes the config_index numbering (last axis varies fastest).
var paramOrder = []string{
	"temperature", "transverse_field", "coupling", "external_field",
}

// ranges are the inclusive (min, max) sweep ranges per parameter.
var ranges = map[string][2]float64{
	"temperature":     {0.5, 5.0},
	"transverse_field": {0.0, 3.0},
	"coupling":        {0.5, 2.0},
	"external_field":  {-1.0, 1.0},
}

// Base defaults applied to every config; swept axes override these.
const (
	baseTemperature     = 2.5
	baseTransverseField = 0.0
	baseCoupling        = 1.0
	baseExternalField   = 0.0
)

// FIELDNAMES is the CSV column order for Ising sweeps.
var FIELDNAMES = []string{
	"seed_name", "config_index",
	"p_temperature", "p_transverse_field", "p_coupling", "p_external_field",
	"idx_temperature", "idx_transverse_field", "idx_coupling", "idx_external_field",
	"generations_run", "termination", "detected_period",
	"gens_to_ordered", "gens_to_stable",
	"population", "density",
	"magnetization", "abs_magnetization", "energy",
	"mean_magnetization", "mean_abs_magnetization", "mean_energy",
	"components", "largest_component", "center_x", "center_y", "spread",
	"phase", "steady_generations",
	"peak_population",
	"total_births", "total_deaths",
}

// ---------------------------------------------------------------------------
// Seed
// ---------------------------------------------------------------------------

type Seed struct {
	Name          string
	Width, Height int
	Cells         [][2]int
}

// seedJSON is the on-disk representation. superposed/entangled fields are read
// but ignored (kept for file-format compatibility with old seeds).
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
	return seed, nil
}

// writeFile serializes the seed to path in the standard JSON format.
func (s *Seed) writeFile(path string) error {
	cells := make([][2]int, 0, len(s.Cells))
	cells = append(cells, s.Cells...)
	dto := struct {
		Name       string   `json:"name"`
		Width      int      `json:"width"`
		Height     int      `json:"height"`
		Cells      [][2]int `json:"cells"`
		Superposed []any    `json:"superposed"`
		Entangled  []any    `json:"entangled"`
	}{s.Name, s.Width, s.Height, cells, []any{}, []any{}}
	data, err := json.Marshal(dto)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

// applySeed loads the seed's +1 spin positions onto the engine.
// If cells is empty the engine keeps its random (hot-start) state from NewEngine.
func applySeed(e *Engine, seed *Seed) {
	if len(seed.Cells) == 0 {
		return // hot start: NewEngine already randomized
	}
	for _, c := range seed.Cells {
		e.SetCell(c[0], c[1], true)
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

// detectAxes returns the sweep axes for a given seed.
// Default: temperature × transverse_field (the TFIM phase diagram).
// Full mode: all four Ising parameters.
func detectAxes(seed *Seed, divisions int, full bool) ([]Axis, []string) {
	if full {
		axes := make([]Axis, 0, len(paramOrder))
		for _, name := range paramOrder {
			r := ranges[name]
			axes = append(axes, Axis{name, linspace(r[0], r[1], divisions)})
		}
		return axes, []string{fmt.Sprintf("full grid: all %d params × %d divisions", len(axes), divisions)}
	}
	// Adaptive default: T × Γ — the TFIM quantum phase diagram.
	// T_c ≈ 2.27 (classical), Γ_c ≈ 3.04 (quantum critical point) for J=1.
	axes := []Axis{
		{"temperature", linspace(ranges["temperature"][0], ranges["temperature"][1], divisions)},
		{"transverse_field", linspace(ranges["transverse_field"][0], ranges["transverse_field"][1], divisions)},
	}
	return axes, []string{"T × Γ phase diagram (J=1, B=0); T_c≈2.27, Γ_c≈3.04 for J=1"}
}

// Config is one point in the parameter sweep.
type Config struct {
	Index           int
	Temperature     float64
	TransverseField float64
	Coupling        float64
	ExternalField   float64
	IdxTemperature  int
	IdxTransField   int
	IdxCoupling     int
	IdxExtField     int
}

func (cfg *Config) setAxis(name string, value float64, idx int) {
	switch name {
	case "temperature":
		cfg.Temperature, cfg.IdxTemperature = value, idx
	case "transverse_field":
		cfg.TransverseField, cfg.IdxTransField = value, idx
	case "coupling":
		cfg.Coupling, cfg.IdxCoupling = value, idx
	case "external_field":
		cfg.ExternalField, cfg.IdxExtField = value, idx
	}
}

// buildConfigs enumerates the Cartesian product of all axes.
// Last axis varies fastest (matches Python itertools.product for resume compat).
func buildConfigs(axes []Axis) []Config {
	total := 1
	for _, a := range axes {
		total *= len(a.Values)
	}
	configs := make([]Config, 0, total)
	for i := 0; i < total; i++ {
		cfg := Config{
			Index:           i,
			Temperature:     baseTemperature,
			TransverseField: baseTransverseField,
			Coupling:        baseCoupling,
			ExternalField:   baseExternalField,
			IdxTemperature:  -1,
			IdxTransField:   -1,
			IdxCoupling:     -1,
			IdxExtField:     -1,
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
	return mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64()))
}

func idxStr(i int) string {
	if i < 0 {
		return ""
	}
	return strconv.Itoa(i)
}

const orderedThresh = 0.9 // |M| above this → ferromagnetic

func runConfig(ctx context.Context, seed *Seed, cfg Config, maxGens int) []string {
	e := NewEngine(seed.Width, seed.Height, newRNGForConfig())
	// Clear to all-down, then apply seed cells.
	e.Clear()
	if len(seed.Cells) > 0 {
		applySeed(e, seed)
	} else {
		e.randomize() // empty seed → hot start
	}
	e.Coupling = cfg.Coupling
	e.Temperature = cfg.Temperature
	e.TransverseField = cfg.TransverseField
	e.ExternalField = cfg.ExternalField
	e.StatsLight = true

	// Burn in the first quarter of steps; average observables over the rest.
	burnIn := maxGens / 4
	if burnIn < 1 {
		burnIn = 1
	}

	var sumMag, sumAbsMag, sumEnergy float64
	nMeas := 0
	termination := "max_gens"
	gensToOrdered := -1
	gensToStable := -1

	for g := 1; g <= maxGens; g++ {
		if g&255 == 0 && ctx.Err() != nil {
			break
		}
		res := e.Step()
		st := res.Stats

		if g > burnIn {
			sumMag += st.Magnetization
			sumAbsMag += st.AbsMagnetization
			sumEnergy += st.Energy
			nMeas++
		}

		if gensToOrdered < 0 && st.AbsMagnetization > orderedThresh {
			gensToOrdered = g
		}

		if st.SteadyGenerations >= steadyThresh {
			termination = "stable"
			gensToStable = g
			break
		}
	}

	if gensToOrdered >= 0 && termination == "max_gens" {
		termination = "ordered"
	}

	final := e.Stats.Finalize(e.Grid)
	gensRun := e.Generation

	meanMag, meanAbsMag, meanEnergy := 0.0, 0.0, 0.0
	if nMeas > 0 {
		meanMag = roundN(sumMag/float64(nMeas), 4)
		meanAbsMag = roundN(sumAbsMag/float64(nMeas), 4)
		meanEnergy = roundN(sumEnergy/float64(nMeas), 4)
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
		pyFloat(cfg.Temperature),
		pyFloat(cfg.TransverseField),
		pyFloat(cfg.Coupling),
		pyFloat(cfg.ExternalField),
		idxStr(cfg.IdxTemperature),
		idxStr(cfg.IdxTransField),
		idxStr(cfg.IdxCoupling),
		idxStr(cfg.IdxExtField),
		strconv.Itoa(gensRun),
		termination,
		strconv.Itoa(final.Period),
		idxStr(gensToOrdered),
		idxStr(gensToStable),
		strconv.Itoa(final.Population),
		pyFloat(final.Density),
		pyFloat(final.Magnetization),
		pyFloat(final.AbsMagnetization),
		pyFloat(final.Energy),
		pyFloat(meanMag),
		pyFloat(meanAbsMag),
		pyFloat(meanEnergy),
		strconv.Itoa(deref(final.Components)),
		strconv.Itoa(deref(final.LargestComponent)),
		pyFloat(derefF(final.CenterX)),
		pyFloat(derefF(final.CenterY)),
		pyFloat(derefF(final.Spread)),
		final.Phase,
		strconv.Itoa(final.SteadyGenerations),
		strconv.Itoa(final.PeakPopulation),
		strconv.Itoa(final.TotalBirths),
		strconv.Itoa(final.TotalDeaths),
	}
}

// ---------------------------------------------------------------------------
// Sweep driver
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

// inferFromCSV reconstructs sweep parameters from a CSV when no meta sidecar exists.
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
		"idx_temperature", "idx_transverse_field",
		"idx_coupling", "idx_external_field",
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
	// Full mode swept coupling or external_field.
	for _, row := range rows[1:] {
		if get(row, "idx_coupling") != "" || get(row, "idx_external_field") != "" {
			full = true
			break
		}
	}
	if maxGens < 1 {
		maxGens = 1000
	}
	return
}

type emitFunc func(typ string, payload map[string]any)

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
		return
	}
	elapsed := time.Since(start).Seconds()
	emit("done", map[string]any{
		"total": totalAll, "rows": doneCount + len(done),
		"out": outPath, "elapsed": roundN(elapsed, 1),
	})
}

// ---------------------------------------------------------------------------
// CLI: `qgol sweep --seed ... [flags]`
// ---------------------------------------------------------------------------

func runSweepCLI(args []string) {
	fs := flag.NewFlagSet("sweep", flag.ExitOnError)
	seedPath := fs.String("seed", "", "path to seed JSON (required)")
	outPath := fs.String("out", "", "output CSV path")
	divisions := fs.Int("divisions", 10, "values per parameter axis")
	maxGens := fs.Int("max-gens", 1000, "generation cap per config")
	workers := fs.Int("workers", defaultWorkers(), "parallel workers")
	full := fs.Bool("full", false, "sweep all 4 Ising parameters")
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

	runSweep(context.Background(), seed, *divisions, *maxGens, *workers, out, *full, *resume, cliEmitter(), nil)
}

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
