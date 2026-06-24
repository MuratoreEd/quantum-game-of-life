from . import RuleSet


class ConwayRules(RuleSet):
    """Standard Conway's Game of Life: B3/S23, toroidal (wrapping) grid."""

    def get_neighborhood(self, grid, x, y, width, height) -> int:
        count = 0
        for dy in (-1, 0, 1):
            for dx in (-1, 0, 1):
                if dx == 0 and dy == 0:
                    continue
                if grid[(y + dy) % height][(x + dx) % width]:
                    count += 1
        return count

    def next_state(self, current: bool, neighborhood: int) -> bool:
        n = neighborhood
        if current:
            return n in (2, 3)
        return n == 3
