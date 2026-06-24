"""Headless parameter-sweep runner for the Quantum Game of Life.

Takes a *seed* (a drawn board: classical alive cells, superposed cells, and/or
entangled pairs), then sweeps the quantum parameters across a grid of values,
runs each configuration for up to --max-gens generations, and writes one row of
final statistics per configuration to a streaming CSV.

Smart/adaptive mode (default) only varies the parameters that actually affect
the given seed:
    * tunneling_prob / tunneling_decay  -> whenever the seed has any cells
    * collapse_prob                     -> only if the seed has superposed cells
    * entanglement_strength             -> only if the seed has entangled pairs
    * quantum_strength is held at 1.0 (it only rescales tunneling/entanglement,
      so sweeping it on top of those is redundant).

Use --full to brute-force the entire 5-parameter grid regardless of redundancy.

Usage:
    python sweep.py --seed seeds/foo.json [--divisions 10] [--max-gens 10000]
                    [--workers N] [--out results/foo.csv] [--full] [--resume]
"""

import argparse
import csv
import itertools
import json
import os
import sys
import time
from datetime import datetime
from multiprocessing import Pool
from pathlib import Path

BASE_DIR = Path(__file__).parent
sys.path.insert(0, str(BASE_DIR))

from engine import GameEngine
from rules.conway import ConwayRules

# ---------------------------------------------------------------------------
# Sweep configuration
# ---------------------------------------------------------------------------

# (min, max) inclusive ranges for each sweepable parameter.
DEFAULT_RANGES = {
    "tunneling_prob": (0.0, 0.3),
    "tunneling_decay": (0.2, 5.0),
    "collapse_prob": (0.0, 1.0),
    "entanglement_strength": (0.0, 1.0),
    "quantum_strength": (0.0, 1.0),  # only swept in --full mode
}

# Neutral defaults applied to every config; swept axes override these.
BASE_PARAMS = {
    "tunneling_prob": 0.0,
    "tunneling_decay": 1.5,
    "collapse_prob": 0.05,
    "entanglement_strength": 1.0,
    "quantum_strength": 1.0,
}

STEADY_THRESH = 5  # consecutive unchanged gens => fixed point (deterministic only)

# CSV column order.
FIELDNAMES = [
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
]


def linspace(a: float, b: float, n: int) -> list[float]:
    if n <= 1:
        return [round(a, 6)]
    return [round(a + (b - a) * i / (n - 1), 6) for i in range(n)]


# ---------------------------------------------------------------------------
# Seed + axis logic
# ---------------------------------------------------------------------------

def load_seed(path: str) -> dict:
    with open(path) as f:
        seed = json.load(f)
    seed.setdefault("name", Path(path).stem)
    seed.setdefault("cells", [])
    seed.setdefault("superposed", [])
    seed.setdefault("entangled", [])
    return seed


def detect_axes(seed: dict, divisions: int, full: bool) -> tuple[dict, list[str]]:
    """Return (axes, notes). axes maps param name -> list of values to sweep."""
    notes: list[str] = []
    axes: dict[str, list[float]] = {}

    if full:
        for name, (lo, hi) in DEFAULT_RANGES.items():
            axes[name] = linspace(lo, hi, divisions)
        notes.append(f"full grid: all {len(axes)} params x {divisions} divisions")
        return axes, notes

    has_cells = bool(seed["cells"]) or bool(seed["superposed"])
    has_sup = bool(seed["superposed"])
    has_ent = bool(seed["entangled"])

    if has_cells:
        axes["tunneling_prob"] = linspace(*DEFAULT_RANGES["tunneling_prob"], divisions)
        axes["tunneling_decay"] = linspace(*DEFAULT_RANGES["tunneling_decay"], divisions)
    else:
        notes.append("seed is empty: nothing to sweep")

    if has_sup:
        axes["collapse_prob"] = linspace(*DEFAULT_RANGES["collapse_prob"], divisions)
    else:
        notes.append("collapse_prob held fixed (no superposed cells in seed)")

    if has_ent:
        axes["entanglement_strength"] = linspace(*DEFAULT_RANGES["entanglement_strength"], divisions)
    else:
        notes.append("entanglement_strength held fixed (no entangled pairs in seed)")

    notes.append("quantum_strength held at 1.0 (redundant with tunneling/entanglement)")
    return axes, notes


def build_configs(axes: dict) -> list[dict]:
    """Cartesian product of all axes. Each config carries its param values, the
    grid indices of swept axes, and a stable config_index for resume."""
    names = list(axes.keys())
    value_lists = list(axes.values())
    index_ranges = [range(len(v)) for v in value_lists]

    configs: list[dict] = []
    for i, idx_combo in enumerate(itertools.product(*index_ranges)):
        cfg = dict(BASE_PARAMS)
        cfg["config_index"] = i
        for name in DEFAULT_RANGES:
            cfg[f"idx_{name}"] = ""
        for name, j in zip(names, idx_combo):
            cfg[name] = axes[name][j]
            cfg[f"idx_{name}"] = j
        configs.append(cfg)
    return configs


def apply_seed(engine: GameEngine, seed: dict) -> None:
    for cell in seed["cells"]:
        engine.set_cell(cell[0], cell[1], True)
    for sp in seed["superposed"]:
        engine.set_superposition(sp[0], sp[1], sp[2])
    for ent in seed["entangled"]:
        engine.add_entanglement(ent[0], ent[1], ent[2], ent[3],
                                ent[4] if len(ent) > 4 else "correlated")


# ---------------------------------------------------------------------------
# Worker
# ---------------------------------------------------------------------------

_SEED: dict = {}
_MAX_GENS: int = 0
_STEADY: int = STEADY_THRESH


def _init_worker(seed: dict, max_gens: int, steady: int) -> None:
    global _SEED, _MAX_GENS, _STEADY
    _SEED = seed
    _MAX_GENS = max_gens
    _STEADY = steady


def run_config(cfg: dict) -> dict:
    seed = _SEED
    engine = GameEngine(seed["width"], seed["height"], ConwayRules())
    apply_seed(engine, seed)

    engine.tunneling_prob = cfg["tunneling_prob"]
    engine.tunneling_decay = cfg["tunneling_decay"]
    engine.collapse_prob = cfg["collapse_prob"]
    engine.entanglement_strength = cfg["entanglement_strength"]
    engine.quantum_strength = cfg["quantum_strength"]
    engine.stats_light = True

    # A config is deterministic (so fixed-point / cycle detection is valid) only
    # when no stochastic source is active: no tunneling, no superposition to
    # collapse or evolve probabilistically, and no entanglement firing.
    eff_tunnel = cfg["tunneling_prob"] * cfg["quantum_strength"]
    eff_ent = cfg["entanglement_strength"] * cfg["quantum_strength"]
    deterministic = (
        eff_tunnel == 0.0
        and not seed["superposed"]
        and (not seed["entangled"] or eff_ent == 0.0)
    )

    sum_pop = 0
    termination = "max_gens"
    gens_to_extinct = ""
    gens_to_stable = ""

    for g in range(1, _MAX_GENS + 1):
        res = engine.step()
        s = res["stats"]
        sum_pop += s["population"]

        if s["population"] == 0 and s["superposed"] == 0:
            termination = "extinct"
            gens_to_extinct = g
            break

        if deterministic and (s["period"] > 0 or s["steady_generations"] >= _STEADY):
            termination = "cycle" if s["period"] > 1 else "fixed_point"
            gens_to_stable = g
            break

    final = engine.stats.finalize(engine.grid)
    gens_run = engine.generation
    mean_pop = round(sum_pop / gens_run, 3) if gens_run else 0.0

    return {
        "seed_name": seed["name"],
        "config_index": cfg["config_index"],
        "p_tunneling_prob": cfg["tunneling_prob"],
        "p_tunneling_decay": cfg["tunneling_decay"],
        "p_collapse_prob": cfg["collapse_prob"],
        "p_entanglement_strength": cfg["entanglement_strength"],
        "p_quantum_strength": cfg["quantum_strength"],
        "idx_tunneling_prob": cfg["idx_tunneling_prob"],
        "idx_tunneling_decay": cfg["idx_tunneling_decay"],
        "idx_collapse_prob": cfg["idx_collapse_prob"],
        "idx_entanglement_strength": cfg["idx_entanglement_strength"],
        "idx_quantum_strength": cfg["idx_quantum_strength"],
        "generations_run": gens_run,
        "termination": termination,
        "detected_period": final.get("period", 0),
        "gens_to_extinct": gens_to_extinct,
        "gens_to_stable": gens_to_stable,
        "population": final["population"],
        "density": final["density"],
        "expected_population": final["expected_population"],
        "mean_population": mean_pop,
        "superposed": final["superposed"],
        "mean_amplitude": final["mean_amplitude"],
        "amplitude_entropy_bits": final["amplitude_entropy_bits"],
        "entangled_pairs": final["entangled_pairs"],
        "components": final["components"],
        "largest_component": final["largest_component"],
        "center_x": final["center_x"],
        "center_y": final["center_y"],
        "spread": final["spread"],
        "phase": final["phase"],
        "steady_generations": final["steady_generations"],
        "peak_population": final["peak_population"],
        "peak_expected_population": final["peak_expected_population"],
        "peak_superposed": final["peak_superposed"],
        "total_births": final["total_births"],
        "total_deaths": final["total_deaths"],
        "total_collapses": final["total_collapses"],
        "total_tunnel_in": final["total_tunnel_in"],
        "total_tunnel_out": final["total_tunnel_out"],
        "total_entanglement_fires": final["total_entanglement_fires"],
    }


# ---------------------------------------------------------------------------
# Progress reporting (JSON lines on stdout for the server; text on stderr)
# ---------------------------------------------------------------------------

def emit(obj: dict) -> None:
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


def human_progress(done: int, total: int, elapsed: float, eta: float) -> None:
    # Only render the \r progress bar when attached to a real terminal.
    # When launched by the server (stderr merged into the stdout pipe),
    # the \r writes would corrupt the JSON line stream the server reads.
    if not sys.stderr.isatty():
        return
    width = 28
    frac = done / total if total else 1.0
    filled = int(frac * width)
    bar = "#" * filled + "-" * (width - filled)
    sys.stderr.write(
        f"\r[{bar}] {done}/{total} ({frac*100:5.1f}%)  "
        f"elapsed {elapsed:6.0f}s  eta {eta:6.0f}s "
    )
    sys.stderr.flush()


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def load_done_indices(out_path: Path) -> set[int]:
    done: set[int] = set()
    if not out_path.exists():
        return done
    try:
        with open(out_path, newline="") as f:
            for row in csv.DictReader(f):
                try:
                    done.add(int(row["config_index"]))
                except (KeyError, ValueError):
                    pass
    except Exception:
        pass
    return done


def main() -> None:
    parser = argparse.ArgumentParser(description="Quantum Game of Life parameter sweep")
    parser.add_argument("--seed", required=True, help="path to seed JSON")
    parser.add_argument("--out", default=None, help="output CSV path")
    parser.add_argument("--divisions", type=int, default=10, help="values per parameter axis")
    parser.add_argument("--max-gens", type=int, default=10000, help="generation cap per config")
    parser.add_argument("--workers", type=int, default=max(1, (os.cpu_count() or 2) - 2))
    parser.add_argument("--steady-thresh", type=int, default=STEADY_THRESH)
    parser.add_argument("--full", action="store_true", help="brute-force full 5-param grid")
    parser.add_argument("--resume", action="store_true", help="skip configs already in --out")
    args = parser.parse_args()

    seed = load_seed(args.seed)
    if "width" not in seed or "height" not in seed:
        emit({"type": "error", "message": "seed missing width/height"})
        sys.exit(1)

    axes, notes = detect_axes(seed, args.divisions, args.full)
    configs = build_configs(axes)
    total_all = len(configs)

    results_dir = BASE_DIR / "results"
    results_dir.mkdir(exist_ok=True)
    if args.out:
        out_path = Path(args.out)
        out_path.parent.mkdir(parents=True, exist_ok=True)
    else:
        ts = datetime.now().strftime("%Y%m%d_%H%M%S")
        out_path = results_dir / f"{seed['name']}_{ts}.csv"

    done = load_done_indices(out_path) if args.resume else set()
    pending = [c for c in configs if c["config_index"] not in done]

    emit({
        "type": "plan",
        "seed": seed["name"],
        "axes": {k: len(v) for k, v in axes.items()},
        "notes": notes,
        "total": total_all,
        "pending": len(pending),
        "skipped": len(done),
        "max_gens": args.max_gens,
        "workers": args.workers,
        "out": str(out_path),
    })
    sys.stderr.write(
        f"Sweep '{seed['name']}': {total_all} configs "
        f"({len(pending)} to run, {len(done)} done), "
        f"<= {args.max_gens} gens, {args.workers} workers\n"
        + "\n".join(f"  - {n}" for n in notes) + "\n"
        f"Output: {out_path}\n"
    )

    if not pending:
        emit({"type": "done", "total": total_all, "rows": len(done),
              "out": str(out_path), "elapsed": 0.0})
        return

    write_header = not (args.resume and out_path.exists())
    mode = "a" if (args.resume and out_path.exists()) else "w"

    start = time.time()
    last_emit = 0.0
    done_count = 0

    with open(out_path, mode, newline="") as f:
        writer = csv.DictWriter(f, fieldnames=FIELDNAMES, extrasaction="ignore")
        if write_header:
            writer.writeheader()
            f.flush()

        with Pool(
            processes=args.workers,
            initializer=_init_worker,
            initargs=(seed, args.max_gens, args.steady_thresh),
        ) as pool:
            for row in pool.imap_unordered(run_config, pending, chunksize=1):
                writer.writerow(row)
                done_count += 1
                now = time.time()
                if now - last_emit >= 0.4 or done_count == len(pending):
                    f.flush()
                    elapsed = now - start
                    rate = done_count / elapsed if elapsed > 0 else 0.0
                    eta = (len(pending) - done_count) / rate if rate > 0 else 0.0
                    emit({
                        "type": "progress",
                        "done": done_count,
                        "total": len(pending),
                        "elapsed": round(elapsed, 1),
                        "eta": round(eta, 1),
                        "rate": round(rate, 2),
                    })
                    human_progress(done_count, len(pending), elapsed, eta)
                    last_emit = now

    sys.stderr.write("\n")
    elapsed = time.time() - start
    emit({
        "type": "done",
        "total": total_all,
        "rows": done_count + len(done),
        "out": str(out_path),
        "elapsed": round(elapsed, 1),
    })


if __name__ == "__main__":
    main()
