"""Command-line interface (works on headless servers)."""

from __future__ import annotations

import argparse
import sys
from pathlib import Path
from typing import List, Optional

from . import __version__
from .engine import (DEFAULT_EXTENSIONS, DEFAULT_THRESHOLD_PERCENT, Decision, Status,
                     build_plan, execute, summarize)
from .report import STATUS_LABELS, human_size, write_reports


def _parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="av1compare",
        description=(
            "Compare an Original folder with a New (AV1 re-encoded) folder. Files are paired by "
            "name, ignoring extension. The smaller file is copied to the Output folder, except that "
            "the original is kept when it is no more than THRESHOLD%% larger than the new file. "
            "Nothing is ever deleted or changed in the Original or New folders."
        ),
    )
    p.add_argument("original", type=Path, help="folder with the original files")
    p.add_argument("new", type=Path, help="folder with the re-encoded (AV1) files")
    p.add_argument("output", type=Path, help="folder to copy the kept files into")
    p.add_argument("-n", "--dry-run", action="store_true",
                   help="preview the decisions and write the report without copying anything")
    p.add_argument("-t", "--threshold", type=float, default=DEFAULT_THRESHOLD_PERCENT,
                   help="keep the original if it is at most this %% larger than the new file (default: %(default)g)")
    p.add_argument("--copy-missing", action="store_true",
                   help="also copy originals that have no re-encoded file, so Output is a complete library")
    p.add_argument("--ext", action="append", metavar="EXT",
                   help="file extension to include (repeatable). Default: common video extensions")
    p.add_argument("--all-files", action="store_true", help="include every file regardless of extension")
    p.add_argument("--report-dir", type=Path,
                   help="where to write the HTML/CSV report (default: the Output folder)")
    p.add_argument("-q", "--quiet", action="store_true", help="only print the summary")
    p.add_argument("--version", action="version", version=f"%(prog)s {__version__}")
    return p


def _line(d: Decision) -> str:
    label = STATUS_LABELS[d.status]
    if d.status in (Status.KEEP_NEW, Status.KEEP_ORIGINAL):
        return (f"{label:<22} {d.display_name}  "
                f"[{human_size(d.original.size)} -> {human_size(d.kept_size)}, saved {d.saved_percent:.1f}%]"
                f"  {d.outcome.value.replace('_', ' ')}")
    return f"{label:<22} {d.display_name}  {d.note}"


def main(argv: Optional[List[str]] = None) -> int:
    args = _parser().parse_args(argv)
    extensions = None if args.all_files else (args.ext or DEFAULT_EXTENSIONS)
    try:
        plan = build_plan(args.original, args.new, args.output, args.threshold,
                          extensions=extensions, copy_missing=args.copy_missing)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    def progress(i: int, total: int, d: Decision) -> None:
        if not args.quiet:
            print(f"[{i}/{total}] {_line(d)}", flush=True)

    if args.dry_run and not args.quiet:
        print("DRY RUN: nothing will be copied.\n")
    execute(plan, dry_run=args.dry_run, progress=progress)

    if not args.quiet:
        for d in plan.decisions:
            if d.dest is None:
                print(_line(d))

    s = summarize(plan)
    html_path, csv_path = write_reports(plan, args.report_dir or args.output)
    print()
    print(f"Matched pairs:          {s.total_pairs}")
    print(f"  AV1 kept:             {s.kept_new}")
    print(f"  Originals kept:       {s.kept_original}")
    print(f"Missing from New:       {s.missing_new}")
    print(f"Missing from Original:  {s.missing_original}")
    print(f"Errors:                 {s.errors + s.failed}")
    verb = "Would copy" if args.dry_run else "Copied"
    print(f"{verb}:{' ' * (23 - len(verb))}{s.planned if args.dry_run else s.copied}"
          f"  (skipped, already in Output: {s.skipped_exists})")
    print(f"Space saved:            {human_size(s.saved_bytes)} of {human_size(s.original_bytes)} "
          f"({s.saved_percent:.1f}%)")
    print(f"Report:                 {html_path}")
    print(f"                        {csv_path}")
    return 1 if (s.errors or s.failed) else 0


if __name__ == "__main__":
    sys.exit(main())
