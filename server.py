import asyncio
import json
import subprocess
import sys
import threading
from datetime import datetime
from pathlib import Path
from time import monotonic, time

from fastapi import FastAPI, HTTPException, WebSocket, WebSocketDisconnect
from fastapi.responses import FileResponse
from fastapi.staticfiles import StaticFiles

BASE_DIR = Path(__file__).parent
sys.path.insert(0, str(BASE_DIR))

from engine import GameEngine
from rules.conway import ConwayRules

GRID_WIDTH = 120
GRID_HEIGHT = 80
PORT = 8765

SEEDS_DIR = BASE_DIR / "seeds"
RESULTS_DIR = BASE_DIR / "results"
SWEEP_PY = BASE_DIR / "sweep.py"
SEEDS_DIR.mkdir(exist_ok=True)
RESULTS_DIR.mkdir(exist_ok=True)

app = FastAPI()
engine = GameEngine(GRID_WIDTH, GRID_HEIGHT, ConwayRules())
connections: set[WebSocket] = set()

# Active parameter sweep (only one at a time)
sweep_state: dict = {"proc": None, "running": False, "out": None}


async def broadcast(message: dict) -> None:
    data = json.dumps(message)
    dead: set[WebSocket] = set()
    for ws in connections:
        try:
            await ws.send_text(data)
        except Exception:
            dead.add(ws)
    connections.difference_update(dead)


# ---------------------------------------------------------------------------
# Parameter-sweep plumbing
# ---------------------------------------------------------------------------

def write_seed(name: str) -> dict:
    """Snapshot the current board to seeds/<name>.json."""
    state = engine.full_state()
    seed = {
        "name": name,
        "width": GRID_WIDTH,
        "height": GRID_HEIGHT,
        "cells": state["cells"],
        "superposed": state["superposed"],
        "entangled": state["entangled"],
    }
    with open(SEEDS_DIR / f"{name}.json", "w") as f:
        json.dump(seed, f)
    return seed


def _stream_sweep(proc: subprocess.Popen, loop, out_path: str) -> None:
    """Read JSON progress lines from the sweep subprocess (in a worker thread)
    and rebroadcast them to all websocket clients."""
    saw_done = False
    for raw in proc.stdout:
        line = raw.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except Exception:
            continue
        mtype = msg.pop("type", "progress")
        if mtype == "done":
            saw_done = True
        asyncio.run_coroutine_threadsafe(
            broadcast({"type": f"sweep_{mtype}", **msg}), loop
        )
    proc.wait()
    sweep_state["running"] = False
    sweep_state["proc"] = None
    if not saw_done:
        asyncio.run_coroutine_threadsafe(
            broadcast({
                "type": "sweep_done",
                "out": out_path,
                "returncode": proc.returncode,
                "error": proc.returncode != 0,
            }),
            loop,
        )


def launch_sweep(seed_name: str, divisions: int, max_gens: int, loop) -> str:
    # seed_name already carries a unique timestamp from run_sweep.
    out_path = RESULTS_DIR / f"{seed_name}.csv"
    cmd = [
        sys.executable, "-u", str(SWEEP_PY),
        "--seed", str(SEEDS_DIR / f"{seed_name}.json"),
        "--out", str(out_path),
        "--divisions", str(divisions),
        "--max-gens", str(max_gens),
    ]
    proc = subprocess.Popen(
        cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        text=True, cwd=str(BASE_DIR),
    )
    sweep_state.update({"proc": proc, "running": True, "out": str(out_path)})
    threading.Thread(
        target=_stream_sweep, args=(proc, loop, str(out_path)), daemon=True
    ).start()
    return str(out_path)


def status_message() -> dict:
    return {
        "type": "status",
        "running": engine.running,
        "speed": engine.speed,
        "gen": engine.generation,
        "width": GRID_WIDTH,
        "height": GRID_HEIGHT,
        "quantum": {
            "quantum_strength": engine.quantum_strength,
            "collapse_prob": engine.collapse_prob,
            "tunneling_prob": engine.tunneling_prob,
            "tunneling_decay": engine.tunneling_decay,
            "entanglement_strength": engine.entanglement_strength,
        },
    }


@app.on_event("startup")
async def startup() -> None:
    asyncio.create_task(game_loop())


async def game_loop() -> None:
    while True:
        if engine.running:
            t0 = monotonic()
            result = engine.step()
            await broadcast({
                "type": "changes",
                "cells": result["changes"],
                "q_changes": result["q_changes"],
                "gen": engine.generation,
                "stats": result["stats"],
            })
            elapsed = monotonic() - t0
            delay = max(0.0, 1.0 / engine.speed - elapsed)
            await asyncio.sleep(delay)
        else:
            await asyncio.sleep(0.02)


@app.websocket("/ws")
async def websocket_endpoint(ws: WebSocket) -> None:
    await ws.accept()
    connections.add(ws)
    state = engine.full_state()
    await ws.send_text(json.dumps({
        "type": "full_state",
        "cells": state["cells"],
        "superposed": state["superposed"],
        "entangled": state["entangled"],
        "gen": engine.generation,
    }))
    await ws.send_text(json.dumps(status_message()))
    if engine.stats.snapshot:
        await ws.send_text(json.dumps({"type": "stats", "stats": engine.stats.snapshot}))
    try:
        while True:
            raw = await ws.receive_text()
            msg = json.loads(raw)
            try:
                await handle_message(msg)
            except Exception as exc:
                print(f"[handle_message error] type={msg.get('type')!r}: {exc}", flush=True)
    except WebSocketDisconnect:
        connections.discard(ws)


async def handle_message(msg: dict) -> None:
    t = msg.get("type")

    if t == "draw":
        for x, y, alive in msg["cells"]:
            engine.set_cell(x, y, alive)

    elif t == "set_superposition":
        for x, y, amp in msg["cells"]:
            engine.set_superposition(x, y, amp)

    elif t == "entangle":
        engine.add_entanglement(
            msg["x1"], msg["y1"], msg["x2"], msg["y2"],
            msg.get("mode", "correlated"),
        )

    elif t == "disentangle":
        engine.remove_entanglement(msg["x"], msg["y"])

    elif t == "set_quantum_params":
        params = msg.get("params", {})
        if "quantum_strength" in params:
            engine.quantum_strength = float(params["quantum_strength"])
        if "collapse_prob" in params:
            engine.collapse_prob = float(params["collapse_prob"])
        if "tunneling_prob" in params:
            engine.tunneling_prob = float(params["tunneling_prob"])
        if "tunneling_decay" in params:
            engine.tunneling_decay = float(params["tunneling_decay"])
        if "entanglement_strength" in params:
            engine.entanglement_strength = float(params["entanglement_strength"])
        await broadcast(status_message())

    elif t == "set_speed":
        value = float(msg["value"])
        if value > 0:
            engine.speed = value
        await broadcast(status_message())

    elif t == "play":
        engine.running = True
        await broadcast(status_message())

    elif t == "pause":
        engine.running = False
        await broadcast(status_message())

    elif t == "step":
        was_running = engine.running
        engine.running = False
        result = engine.step()
        await broadcast({
            "type": "changes",
            "cells": result["changes"],
            "q_changes": result["q_changes"],
            "gen": engine.generation,
            "stats": result["stats"],
        })
        engine.running = was_running
        await broadcast(status_message())

    elif t == "clear":
        engine.running = False
        engine.clear()
        await broadcast({
            "type": "full_state",
            "cells": [],
            "superposed": [],
            "entangled": [],
            "gen": 0,
        })
        await broadcast({"type": "stats", "stats": engine.stats.snapshot})
        await broadcast(status_message())

    elif t == "save_seed":
        name = (msg.get("name") or "").strip() or f"seed_{int(time())}"
        name = "".join(c for c in name if c.isalnum() or c in "-_") or f"seed_{int(time())}"
        seed = write_seed(name)
        await broadcast({
            "type": "seed_saved",
            "name": name,
            "cells": len(seed["cells"]),
            "superposed": len(seed["superposed"]),
            "entangled": len(seed["entangled"]),
        })

    elif t == "run_sweep":
        if sweep_state["running"]:
            await broadcast({"type": "sweep_error", "message": "a sweep is already running"})
        else:
            divisions = int(msg.get("divisions", 10))
            max_gens = int(msg.get("max_gens", 10000))
            ts = datetime.now().strftime("%Y%m%d_%H%M%S")
            seed_name = f"sweep_{ts}"
            write_seed(seed_name)               # snapshot the current board
            engine.running = False              # free the CPU for the workers
            await broadcast(status_message())
            out_path = launch_sweep(seed_name, divisions, max_gens, asyncio.get_running_loop())
            await broadcast({
                "type": "sweep_started",
                "seed": seed_name,
                "divisions": divisions,
                "max_gens": max_gens,
                "out": out_path,
            })

    elif t == "cancel_sweep":
        proc = sweep_state.get("proc")
        if proc and sweep_state["running"]:
            proc.terminate()
            await broadcast({"type": "sweep_error", "message": "sweep cancelled"})

    elif t == "load_seed":
        raw = (msg.get("name") or "").strip()
        safe = "".join(c for c in raw if c.isalnum() or c in "-_")
        seed_path = SEEDS_DIR / f"{safe}.json"
        print(f"[load_seed] name={safe!r}  exists={seed_path.exists()}", flush=True)
        if not safe or not seed_path.exists():
            await broadcast({"type": "seed_load_error",
                              "message": f"seed file not found: {safe or '(empty name)'}"})
            return
        with open(seed_path) as f:
            seed_data = json.load(f)
        engine.running = False
        engine.clear()
        for cell in seed_data.get("cells", []):
            engine.set_cell(cell[0], cell[1], True)
        for sp in seed_data.get("superposed", []):
            engine.set_superposition(sp[0], sp[1], sp[2])
        for ent in seed_data.get("entangled", []):
            mode = ent[4] if len(ent) > 4 else "correlated"
            engine.add_entanglement(ent[0], ent[1], ent[2], ent[3], mode)
        params = msg.get("params", {})
        for key in ("quantum_strength", "collapse_prob", "tunneling_prob",
                    "tunneling_decay", "entanglement_strength"):
            if key in params:
                setattr(engine, key, float(params[key]))
        state = engine.full_state()
        await broadcast({
            "type": "full_state",
            "cells": state["cells"],
            "superposed": state["superposed"],
            "entangled": state["entangled"],
            "gen": engine.generation,
        })
        await broadcast(status_message())


# ---------------------------------------------------------------------------
# Results API (sweep CSVs)
# ---------------------------------------------------------------------------

@app.get("/api/results")
async def list_results() -> dict:
    files = []
    for p in sorted(RESULTS_DIR.glob("*.csv"), key=lambda p: p.stat().st_mtime, reverse=True):
        st = p.stat()
        files.append({"name": p.name, "size": st.st_size, "modified": st.st_mtime})
    return {"files": files}


@app.get("/api/results/{name}")
async def get_result(name: str) -> FileResponse:
    safe = Path(name).name  # strip any path components
    path = RESULTS_DIR / safe
    if path.suffix != ".csv" or not path.exists():
        raise HTTPException(status_code=404, detail="result not found")
    return FileResponse(path, media_type="text/csv")


# Serve static files
static_dir = Path(__file__).parent / "static"
app.mount("/static", StaticFiles(directory=static_dir), name="static")


@app.get("/")
async def index() -> FileResponse:
    return FileResponse(static_dir / "index.html")


if __name__ == "__main__":
    import uvicorn
    uvicorn.run("server:app", host="0.0.0.0", port=PORT, reload=True)
