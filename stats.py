import hashlib
import math
from collections import deque

import numpy as np


class StatsTracker:
    """Tracks population, quantum, spatial, and temporal/phase statistics
    for the Game of Life simulation. One instance lives on the engine and
    is updated after every step."""

    HISTORY_LEN = 512    # sparkline buffer size
    HASH_BUFFER = 64     # how many past grid hashes to keep for period detection
    PHASE_WINDOW = 16    # window size for growing/shrinking trend detection

    def __init__(self, width: int, height: int) -> None:
        self.width = width
        self.height = height
        self.total_cells = width * height

        # Sparkline history
        self.population_history: deque[int] = deque(maxlen=self.HISTORY_LEN)
        self.activity_history: deque[int] = deque(maxlen=self.HISTORY_LEN)
        self.superposed_history: deque[int] = deque(maxlen=self.HISTORY_LEN)
        self.expected_pop_history: deque[float] = deque(maxlen=self.HISTORY_LEN)

        # Periodicity detection (only when q-state is empty — quantum randomness
        # destroys the determinism needed for cycle detection)
        self.hash_buffer: deque[tuple[int, str]] = deque(maxlen=self.HASH_BUFFER)
        self.detected_period: int = 0

        # Cumulative counters
        self.total_births = 0
        self.total_deaths = 0
        self.total_collapses = 0
        self.total_tunnel_in = 0
        self.total_tunnel_out = 0
        self.total_entanglement_fires = 0
        self.peak_population = 0
        self.peak_superposed = 0
        self.peak_expected_population = 0.0

        # Steady-state tracking
        self.steady_generations = 0
        self.last_population = 0
        self.last_superposed = 0

        # Latest snapshot (returned to clients)
        self.snapshot: dict = {}

    # ------------------------------------------------------------------ helpers

    def _grid_hash(self, grid: np.ndarray) -> str:
        return hashlib.md5(grid.tobytes()).hexdigest()

    def _connected_components(self, grid: np.ndarray) -> tuple[int, int]:
        """Toroidal Moore-neighbourhood connected components.
        Returns (component_count, largest_size)."""
        visited = np.zeros((self.height, self.width), dtype=bool)
        count = 0
        largest = 0
        alive_ys, alive_xs = np.where(grid)
        for y0, x0 in zip(alive_ys.tolist(), alive_xs.tolist()):
            if visited[y0, x0]:
                continue
            count += 1
            stack = [(int(x0), int(y0))]
            visited[y0, x0] = True
            size = 0
            while stack:
                cx, cy = stack.pop()
                size += 1
                for dy in (-1, 0, 1):
                    for dx in (-1, 0, 1):
                        if dx == 0 and dy == 0:
                            continue
                        nx = (cx + dx) % self.width
                        ny = (cy + dy) % self.height
                        if grid[ny, nx] and not visited[ny, nx]:
                            visited[ny, nx] = True
                            stack.append((nx, ny))
            if size > largest:
                largest = size
        return count, largest

    def _amplitude_entropy(self, q_cells: dict) -> float:
        """Total Shannon entropy (bits) contributed by superposed cells."""
        total = 0.0
        for p in q_cells.values():
            if 0.0 < p < 1.0:
                total += -(p * math.log2(p) + (1.0 - p) * math.log2(1.0 - p))
        return total

    def _center_and_spread(self, grid: np.ndarray) -> tuple[float, float, float]:
        """Toroidal center of mass (circular mean) and RMS distance from it."""
        alive_ys, alive_xs = np.where(grid)
        n = len(alive_xs)
        if n == 0:
            return 0.0, 0.0, 0.0
        ax = (2.0 * math.pi / self.width) * alive_xs.astype(float)
        ay = (2.0 * math.pi / self.height) * alive_ys.astype(float)
        cx_ang = math.atan2(float(np.sin(ax).sum()) / n, float(np.cos(ax).sum()) / n)
        cy_ang = math.atan2(float(np.sin(ay).sum()) / n, float(np.cos(ay).sum()) / n)
        if cx_ang < 0:
            cx_ang += 2.0 * math.pi
        if cy_ang < 0:
            cy_ang += 2.0 * math.pi
        cx = cx_ang * self.width / (2.0 * math.pi)
        cy = cy_ang * self.height / (2.0 * math.pi)
        dxv = np.abs(alive_xs.astype(float) - cx)
        dyv = np.abs(alive_ys.astype(float) - cy)
        dxv = np.minimum(dxv, self.width - dxv)
        dyv = np.minimum(dyv, self.height - dyv)
        spread = math.sqrt(float(np.sum(dxv * dxv + dyv * dyv)) / n)
        return float(cx), float(cy), float(spread)

    def _phase(self, population: int, activity: int, superposed: int, period: int) -> str:
        if population == 0 and superposed == 0:
            return "extinct"
        if period > 0:
            return f"oscillating (p={period})"
        if activity == 0 and superposed == 0:
            return "stable"
        n = min(len(self.population_history), self.PHASE_WINDOW)
        if n >= 8:
            recent = list(self.population_history)[-n:]
            mid = n // 2
            a = sum(recent[:mid]) / max(mid, 1)
            b = sum(recent[mid:]) / max(n - mid, 1)
            if b > a * 1.05 + 0.5:
                return "growing"
            if b < a * 0.95 - 0.5:
                return "shrinking"
        return "active"

    # ------------------------------------------------------------------- record

    def record(
        self,
        grid: np.ndarray,
        q_cells: dict,
        entangled: dict,
        generation: int,
        *,
        births: int,
        deaths: int,
        collapses: int,
        tunnel_in: int,
        tunnel_out: int,
        entanglement_fires: int,
        light: bool = False,
    ) -> dict:
        # Population aggregates
        population = int(grid.sum())
        superposed = len(q_cells)
        amp_sum = sum(q_cells.values()) if q_cells else 0.0
        expected_pop = population + amp_sum
        density = population / self.total_cells if self.total_cells else 0.0
        mean_amp = (amp_sum / superposed) if superposed else 0.0
        amp_entropy = self._amplitude_entropy(q_cells)
        entangled_pairs = len(entangled) // 2
        activity = births + deaths

        # Spatial — O(alive_cells) computations. Skipped in light mode (batch sweeps);
        # filled in once at the end via finalize().
        if light:
            components = largest = None
            cx = cy = spread = None
        else:
            components, largest = self._connected_components(grid)
            cx, cy, spread = self._center_and_spread(grid)

        # Period detection — only valid when no superposition is present.
        # Walk newest→oldest so we report the smallest matching period.
        period = 0
        if superposed == 0:
            h = self._grid_hash(grid)
            for gen_old, h_old in reversed(self.hash_buffer):
                if h_old == h:
                    period = generation - gen_old
                    break
            self.hash_buffer.append((generation, h))
        else:
            self.hash_buffer.clear()
        self.detected_period = period

        # Histories
        self.population_history.append(population)
        self.activity_history.append(activity)
        self.superposed_history.append(superposed)
        self.expected_pop_history.append(expected_pop)

        # Cumulative
        self.total_births += births
        self.total_deaths += deaths
        self.total_collapses += collapses
        self.total_tunnel_in += tunnel_in
        self.total_tunnel_out += tunnel_out
        self.total_entanglement_fires += entanglement_fires
        if population > self.peak_population: self.peak_population = population
        if superposed > self.peak_superposed: self.peak_superposed = superposed
        if expected_pop > self.peak_expected_population:
            self.peak_expected_population = expected_pop

        # Steady-state run length
        if (population == self.last_population
                and superposed == self.last_superposed
                and activity == 0
                and collapses == 0
                and tunnel_in == 0 and tunnel_out == 0
                and entanglement_fires == 0):
            self.steady_generations += 1
        else:
            self.steady_generations = 0
        self.last_population = population
        self.last_superposed = superposed

        phase = self._phase(population, activity, superposed, period)

        self.snapshot = {
            "generation": generation,
            # population
            "population": population,
            "density": round(density, 4),
            "expected_population": round(expected_pop, 2),
            "births": births,
            "deaths": deaths,
            "activity": activity,
            "peak_population": self.peak_population,
            "peak_expected_population": round(self.peak_expected_population, 2),
            # quantum state
            "superposed": superposed,
            "mean_amplitude": round(mean_amp, 3),
            "amplitude_entropy_bits": round(amp_entropy, 3),
            "entangled_pairs": entangled_pairs,
            "peak_superposed": self.peak_superposed,
            # per-step quantum events
            "collapses": collapses,
            "tunnel_in": tunnel_in,
            "tunnel_out": tunnel_out,
            "entanglement_fires": entanglement_fires,
            # cumulative
            "total_births": self.total_births,
            "total_deaths": self.total_deaths,
            "total_collapses": self.total_collapses,
            "total_tunnel_in": self.total_tunnel_in,
            "total_tunnel_out": self.total_tunnel_out,
            "total_entanglement_fires": self.total_entanglement_fires,
            # spatial (None in light mode until finalize() runs)
            "components": components,
            "largest_component": largest,
            "center_x": round(cx, 2) if cx is not None else None,
            "center_y": round(cy, 2) if cy is not None else None,
            "spread": round(spread, 2) if spread is not None else None,
            # phase
            "phase": phase,
            "period": period,
            "steady_generations": self.steady_generations,
            # history (sparkline buffers)
            "history": {
                "population": list(self.population_history),
                "activity": list(self.activity_history),
                "superposed": list(self.superposed_history),
                "expected_population": [round(v, 2) for v in self.expected_pop_history],
            },
        }
        return self.snapshot

    def finalize(self, grid: np.ndarray) -> dict:
        """Fill in the spatial stats that light mode skipped. Call once at the
        end of a batch run; everything else in the snapshot is already correct."""
        if not self.snapshot:
            return self.snapshot
        components, largest = self._connected_components(grid)
        cx, cy, spread = self._center_and_spread(grid)
        self.snapshot["components"] = components
        self.snapshot["largest_component"] = largest
        self.snapshot["center_x"] = round(cx, 2)
        self.snapshot["center_y"] = round(cy, 2)
        self.snapshot["spread"] = round(spread, 2)
        return self.snapshot

    # -------------------------------------------------------------------- reset

    def reset(self) -> None:
        self.population_history.clear()
        self.activity_history.clear()
        self.superposed_history.clear()
        self.expected_pop_history.clear()
        self.hash_buffer.clear()
        self.detected_period = 0
        self.total_births = 0
        self.total_deaths = 0
        self.total_collapses = 0
        self.total_tunnel_in = 0
        self.total_tunnel_out = 0
        self.total_entanglement_fires = 0
        self.peak_population = 0
        self.peak_superposed = 0
        self.peak_expected_population = 0.0
        self.steady_generations = 0
        self.last_population = 0
        self.last_superposed = 0
        self.snapshot = {}
