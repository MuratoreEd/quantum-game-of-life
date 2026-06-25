package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	mrand "math/rand/v2"

	"github.com/coder/websocket"
)

// ---------------------------------------------------------------------------
// Globals (single server instance)
// ---------------------------------------------------------------------------

const (
	gridWidth  = 120
	gridHeight = 80
)

var (
	engine   *Engine
	hub      *Hub
	sweepMgr = &SweepManager{}
	ops      chan func()

	staticDir  string
	seedsDir   string
	resultsDir string
)

// ---------------------------------------------------------------------------
// WebSocket hub
// ---------------------------------------------------------------------------

type Client struct {
	conn   *websocket.Conn
	send   chan []byte
	ctx    context.Context
	cancel context.CancelFunc
}

type Hub struct {
	mu      sync.Mutex
	clients map[*Client]bool
}

func newHub() *Hub { return &Hub{clients: make(map[*Client]bool)} }

func (h *Hub) add(c *Client) {
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
}

func (h *Hub) dropLocked(c *Client) {
	delete(h.clients, c)
	c.cancel()
	close(c.send)
}

func (h *Hub) remove(c *Client) {
	h.mu.Lock()
	if h.clients[c] {
		h.dropLocked(c)
	}
	h.mu.Unlock()
}

func (h *Hub) sendTo(c *Client, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.clients[c] {
		return
	}
	select {
	case c.send <- data:
	default:
		h.dropLocked(c)
	}
}

func (h *Hub) broadcast(v any) {
	data := jsonMust(v)
	h.mu.Lock()
	for c := range h.clients {
		select {
		case c.send <- data:
		default:
			h.dropLocked(c)
		}
	}
	h.mu.Unlock()
}

func (c *Client) writeLoop() {
	for data := range c.send {
		if err := c.conn.Write(c.ctx, websocket.MessageText, data); err != nil {
			break
		}
	}
	c.conn.Close(websocket.StatusNormalClosure, "")
}

func (c *Client) readLoop() {
	defer hub.remove(c)
	for {
		_, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return
		}
		dispatch(data)
	}
}

// ---------------------------------------------------------------------------
// Sweep manager
// ---------------------------------------------------------------------------

type SweepManager struct {
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
}

func (s *SweepManager) tryStart() (context.Context, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.running = true
	s.cancel = cancel
	return ctx, true
}

func (s *SweepManager) finish() {
	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.mu.Unlock()
}

func (s *SweepManager) Cancel() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return false
	}
	if s.cancel != nil {
		s.cancel()
	}
	return true
}

func (s *SweepManager) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// ---------------------------------------------------------------------------
// Outgoing message helpers
// ---------------------------------------------------------------------------

type changesMsg struct {
	Type  string    `json:"type"`
	Cells [][3]any  `json:"cells"`
	Gen   int       `json:"gen"`
	Stats *Snapshot `json:"stats"`
}

func statusMsg() map[string]any {
	return map[string]any{
		"type":    "status",
		"running": engine.Running,
		"speed":   engine.Speed,
		"gen":     engine.Generation,
		"width":   engine.Width,
		"height":  engine.Height,
		"params": map[string]any{
			"coupling":         engine.Coupling,
			"temperature":      engine.Temperature,
			"transverse_field": engine.TransverseField,
			"external_field":   engine.ExternalField,
		},
	}
}

func fullStateMsg() map[string]any {
	cells, sup, ent := engine.FullState()
	return map[string]any{
		"type":       "full_state",
		"cells":      cells,
		"superposed": sup,
		"entangled":  ent,
		"gen":        engine.Generation,
	}
}

// ---------------------------------------------------------------------------
// Engine actor loop
// ---------------------------------------------------------------------------

func doStep() {
	res := engine.Step()
	hub.broadcast(changesMsg{
		Type: "changes", Cells: res.Changes,
		Gen: engine.Generation, Stats: res.Stats,
	})
}

func engineLoop() {
	prevRunning := false
	next := time.Now()
	for {
		var wait time.Duration
		if engine.Running {
			if !prevRunning {
				next = time.Now()
			}
			prevRunning = true
			wait = time.Until(next)
			if wait < 0 {
				wait = 0
			}
		} else {
			prevRunning = false
			wait = time.Hour
		}
		timer := time.NewTimer(wait)
		select {
		case op := <-ops:
			timer.Stop()
			op()
		case <-timer.C:
			if engine.Running {
				doStep()
				interval := time.Duration(float64(time.Second) / engine.Speed)
				if interval <= 0 {
					interval = time.Millisecond
				}
				next = next.Add(interval)
				if next.Before(time.Now()) {
					next = time.Now()
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Incoming message dispatch
// ---------------------------------------------------------------------------

type inMsg struct {
	Type      string             `json:"type"`
	Cells     [][3]any           `json:"cells"`
	Params    map[string]float64 `json:"params"`
	Value     float64            `json:"value"`
	Name      string             `json:"name"`
	X         int                `json:"x"`
	Y         int                `json:"y"`
	Divisions int                `json:"divisions"`
	MaxGens   int                `json:"max_gens"`
}

func dispatch(raw []byte) {
	var m inMsg
	if err := json.Unmarshal(raw, &m); err != nil {
		log.Printf("bad message: %v", err)
		return
	}

	switch m.Type {
	case "draw":
		cells := m.Cells
		ops <- func() {
			for _, c := range cells {
				engine.SetCell(toInt(c[0]), toInt(c[1]), toBool(c[2]))
			}
		}

	case "set_params":
		params := m.Params
		ops <- func() {
			applyParams(params)
			hub.broadcast(statusMsg())
		}

	case "set_speed":
		v := m.Value
		ops <- func() {
			if v > 0 {
				engine.Speed = v
			}
			hub.broadcast(statusMsg())
		}

	case "play":
		ops <- func() { engine.Running = true; hub.broadcast(statusMsg()) }

	case "pause":
		ops <- func() { engine.Running = false; hub.broadcast(statusMsg()) }

	case "step":
		ops <- func() {
			wasRunning := engine.Running
			engine.Running = false
			res := engine.Step()
			hub.broadcast(changesMsg{
				Type: "changes", Cells: res.Changes,
				Gen: engine.Generation, Stats: res.Stats,
			})
			engine.Running = wasRunning
			hub.broadcast(statusMsg())
		}

	case "clear":
		ops <- func() {
			engine.Running = false
			engine.Clear()
			hub.broadcast(map[string]any{
				"type": "full_state", "cells": []any{}, "superposed": []any{},
				"entangled": []any{}, "gen": 0,
			})
			hub.broadcast(map[string]any{"type": "stats", "stats": engine.Stats.Snapshot})
			hub.broadcast(statusMsg())
		}

	case "randomize":
		ops <- func() {
			engine.Running = false
			engine.Generation = 0
			engine.Stats.Reset()
			engine.randomize()
			hub.broadcast(fullStateMsg())
			hub.broadcast(statusMsg())
		}

	case "save_seed":
		name := sanitize(strings.TrimSpace(m.Name))
		ops <- func() {
			if name == "" {
				name = fmt.Sprintf("seed_%d", time.Now().Unix())
			}
			seed := snapshotSeed(name)
			hub.broadcast(map[string]any{
				"type": "seed_saved", "name": name,
				"cells": len(seed.Cells),
			})
		}

	case "run_sweep":
		divisions := m.Divisions
		if divisions == 0 {
			divisions = 10
		}
		maxGens := m.MaxGens
		if maxGens == 0 {
			maxGens = 1000
		}
		ops <- func() { startSweep(divisions, maxGens) }

	case "resume_sweep":
		name := strings.TrimSpace(m.Name)
		ops <- func() { startResume(name) }

	case "cancel_sweep":
		ops <- func() {
			if sweepMgr.Cancel() {
				hub.broadcast(map[string]any{"type": "sweep_error", "message": "sweep cancelled"})
			}
		}

	case "load_seed":
		name := sanitize(strings.TrimSpace(m.Name))
		params := m.Params
		ops <- func() { loadSeed(name, params) }
	}
}

func applyParams(params map[string]float64) {
	if v, ok := params["coupling"]; ok {
		engine.Coupling = v
	}
	if v, ok := params["temperature"]; ok {
		engine.Temperature = v
	}
	if v, ok := params["transverse_field"]; ok {
		engine.TransverseField = v
	}
	if v, ok := params["external_field"]; ok {
		engine.ExternalField = v
	}
}

func snapshotSeed(name string) *Seed {
	W := engine.Width
	seed := &Seed{Name: name, Width: engine.Width, Height: engine.Height}
	for i, v := range engine.Grid {
		if v == 1 {
			seed.Cells = append(seed.Cells, [2]int{i % W, i / W})
		}
	}
	if err := seed.writeFile(filepath.Join(seedsDir, name+".json")); err != nil {
		log.Printf("write seed: %v", err)
	}
	return seed
}

func startSweep(divisions, maxGens int) {
	if sweepMgr.isRunning() {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "a sweep is already running"})
		return
	}
	ts := time.Now().Format("20060102_150405")
	seedName := "sweep_" + ts
	seed := snapshotSeed(seedName)

	engine.Running = false
	hub.broadcast(statusMsg())

	outPath := filepath.Join(resultsDir, seedName+".csv")
	hub.broadcast(map[string]any{
		"type": "sweep_started", "seed": seedName,
		"divisions": divisions, "max_gens": maxGens, "out": outPath,
	})

	ctx, ok := sweepMgr.tryStart()
	if !ok {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "a sweep is already running"})
		return
	}
	go runSweep(ctx, seed, divisions, maxGens, defaultWorkers(), outPath, false, false, sweepEmitter(), sweepMgr)
}

func sweepEmitter() emitFunc {
	return func(typ string, payload map[string]any) {
		payload["type"] = "sweep_" + typ
		hub.broadcast(payload)
	}
}

func resolveResume(csvPath string) (seed *Seed, divisions, maxGens int, full bool, err error) {
	var seedName string
	if meta, ok := readMeta(csvPath); ok {
		seedName, divisions, maxGens, full = meta.SeedName, meta.Divisions, meta.MaxGens, meta.Full
	}
	if seedName == "" || divisions == 0 || maxGens == 0 {
		sn, div, mg, fl, e := inferFromCSV(csvPath)
		if e != nil {
			return nil, 0, 0, false, e
		}
		if seedName == "" {
			seedName = sn
		}
		if divisions == 0 {
			divisions = div
		}
		if maxGens == 0 {
			maxGens = mg
		}
		full = fl
	}
	seedPath := filepath.Join(seedsDir, seedName+".json")
	if !fileExists(seedPath) {
		return nil, 0, 0, false, fmt.Errorf("seed %q not found in seeds/ (needed to resume)", seedName)
	}
	seed, err = loadSeedFile(seedPath)
	if err != nil {
		return nil, 0, 0, false, err
	}
	return seed, divisions, maxGens, full, nil
}

func startResume(csvName string) {
	if sweepMgr.isRunning() {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "a sweep is already running"})
		return
	}
	safe := filepath.Base(csvName)
	if filepath.Ext(safe) != ".csv" {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "not a results CSV: " + safe})
		return
	}
	csvPath := filepath.Join(resultsDir, safe)
	if !fileExists(csvPath) {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "results file not found: " + safe})
		return
	}
	seed, divisions, maxGens, full, err := resolveResume(csvPath)
	if err != nil {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "cannot resume: " + err.Error()})
		return
	}

	engine.Running = false
	hub.broadcast(statusMsg())
	hub.broadcast(map[string]any{
		"type": "sweep_started", "seed": seed.Name,
		"divisions": divisions, "max_gens": maxGens, "out": csvPath, "resume": true,
	})

	ctx, ok := sweepMgr.tryStart()
	if !ok {
		hub.broadcast(map[string]any{"type": "sweep_error", "message": "a sweep is already running"})
		return
	}
	go runSweep(ctx, seed, divisions, maxGens, defaultWorkers(), csvPath, full, true, sweepEmitter(), sweepMgr)
}

func loadSeed(safe string, params map[string]float64) {
	seedPath := filepath.Join(seedsDir, safe+".json")
	log.Printf("[load_seed] name=%q exists=%v", safe, fileExists(seedPath))
	if safe == "" || !fileExists(seedPath) {
		name := safe
		if name == "" {
			name = "(empty name)"
		}
		hub.broadcast(map[string]any{"type": "seed_load_error", "message": "seed file not found: " + name})
		return
	}
	seed, err := loadSeedFile(seedPath)
	if err != nil {
		hub.broadcast(map[string]any{"type": "seed_load_error", "message": err.Error()})
		return
	}
	engine.Running = false
	engine.Clear()
	if len(seed.Cells) > 0 {
		applySeed(engine, seed)
	} else {
		engine.randomize()
	}
	applyParams(params)
	hub.broadcast(fullStateMsg())
	hub.broadcast(statusMsg())
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

func wsHandler(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{conn: conn, send: make(chan []byte, 64), ctx: ctx, cancel: cancel}
	hub.add(c)

	ready := make(chan struct{})
	ops <- func() {
		hub.sendTo(c, jsonMust(fullStateMsg()))
		hub.sendTo(c, jsonMust(statusMsg()))
		if engine.Stats.Snapshot != nil {
			hub.sendTo(c, jsonMust(map[string]any{"type": "stats", "stats": engine.Stats.Snapshot}))
		}
		close(ready)
	}
	<-ready

	go c.writeLoop()
	c.readLoop()
}

type resultFile struct {
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Modified float64 `json:"modified"`
}

func listResults(w http.ResponseWriter, r *http.Request) {
	entries, _ := os.ReadDir(resultsDir)
	files := []resultFile{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".csv") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, resultFile{
			Name:     e.Name(),
			Size:     info.Size(),
			Modified: float64(info.ModTime().UnixNano()) / 1e9,
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Modified > files[j].Modified })
	w.Header().Set("Content-Type", "application/json")
	w.Write(jsonMust(map[string]any{"files": files}))
}

func getResult(w http.ResponseWriter, r *http.Request) {
	safe := filepath.Base(r.PathValue("name"))
	if filepath.Ext(safe) != ".csv" {
		http.Error(w, "result not found", http.StatusNotFound)
		return
	}
	p := filepath.Join(resultsDir, safe)
	if !fileExists(p) {
		http.Error(w, "result not found", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, p)
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------

func initRuntime(baseDir string) {
	staticDir = filepath.Join(baseDir, "static")
	seedsDir = filepath.Join(baseDir, "seeds")
	resultsDir = filepath.Join(baseDir, "results")
	os.MkdirAll(seedsDir, 0755)
	os.MkdirAll(resultsDir, 0755)

	engine = NewEngine(gridWidth, gridHeight, mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64())))
	hub = newHub()
	ops = make(chan func(), 256)
	go engineLoop()
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wsHandler)
	mux.HandleFunc("GET /api/results", listResults)
	mux.HandleFunc("GET /api/results/{name}", getResult)
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir(staticDir))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(staticDir, "index.html"))
	})
	return mux
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "sweep" {
		runSweepCLI(os.Args[2:])
		return
	}

	var baseDir string
	var port int
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	fs.StringVar(&baseDir, "dir", ".", "base directory (contains static/, seeds/, results/)")
	fs.IntVar(&port, "port", 8765, "listen port")
	fs.Parse(os.Args[1:])

	initRuntime(baseDir)

	addr := fmt.Sprintf("0.0.0.0:%d", port)
	log.Printf("Ising Model (Go) listening on http://localhost:%d", port)
	if err := http.ListenAndServe(addr, newMux()); err != nil {
		log.Fatal(err)
	}
}
