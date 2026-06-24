from abc import ABC, abstractmethod
from typing import Any


class RuleSet(ABC):
    """
    Base class for all cell update rules.

    Subclass and override get_neighborhood + next_state to implement any rule variant.
    The two methods are intentionally decoupled so each can be swapped independently —
    e.g. keep Conway's transition but use a range-3 neighborhood, or vice versa.
    """

    @abstractmethod
    def get_neighborhood(
        self,
        grid: list[list[bool]],
        x: int,
        y: int,
        width: int,
        height: int,
    ) -> Any:
        """
        Gather whatever data this rule needs about the surroundings of cell (x, y).

        May return a simple integer count, a list of cell states, a sub-grid, a dict
        of global statistics — anything. next_state receives exactly what this returns.
        The full grid is passed so implementations can reach arbitrary distances.
        """
        ...

    @abstractmethod
    def next_state(self, current: bool, neighborhood: Any) -> bool:
        """
        Compute the next state of a cell from its current state and its neighborhood data.

        `neighborhood` is whatever get_neighborhood returned for this cell.
        """
        ...
