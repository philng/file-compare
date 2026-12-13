"""Core comparison engine.

Pairs files from an Original folder and a New (re-encoded) folder by their
path relative to each folder, ignoring the file extension, decides which copy
to keep, and copies the winner into a separate Output folder.

Nothing is ever deleted or modified in the Original or New folders.
"""

from __future__ import annotations

import os
import shutil
from dataclasses import dataclass, field
from enum import Enum
from pathlib import Path
from typing import Callable, Dict, Iterable, List, Optional

DEFAULT_THRESHOLD_PERCENT = 15.0

DEFAULT_EXTENSIONS = frozenset(
    {
        ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".webm", ".ts", ".m2ts",
        ".mts", ".wmv", ".flv", ".mpg", ".mpeg", ".vob", ".ogv", ".3gp",
    }
)


class Status(str, Enum):
    KEEP_NEW = "kept_new"
    KEEP_ORIGINAL = "kept_original"
    MISSING_NEW = "missing_new"            # in Original only
    MISSING_ORIGINAL = "missing_original"  # in New only
    ERROR = "error"


class Outcome(str, Enum):
    PLANNED = "planned"      # dry run: would copy
    COPIED = "copied"
    SKIPPED_EXISTS = "skipped_exists"
    NOT_COPIED = "not_copied"
    FAILED = "failed"


@dataclass
class FileEntry:
    path: Path
    rel: Path      # relative to its root folder, with extension
    size: int


@dataclass
class Decision:
    key: str                         # relative path without extension
    original: Optional[FileEntry]
    new: Optional[FileEntry]
    status: Status
    note: str = ""
    winner: Optional[FileEntry] = None
    dest: Optional[Path] = None
    outcome: Outcome = Outcome.NOT_COPIED

    @property
    def display_name(self) -> str:
        entry = self.original or self.new
        return str(entry.rel) if entry else self.key

    @property
    def kept_size(self) -> Optional[int]:
        return self.winner.size if self.winner else None

    @property
    def saved_bytes(self) -> Optional[int]:
        if self.status in (Status.KEEP_NEW, Status.KEEP_ORIGINAL) and self.original:
            return self.original.size - self.winner.size
        return None

    @property
    def saved_percent(self) -> Optional[float]:
        saved = self.saved_bytes
        if saved is None or not self.original.size:
            return None
        return saved / self.original.size * 100.0


@dataclass
class Plan:
    original_root: Path
    new_root: Path
    output_root: Path
    threshold_percent: float
    decisions: List[Decision] = field(default_factory=list)
    dry_run: bool = True

    def by_status(self, status: Status) -> List[Decision]:
        return [d for d in self.decisions if d.status == status]


@dataclass
class Summary:
    total_pairs: int
    kept_new: int
    kept_original: int
    missing_new: int
    missing_original: int
    errors: int
    copied: int
    planned: int
    skipped_exists: int
    failed: int
    original_bytes: int   # sum of original sizes for matched pairs
    kept_bytes: int       # sum of kept sizes for matched pairs
    new_bytes: int        # sum of new sizes for matched pairs

    @property
    def saved_bytes(self) -> int:
        return self.original_bytes - self.kept_bytes

    @property
    def saved_percent(self) -> float:
        return self.saved_bytes / self.original_bytes * 100.0 if self.original_bytes else 0.0


ProgressCallback = Callable[[int, int, Decision], None]


def _key(rel: Path) -> str:
    """Matching key: relative path without extension, case-insensitive."""
    return rel.with_suffix("").as_posix().casefold()


def scan_folder(root: Path, extensions: Optional[Iterable[str]] = DEFAULT_EXTENSIONS):
    """Return ({key: FileEntry}, {key: [duplicate FileEntry,...]}).

    ``extensions`` of None means every file is considered.
    """
    exts = None if extensions is None else {e.lower() if e.startswith(".") else "." + e.lower() for e in extensions}
    found: Dict[str, List[FileEntry]] = {}
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(d for d in dirnames if not d.startswith("."))
        for name in sorted(filenames):
            if name.startswith("."):
                continue
            path = Path(dirpath) / name
            if exts is not None and path.suffix.lower() not in exts:
                continue
            try:
                if not path.is_file():
                    continue
                size = path.stat().st_size
            except OSError:
                continue
            rel = path.relative_to(root)
            found.setdefault(_key(rel), []).append(FileEntry(path, rel, size))
    unique = {k: v[0] for k, v in found.items() if len(v) == 1}
    dupes = {k: v for k, v in found.items() if len(v) > 1}
    return unique, dupes


def decide(original_size: int, new_size: int, threshold_percent: float = DEFAULT_THRESHOLD_PERCENT) -> Status:
    """Keep the original when it is no more than ``threshold_percent`` larger
    than the new file; otherwise keep the new file."""
    if original_size <= new_size * (1 + threshold_percent / 100.0):
        return Status.KEEP_ORIGINAL
    return Status.KEEP_NEW


def _check_roots(original: Path, new: Path, output: Path) -> None:
    for label, p in (("Original", original), ("New", new)):
        if not p.is_dir():
            raise ValueError(f"{label} folder does not exist or is not a folder: {p}")
    o, n, out = original.resolve(), new.resolve(), output.resolve()
    if o == n:
        raise ValueError("Original and New folders must be different")
    for label, src in (("Original", o), ("New", n)):
        if out == src or src in out.parents or out in src.parents:
            raise ValueError(f"Output folder must not be inside, contain, or equal the {label} folder")


def build_plan(
    original: Path,
    new: Path,
    output: Path,
    threshold_percent: float = DEFAULT_THRESHOLD_PERCENT,
    extensions: Optional[Iterable[str]] = DEFAULT_EXTENSIONS,
    copy_missing: bool = False,
) -> Plan:
    """Scan both folders and work out what should happen to every file.

    ``copy_missing`` also copies originals that have no new counterpart into
    the Output folder, so Output ends up as a complete library.
    """
    original, new, output = Path(original), Path(new), Path(output)
    _check_roots(original, new, output)
    if threshold_percent < 0:
        raise ValueError("Threshold must be zero or positive")

    orig_files, orig_dupes = scan_folder(original, extensions)
    new_files, new_dupes = scan_folder(new, extensions)
    plan = Plan(original, new, output, threshold_percent)

    keys = sorted(set(orig_files) | set(new_files) | set(orig_dupes) | set(new_dupes))
    for key in keys:
        o = orig_files.get(key)
        n = new_files.get(key)
        if key in orig_dupes or key in new_dupes:
            names = [str(e.rel) for e in orig_dupes.get(key, []) + new_dupes.get(key, [])]
            plan.decisions.append(Decision(
                key, (orig_dupes.get(key) or [o])[0], (new_dupes.get(key) or [n])[0], Status.ERROR,
                note="Ambiguous: several files share this name with different extensions: " + ", ".join(names),
            ))
            continue
        if o and not n:
            d = Decision(key, o, None, Status.MISSING_NEW, note="No re-encoded file found in New folder")
            if copy_missing:
                d.winner = o
                d.note += "; original copied to Output"
            plan.decisions.append(d)
            continue
        if n and not o:
            plan.decisions.append(Decision(key, None, n, Status.MISSING_ORIGINAL, note="No matching file in Original folder"))
            continue
        if n.size == 0:
            plan.decisions.append(Decision(
                key, o, n, Status.KEEP_ORIGINAL, winner=o,
                note="New file is empty (0 bytes), likely a failed encode; original kept",
            ))
            continue
        status = decide(o.size, n.size, threshold_percent)
        winner = n if status == Status.KEEP_NEW else o
        if status == Status.KEEP_ORIGINAL:
            note = ("New file is larger than the original" if n.size > o.size
                    else f"Original is within {threshold_percent:g}% of new file size")
        else:
            note = ""
        plan.decisions.append(Decision(key, o, n, status, note=note, winner=winner))

    for d in plan.decisions:
        if d.winner is not None:
            # Keep the winner's own extension, and the relative folder structure.
            d.dest = output / d.winner.rel
            d.outcome = Outcome.PLANNED
    return plan


def _copy_file(src: Path, dest: Path) -> None:
    """Copy via a temporary name so an interrupted copy never leaves a
    half-written file under the final name."""
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.with_name(f".{dest.name}.av1compare-partial")
    try:
        shutil.copy2(src, tmp)
        if dest.exists():
            raise FileExistsError(f"{dest} appeared during copy")
        os.replace(tmp, dest)
    finally:
        if tmp.exists():
            tmp.unlink()  # only ever our own partial temp file


def execute(plan: Plan, dry_run: bool = True, progress: Optional[ProgressCallback] = None) -> Plan:
    """Copy each winner into the Output folder. Existing files in Output are
    never overwritten (they are skipped), so a run can be safely resumed."""
    plan.dry_run = dry_run
    todo = [d for d in plan.decisions if d.dest is not None]
    for i, d in enumerate(todo, 1):
        if d.dest.exists():
            d.outcome = Outcome.SKIPPED_EXISTS
            d.note = (d.note + "; " if d.note else "") + "Output file already exists, not overwritten"
        elif dry_run:
            d.outcome = Outcome.PLANNED
        else:
            try:
                _copy_file(d.winner.path, d.dest)
                d.outcome = Outcome.COPIED
            except OSError as exc:
                d.outcome = Outcome.FAILED
                d.note = (d.note + "; " if d.note else "") + f"Copy failed: {exc}"
        if progress:
            progress(i, len(todo), d)
    return plan


def summarize(plan: Plan) -> Summary:
    pairs = [d for d in plan.decisions if d.status in (Status.KEEP_NEW, Status.KEEP_ORIGINAL)]
    return Summary(
        total_pairs=len(pairs),
        kept_new=len(plan.by_status(Status.KEEP_NEW)),
        kept_original=len(plan.by_status(Status.KEEP_ORIGINAL)),
        missing_new=len(plan.by_status(Status.MISSING_NEW)),
        missing_original=len(plan.by_status(Status.MISSING_ORIGINAL)),
        errors=len(plan.by_status(Status.ERROR)),
        copied=sum(d.outcome == Outcome.COPIED for d in plan.decisions),
        planned=sum(d.outcome == Outcome.PLANNED for d in plan.decisions),
        skipped_exists=sum(d.outcome == Outcome.SKIPPED_EXISTS for d in plan.decisions),
        failed=sum(d.outcome == Outcome.FAILED for d in plan.decisions),
        original_bytes=sum(d.original.size for d in pairs),
        kept_bytes=sum(d.winner.size for d in pairs),
        new_bytes=sum(d.new.size for d in pairs),
    )
