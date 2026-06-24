# Quantum Game of Life — Go backend

A drop-in rewrite of the Python backend (`engine.py`, `stats.py`, `sweep.py`,
`server.py`) in Go. The WebSocket protocol, seed JSON format, and sweep CSV
format are unchanged, so the existing `static/` frontend works without edits and
old seeds/results stay compatible.

## Why

The simulation hot loops (the classical Conway step and especially the quantum
tunneling pass) were the bottleneck. Go compiles them to native code and uses
real OS threads for the sweep worker pool (no GIL), so a parameter sweep runs
~**9–10× faster** than the NumPy version on tunneling-heavy seeds, and more on
purely classical ones.

## Run the server

From the **project root** (the directory containing `static/`, `seeds/`,
`results/`):

```sh
go run ./go                 # serves http://localhost:8765
go run ./go -port 9000      # custom port
go run ./go -dir .          # explicit base dir (default ".")
```

Or build a binary once and run it:

```sh
cd go && go build -o qgol.exe .
cd .. && ./go/qgol.exe          # from the project root
```

Then open http://localhost:8765 — identical UI to the Python server.

## Resume a sweep

Every sweep writes a tiny `<name>.meta.json` sidecar next to its CSV recording
the seed, divisions, generation cap, and mode. In the **Experiment ·
Parameter Sweep** panel, pick a CSV from the *resume from results CSV* dropdown
and click **Resume** — the server runs only the configs missing from that file
and appends them (the plan line shows how many were "already done"). Older CSVs
written before this feature have no sidecar; they're resumed by inferring the
parameters from the rows already present, using the original seed in `seeds/`
(which must still exist).

## Run a sweep from the command line

```sh
./go/qgol.exe sweep --seed seeds/<name>.json --divisions 10 --max-gens 10000
# flags: --workers N  --out path.csv  --full  --resume
```

Progress renders as a live bar on stderr; rows stream to the CSV as workers
finish.

## Tests

```sh
cd go && go test ./...
```

Covers the classical rules (block/blinker/glider, toroidal wrap), the quantum
passes (superposition, collapse, tunneling, entanglement), the stats
(components, centre/spread, period detection), CSV float formatting, config
indexing, seed round-trips, a full sweep, and the live WebSocket handshake +
step round-trip.

## Determinism note

Deterministic configs (no tunneling, no superposition, no entanglement) produce
results **identical** to the Python version. Stochastic configs are
statistically equivalent but not bit-identical, because Go's PCG and Python's
Mersenne Twister are different random streams — the same as re-running a Python
sweep with a fresh seed.

## File map

| Go file       | Replaces        | Contents                                           |
|---------------|-----------------|----------------------------------------------------|
| `engine.go`   | `engine.py`     | grid, classical step, quantum passes, mutators     |
| `stats.go`    | `stats.py`      | population/quantum/spatial/phase stats             |
| `sweep.go`    | `sweep.py`      | axes, configs, per-config run, worker pool, CSV    |
| `main.go`     | `server.py`     | HTTP + WebSocket, engine actor loop, results API   |
| `util.go`     | —               | rounding, float formatting, ring buffer, helpers   |

The classical Conway rule (B3/S23, toroidal) is inlined in `engine.go`
(`classicalStep`); the original `rules/` abstraction was a single concrete rule,
so it didn't need its own file.
