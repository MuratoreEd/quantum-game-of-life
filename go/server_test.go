package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func readMsg(ctx context.Context, t *testing.T, c *websocket.Conn) map[string]any {
	t.Helper()
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("ws unmarshal: %v (%s)", err, data)
	}
	return m
}

func send(ctx context.Context, t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	if err := c.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("ws write: %v", err)
	}
}

// dialWS connects and raises the client read limit so large full_state messages
// (randomized Ising grid ≈ 40 KB) don't trip the default 32 KB limit.
func dialWS(ctx context.Context, t *testing.T, srvURL string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws"
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c.SetReadLimit(1 << 20)
	return c
}

// TestServerWebSocketProtocol exercises the live wire protocol end-to-end.
func TestServerWebSocketProtocol(t *testing.T) {
	initRuntime(t.TempDir())
	srv := httptest.NewServer(newMux())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := dialWS(ctx, t, srv.URL)
	defer c.Close(websocket.StatusNormalClosure, "")

	// On connect: full_state then status.
	if m := readMsg(ctx, t, c); m["type"] != "full_state" {
		t.Fatalf("first message type = %v, want full_state", m["type"])
	}
	status := readMsg(ctx, t, c)
	if status["type"] != "status" {
		t.Fatalf("second message type = %v, want status", status["type"])
	}
	if status["width"].(float64) != gridWidth || status["height"].(float64) != gridHeight {
		t.Fatalf("status dims = %vx%v, want %dx%d", status["width"], status["height"], gridWidth, gridHeight)
	}
	if _, ok := status["params"].(map[string]any); !ok {
		t.Fatalf("status missing params map: %v", status)
	}

	// Draw a spin and step once; expect a changes message with Gen=1 + stats.
	send(ctx, t, c, map[string]any{
		"type":  "draw",
		"cells": [][]any{{10, 10, true}},
	})
	send(ctx, t, c, map[string]any{"type": "step"})

	changes := readMsg(ctx, t, c)
	if changes["type"] != "changes" {
		t.Fatalf("expected changes, got %v", changes["type"])
	}
	if changes["gen"].(float64) != 1 {
		t.Fatalf("changes gen = %v, want 1", changes["gen"])
	}
	if _, ok := changes["stats"].(map[string]any); !ok {
		t.Fatalf("changes message missing stats payload")
	}
}

func TestServerSetParams(t *testing.T) {
	initRuntime(t.TempDir())
	srv := httptest.NewServer(newMux())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := dialWS(ctx, t, srv.URL)
	defer c.Close(websocket.StatusNormalClosure, "")

	readMsg(ctx, t, c) // full_state
	readMsg(ctx, t, c) // status

	send(ctx, t, c, map[string]any{
		"type":   "set_params",
		"params": map[string]float64{"temperature": 1.5, "coupling": 2.0},
	})

	status := readMsg(ctx, t, c)
	if status["type"] != "status" {
		t.Fatalf("expected status after set_params, got %v", status["type"])
	}
	params, _ := status["params"].(map[string]any)
	if params == nil {
		t.Fatalf("status missing params: %v", status)
	}
	if params["temperature"].(float64) != 1.5 {
		t.Fatalf("temperature = %v, want 1.5", params["temperature"])
	}
	if params["coupling"].(float64) != 2.0 {
		t.Fatalf("coupling = %v, want 2.0", params["coupling"])
	}
}

func TestServerResumeSweep(t *testing.T) {
	dir := t.TempDir()
	initRuntime(dir)

	seed := &Seed{Name: "block", Width: 40, Height: 40,
		Cells: [][2]int{{10, 10}, {11, 10}, {10, 11}, {11, 11}}}
	if err := seed.writeFile(filepath.Join(seedsDir, "block.json")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(resultsDir, "block.csv")
	nop := func(string, map[string]any) {}
	runSweep(context.Background(), seed, 3, 50, 2, out, false, false, nop, nil)

	f, _ := os.Open(out)
	rows, _ := csv.NewReader(f).ReadAll()
	f.Close()
	wf, _ := os.Create(out)
	w := csv.NewWriter(wf)
	w.UseCRLF = true
	w.WriteAll(rows[:6]) // header + 5 data rows
	w.Flush()
	wf.Close()

	srv := httptest.NewServer(newMux())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	c := dialWS(ctx, t, srv.URL)
	defer c.Close(websocket.StatusNormalClosure, "")

	readMsg(ctx, t, c) // full_state
	readMsg(ctx, t, c) // status

	send(ctx, t, c, map[string]any{"type": "resume_sweep", "name": "block.csv"})

	var skipped, total, rows2 float64
	gotPlan, gotDone := false, false
	for !gotDone {
		m := readMsg(ctx, t, c)
		switch m["type"] {
		case "sweep_plan":
			gotPlan = true
			skipped, _ = m["skipped"].(float64)
			total, _ = m["total"].(float64)
		case "sweep_done":
			gotDone = true
			rows2, _ = m["rows"].(float64)
		case "sweep_error":
			t.Fatalf("sweep_error: %v", m["message"])
		}
	}

	if !gotPlan || skipped != 5 || total != 9 {
		t.Fatalf("plan: skipped=%v total=%v (want 5/9)", skipped, total)
	}
	if rows2 != 9 {
		t.Fatalf("done rows = %v, want 9", rows2)
	}

	final := readConfigIndices(t, out)
	seen := map[int]bool{}
	for _, idx := range final {
		seen[idx] = true
	}
	if len(seen) != 9 {
		t.Fatalf("after WS resume have %d unique configs, want 9", len(seen))
	}
}

func TestResultsAPI(t *testing.T) {
	initRuntime(t.TempDir())
	srv := httptest.NewServer(newMux())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/results")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := body["files"].([]any); !ok {
		t.Fatalf("results response missing files array: %v", body)
	}

	r2, _ := http.Get(srv.URL + "/api/results/nope.txt")
	if r2 != nil {
		r2.Body.Close()
		if r2.StatusCode != 404 {
			t.Fatalf("non-csv status = %d, want 404", r2.StatusCode)
		}
	}
}
