package main

import (
	"encoding/json"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
)

// roundN rounds x to n decimal places using round-half-to-even (banker's
// rounding), matching Python's built-in round() semantics. This keeps CSV
// values byte-compatible with the original Python sweep output.
func roundN(x float64, n int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	p := math.Pow(10, float64(n))
	return math.RoundToEven(x*p) / p
}

func roundSlice(xs []float64, n int) []float64 {
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = roundN(x, n)
	}
	return out
}

// pyFloat formats a float the way Python's repr/str does for the value ranges
// used here: shortest round-tripping decimal, but always with a decimal point
// (so 1.0 prints "1.0", not "1"). All sweep values stay below ~1e5, well within
// the fixed-notation range, so no exponent handling is required.
func pyFloat(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// ring is a fixed-capacity circular buffer with O(1) push, used for the stats
// history/hash buffers (replacing Python's collections.deque(maxlen=...)).
type ring[T any] struct {
	buf  []T
	head int // index of the oldest element
	size int
	cp   int
}

func newRing[T any](capacity int) *ring[T] {
	return &ring[T]{buf: make([]T, capacity), cp: capacity}
}

func (r *ring[T]) push(v T) {
	if r.size < r.cp {
		r.buf[(r.head+r.size)%r.cp] = v
		r.size++
		return
	}
	r.buf[r.head] = v
	r.head = (r.head + 1) % r.cp
}

// at returns the element at logical index i, where 0 is the oldest.
func (r *ring[T]) at(i int) T { return r.buf[(r.head+i)%r.cp] }

// slice materializes the buffer oldest->newest.
func (r *ring[T]) slice() []T {
	out := make([]T, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.buf[(r.head+i)%r.cp]
	}
	return out
}

// lastN materializes the newest n elements (oldest->newest within that window).
func (r *ring[T]) lastN(n int) []T {
	if n > r.size {
		n = r.size
	}
	out := make([]T, n)
	start := r.size - n
	for i := 0; i < n; i++ {
		out[i] = r.buf[(r.head+start+i)%r.cp]
	}
	return out
}

func (r *ring[T]) clear() {
	r.head = 0
	r.size = 0
}

// ---------------------------------------------------------------------------
// JSON value coercion (decoded JSON numbers arrive as float64)
// ---------------------------------------------------------------------------

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	}
	return false
}

// ---------------------------------------------------------------------------
// Misc helpers
// ---------------------------------------------------------------------------

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// isTerminal reports whether f is attached to a character device (a TTY),
// used to decide whether to render the live progress bar.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// sanitize keeps only alphanumerics, '-' and '_' (matches the Python server).
func sanitize(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func jsonMust(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("json marshal error: %v", err)
		return []byte("{}")
	}
	return data
}
