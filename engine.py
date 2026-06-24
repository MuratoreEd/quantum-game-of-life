import math
import random

import numpy as np

from rules import RuleSet
from stats import StatsTracker


class GameEngine:
    def __init__(self, width: int, height: int, ruleset: RuleSet) -> None:
        self.width = width
        self.height = height
        self.ruleset = ruleset
        self.grid: np.ndarray = np.zeros((height, width), dtype=bool)
        self.running = False
        self.speed: float = 10.0
        self.generation = 0

        # Quantum overlay
        self.q_cells: dict[tuple[int, int], float] = {}        # (x,y) -> amplitude [0,1]
        self.entangled: dict[tuple[int, int], tuple[tuple[int, int], str]] = {}  # (x,y) -> ((px,py), mode)

        # Fine-tuning parameters
        self.quantum_strength: float = 1.0       # master multiplier
        self.collapse_prob: float = 0.05          # per-step P(superposed cell collapses)
        self.tunneling_prob: float = 0.0          # base P(dead cell tunnels in per step)
        self.tunneling_decay: float = 1.5         # exponential distance decay for tunneling
        self.entanglement_strength: float = 1.0  # P(entanglement fires when one cell changes)

        # Statistics tracker
        self.stats = StatsTracker(width, height)
        self.stats_light = False  # batch sweeps skip per-step spatial stats

    # -------------------------------------------------------------------------
    # Quantum math helpers
    # -------------------------------------------------------------------------

    def _poisson_binomial(self, probs: list[float]) -> list[float]:
        """Exact P(count=k) for k=0..n, each element independently alive with probs[i]."""
        dp = [1.0] + [0.0] * len(probs)
        for p in probs:
            for k in range(len(dp) - 1, 0, -1):
                dp[k] = dp[k] * (1.0 - p) + dp[k - 1] * p
            dp[0] *= 1.0 - p
        return dp

    def _neighbor_probs(self, x: int, y: int) -> list[float]:
        """Alive probability for each of the 8 Moore neighbours (uses amplitudes for superposed cells)."""
        probs = []
        for dy in (-1, 0, 1):
            for dx in (-1, 0, 1):
                if dx == 0 and dy == 0:
                    continue
                nx, ny = (x + dx) % self.width, (y + dy) % self.height
                amp = self.q_cells.get((nx, ny))
                probs.append(amp if amp is not None else (1.0 if self.grid[ny, nx] else 0.0))
        return probs

    # -------------------------------------------------------------------------
    # Vectorized classical step
    # -------------------------------------------------------------------------

    def _classical_step_np(self) -> np.ndarray:
        """Full B3/S23 Conway step, vectorized with toroidal wrapping.
        Returns a new bool array; does not modify self.grid."""
        g = self.grid.view(np.uint8)       # bool reinterpreted as 0/1, no copy
        p = np.pad(g, 1, mode='wrap')      # (H+2, W+2) with toroidal border
        n = (p[:-2, :-2] + p[:-2, 1:-1] + p[:-2, 2:]
           + p[1:-1, :-2]                  + p[1:-1, 2:]
           + p[2:,   :-2] + p[2:,   1:-1]  + p[2:,   2:])
        return (n == 3) | (self.grid & (n == 2))

    # -------------------------------------------------------------------------
    # Main step
    # -------------------------------------------------------------------------

    def step(self) -> dict:
        """Advance one generation. Returns {changes, q_changes, stats}."""
        new_q: dict[tuple[int, int], float] = {}
        q_changes: list = []
        births = deaths = 0

        # Quantum-influenced region: superposed cells and all their Moore neighbours.
        quantum_influenced: set[tuple[int, int]] = set()
        for qx, qy in self.q_cells:
            for dy in (-1, 0, 1):
                for dx in (-1, 0, 1):
                    quantum_influenced.add(((qx + dx) % self.width, (qy + dy) % self.height))

        # 1. Vectorized classical step for the whole grid.
        new_grid = self._classical_step_np()

        # 2. Override quantum-influenced cells with the probabilistic Python path.
        for x, y in quantum_influenced:
            pos = (x, y)
            current = bool(self.grid[y, x])
            if pos in self.q_cells:
                # Superposed cell: evolve amplitude, freeze classical grid state.
                probs = self._neighbor_probs(x, y)
                dist = self._poisson_binomial(probs)
                p = self.q_cells[pos]
                p_next = max(1e-6, min(1.0 - 1e-6,
                    p * (dist[2] + dist[3]) + (1.0 - p) * dist[3]))
                new_q[pos] = p_next
                new_grid[y, x] = current  # frozen until collapse
                q_changes.append((x, y, p_next))
            else:
                # Classical cell adjacent to superposed: probabilistic step.
                probs = self._neighbor_probs(x, y)
                dist = self._poisson_binomial(probs)
                p_alive = (dist[2] + dist[3]) if current else dist[3]
                new_grid[y, x] = random.random() < p_alive

        # 3. Collect all cell changes from the diff.
        #    Superposed cells are frozen above (new == old) so they never appear here.
        diff_ys, diff_xs = np.where(new_grid != self.grid)
        changes: list[tuple[int, int, bool]] = []
        for y_i, x_i in zip(diff_ys.tolist(), diff_xs.tolist()):
            new_state = bool(new_grid[y_i, x_i])
            changes.append((int(x_i), int(y_i), new_state))
            if new_state:
                births += 1
            else:
                deaths += 1

        self.grid = new_grid
        self.q_cells = new_q

        tunnel_in = tunnel_out = 0
        if self.tunneling_prob > 0.0:
            tun_changes, tunnel_in, tunnel_out = self._tunneling_pass()
            changes.extend(tun_changes)
            births += tunnel_in
            deaths += tunnel_out

        entanglement_fires = 0
        if self.entangled:
            ent_changes, entanglement_fires = self._entanglement_pass(changes)
            for (_x, _y, ns) in ent_changes:
                if ns:
                    births += 1
                else:
                    deaths += 1
            changes.extend(ent_changes)

        collapses = 0
        if self.q_cells:
            c, q, collapses, c_births, c_deaths = self._collapse_pass()
            births += c_births
            deaths += c_deaths
            changes.extend(c)
            q_changes.extend(q)

        self.generation += 1

        stats = self.stats.record(
            self.grid, self.q_cells, self.entangled, self.generation,
            births=births, deaths=deaths, collapses=collapses,
            tunnel_in=tunnel_in, tunnel_out=tunnel_out,
            entanglement_fires=entanglement_fires,
            light=self.stats_light,
        )
        return {"changes": changes, "q_changes": q_changes, "stats": stats}

    # -------------------------------------------------------------------------
    # Quantum passes
    # -------------------------------------------------------------------------

    def _tunneling_pass(self) -> tuple[list[tuple[int, int, bool]], int, int]:
        """Spontaneous alive↔dead flips near living regions (quantum tunneling).
        Returns (changes, tunnel_in_count, tunnel_out_count)."""
        eff = self.tunneling_prob * self.quantum_strength
        if eff <= 0.0:
            return [], 0, 0

        max_r = max(1, math.ceil(4.0 / max(self.tunneling_decay, 0.1)))
        changes: list[tuple[int, int, bool]] = []
        tunnel_in = 0

        W, H, q = self.width, self.height, self.q_cells
        grid = self.grid

        alive_count = int(grid.sum())
        if alive_count == 0:
            return [], 0, 0
        dead_count = W * H - alive_count

        # Sorted offsets for adaptive push/pull heuristic (ascending distance).
        offsets = sorted(
            ((dx, dy, dx * dx + dy * dy)
             for dy in range(-max_r, max_r + 1)
             for dx in range(-max_r, max_r + 1)
             if dx or dy),
            key=lambda o: o[2],
        )
        min_d2: dict[tuple[int, int], int] = {}

        full_scan = len(offsets)
        avg_pull_scan = min(full_scan, (W * H) / (alive_count + 1))
        if alive_count * full_scan <= dead_count * avg_pull_scan:
            # Push: broadcast influence outward from each alive cell.
            for y in range(H):
                for x in range(W):
                    if not grid[y, x] or (q and (x, y) in q):
                        continue
                    for dx, dy, d2 in offsets:
                        nx, ny = (x + dx) % W, (y + dy) % H
                        if grid[ny, nx] or (q and (nx, ny) in q):
                            continue
                        prev = min_d2.get((nx, ny))
                        if prev is None or d2 < prev:
                            min_d2[(nx, ny)] = d2
        else:
            # Pull: each dead cell scans for nearest alive (early-break on first hit).
            for y in range(H):
                for x in range(W):
                    if grid[y, x] or (q and (x, y) in q):
                        continue
                    for dx, dy, d2 in offsets:
                        nx, ny = (x + dx) % W, (y + dy) % H
                        if grid[ny, nx] and not (q and (nx, ny) in q):
                            min_d2[(x, y)] = d2
                            break

        # Tunnel-in: dead cells near alive regions.
        for (x, y), d2 in min_d2.items():
            p = eff * math.exp(-self.tunneling_decay * math.sqrt(d2))
            if random.random() < p:
                self.grid[y, x] = True
                changes.append((x, y, True))
                tunnel_in += 1

        # Tunnel-out: vectorized over all non-superposed alive cells.
        tunnel_out = 0
        p_out = eff * 0.05
        if p_out > 0.0:
            alive_mask = self.grid.copy()
            for qx, qy in self.q_cells:
                alive_mask[qy, qx] = False
            decay_mask = alive_mask & (np.random.random((H, W)) < p_out)
            decay_ys, decay_xs = np.where(decay_mask)
            self.grid[decay_ys, decay_xs] = False
            tunnel_out = int(decay_mask.sum())
            changes.extend(
                (int(x), int(y), False)
                for y, x in zip(decay_ys.tolist(), decay_xs.tolist())
            )

        return changes, tunnel_in, tunnel_out

    def _entanglement_pass(self, prior_changes: list) -> tuple[list[tuple[int, int, bool]], int]:
        """Propagate state changes to entangled partners.
        Returns (new_changes, fires_count)."""
        eff = self.entanglement_strength * self.quantum_strength
        if eff <= 0.0:
            return [], 0

        new_changes: list[tuple[int, int, bool]] = []
        resolved: set[tuple[int, int]] = set()
        fires = 0

        for x, y, new_state in prior_changes:
            pos = (x, y)
            if pos not in self.entangled or pos in resolved:
                continue
            partner, mode = self.entangled[pos]
            px, py = partner
            if partner in resolved or partner in self.q_cells:
                continue
            if random.random() > eff:
                continue
            target = new_state if mode == "correlated" else (not new_state)
            if bool(self.grid[py, px]) != target:
                self.grid[py, px] = target
                new_changes.append((px, py, target))
                fires += 1
            resolved.add(pos)
            resolved.add(partner)

        return new_changes, fires

    def _collapse_pass(self) -> tuple[list, list, int, int, int]:
        """Probabilistically collapse superposed cells to classical states.
        Returns (changes, q_removals, collapsed_count, birth_count, death_count)."""
        changes: list[tuple[int, int, bool]] = []
        q_removals: list = []
        births = deaths = 0

        to_collapse = [
            pos for pos in list(self.q_cells)
            if random.random() < self.collapse_prob
        ]
        for pos in to_collapse:
            x, y = pos
            amp = self.q_cells.pop(pos)
            new_state = random.random() < amp
            if bool(self.grid[y, x]) != new_state:
                self.grid[y, x] = new_state
                changes.append((x, y, new_state))
                if new_state:
                    births += 1
                else:
                    deaths += 1
            q_removals.append((x, y, None))

        return changes, q_removals, len(to_collapse), births, deaths

    # -------------------------------------------------------------------------
    # Mutation helpers
    # -------------------------------------------------------------------------

    def set_cell(self, x: int, y: int, alive: bool) -> None:
        if 0 <= x < self.width and 0 <= y < self.height:
            self.grid[y, x] = alive
            self.q_cells.pop((x, y), None)

    def set_superposition(self, x: int, y: int, amplitude: float) -> None:
        if 0 <= x < self.width and 0 <= y < self.height:
            if amplitude <= 0.0:
                self.q_cells.pop((x, y), None)
            else:
                self.q_cells[(x, y)] = max(1e-6, min(1.0 - 1e-6, amplitude))

    def add_entanglement(self, x1: int, y1: int, x2: int, y2: int, mode: str = "correlated") -> None:
        a, b = (x1, y1), (x2, y2)
        if a == b:
            return
        self.remove_entanglement(x1, y1)
        self.remove_entanglement(x2, y2)
        self.entangled[a] = (b, mode)
        self.entangled[b] = (a, mode)

    def remove_entanglement(self, x: int, y: int) -> None:
        pos = (x, y)
        if pos in self.entangled:
            partner, _ = self.entangled.pop(pos)
            self.entangled.pop(partner, None)

    def clear(self) -> None:
        self.grid = np.zeros((self.height, self.width), dtype=bool)
        self.q_cells.clear()
        self.entangled.clear()
        self.generation = 0
        self.stats.reset()

    def full_state(self) -> dict:
        alive_ys, alive_xs = np.where(self.grid)
        return {
            "cells": list(zip(alive_xs.tolist(), alive_ys.tolist())),
            "superposed": [(x, y, amp) for (x, y), amp in self.q_cells.items()],
            "entangled": [
                (x1, y1, x2, y2, mode)
                for (x1, y1), ((x2, y2), mode) in self.entangled.items()
                if (x1, y1) < (x2, y2)
            ],
        }
