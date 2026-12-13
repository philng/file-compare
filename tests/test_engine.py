import csv
import os
from pathlib import Path

import pytest

from av1compare.cli import main
from av1compare.engine import Outcome, Status, build_plan, decide, execute, summarize
from av1compare.report import write_reports


def make(path: Path, size: int) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(b"x" * size)
    return path


@pytest.fixture
def dirs(tmp_path):
    o, n, out = tmp_path / "original", tmp_path / "new", tmp_path / "output"
    o.mkdir()
    n.mkdir()
    return o, n, out


def snapshot(root: Path):
    return {p.relative_to(root): (p.stat().st_size, p.read_bytes()) for p in root.rglob("*") if p.is_file()}


# --- the 15% rule -----------------------------------------------------------

@pytest.mark.parametrize("orig,new,expected", [
    (1000, 500, Status.KEEP_NEW),        # big saving
    (1150, 1000, Status.KEEP_ORIGINAL),  # exactly 15% larger: keep original
    (1151, 1000, Status.KEEP_NEW),       # just over 15%: keep new
    (1100, 1000, Status.KEEP_ORIGINAL),  # 10% larger
    (900, 1000, Status.KEEP_ORIGINAL),   # new file is bigger
    (1000, 1000, Status.KEEP_ORIGINAL),  # identical size
])
def test_decide(orig, new, expected):
    assert decide(orig, new) == expected


def test_custom_threshold():
    assert decide(1100, 1000, threshold_percent=5) == Status.KEEP_NEW
    assert decide(1100, 1000, threshold_percent=0) == Status.KEEP_NEW
    assert decide(1000, 1000, threshold_percent=0) == Status.KEEP_ORIGINAL


# --- pairing ----------------------------------------------------------------

def test_pairs_ignore_extension_and_case(dirs):
    o, n, out = dirs
    make(o / "Movie.mp4", 1000)
    make(n / "movie.mkv", 300)
    plan = build_plan(o, n, out)
    assert len(plan.decisions) == 1
    d = plan.decisions[0]
    assert d.status == Status.KEEP_NEW
    assert d.dest == out / "movie.mkv"  # winner keeps its own name and extension


def test_missing_both_sides(dirs):
    o, n, out = dirs
    make(o / "only_orig.mkv", 10)
    make(n / "only_new.mkv", 10)
    plan = build_plan(o, n, out)
    statuses = {d.display_name: d.status for d in plan.decisions}
    assert statuses == {"only_orig.mkv": Status.MISSING_NEW, "only_new.mkv": Status.MISSING_ORIGINAL}
    assert all(d.dest is None for d in plan.decisions)


def test_copy_missing_copies_unmatched_originals(dirs):
    o, n, out = dirs
    make(o / "only_orig.mkv", 10)
    plan = execute(build_plan(o, n, out, copy_missing=True), dry_run=False)
    assert (out / "only_orig.mkv").exists()
    assert plan.decisions[0].status == Status.MISSING_NEW


def test_subfolders_are_matched_and_preserved(dirs):
    o, n, out = dirs
    make(o / "Show" / "S01" / "e01.avi", 1000)
    make(n / "Show" / "S01" / "e01.mkv", 400)
    make(o / "Other" / "e01.avi", 1000)  # same filename, different folder: not paired
    plan = execute(build_plan(o, n, out), dry_run=False)
    assert (out / "Show" / "S01" / "e01.mkv").exists()
    statuses = sorted(d.status.value for d in plan.decisions)
    assert statuses == ["kept_new", "missing_new"]


def test_non_video_files_ignored_by_default(dirs):
    o, n, out = dirs
    make(o / "movie.mkv", 1000)
    make(o / "movie.srt", 5)
    make(o / "movie.nfo", 5)
    make(n / "movie.mkv", 100)
    plan = build_plan(o, n, out)
    assert [d.status for d in plan.decisions] == [Status.KEEP_NEW]


def test_ambiguous_names_are_errors(dirs):
    o, n, out = dirs
    make(o / "movie.mkv", 1000)
    make(o / "movie.mp4", 1000)
    make(n / "movie.mkv", 100)
    plan = execute(build_plan(o, n, out), dry_run=False)
    assert [d.status for d in plan.decisions] == [Status.ERROR]
    assert "Ambiguous" in plan.decisions[0].note
    assert not out.exists() or not any(out.iterdir())


def test_empty_new_file_keeps_original(dirs):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 0)
    d = build_plan(o, n, out).decisions[0]
    assert d.status == Status.KEEP_ORIGINAL
    assert "empty" in d.note


# --- safety -----------------------------------------------------------------

def test_sources_never_modified_and_dry_run_copies_nothing(dirs):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 100)
    make(o / "b.mkv", 1000)
    make(n / "b.mkv", 990)
    before_o, before_n = snapshot(o), snapshot(n)

    plan = execute(build_plan(o, n, out), dry_run=True)
    assert all(d.outcome == Outcome.PLANNED for d in plan.decisions)
    assert not out.exists()

    plan = execute(build_plan(o, n, out), dry_run=False)
    assert all(d.outcome == Outcome.COPIED for d in plan.decisions)
    assert snapshot(o) == before_o and snapshot(n) == before_n
    assert (out / "a.mkv").stat().st_size == 100
    assert (out / "b.mkv").stat().st_size == 1000


def test_existing_output_never_overwritten(dirs):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 100)
    make(out / "a.mkv", 7)
    plan = execute(build_plan(o, n, out), dry_run=False)
    assert plan.decisions[0].outcome == Outcome.SKIPPED_EXISTS
    assert (out / "a.mkv").stat().st_size == 7


def test_rerun_is_safe(dirs):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 100)
    execute(build_plan(o, n, out), dry_run=False)
    plan = execute(build_plan(o, n, out), dry_run=False)
    assert plan.decisions[0].outcome == Outcome.SKIPPED_EXISTS


def test_no_partial_files_left(dirs):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 100)
    execute(build_plan(o, n, out), dry_run=False)
    assert [p.name for p in out.iterdir()] == ["a.mkv"]


@pytest.mark.parametrize("bad", ["original", "new", "original/sub"])
def test_output_must_be_separate(dirs, bad):
    o, n, out = dirs
    with pytest.raises(ValueError):
        build_plan(o, n, o.parent / bad)


def test_missing_source_folder(dirs):
    o, n, out = dirs
    with pytest.raises(ValueError):
        build_plan(o / "nope", n, out)


# --- summary and report -----------------------------------------------------

def test_summary_and_reports(dirs, tmp_path):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 250)      # 75% saved
    make(o / "b.mkv", 1000)
    make(n / "b.mkv", 900)      # original kept, 0% saved
    make(o / "c.mkv", 10)       # missing new
    make(n / "d.mkv", 10)       # missing original
    plan = execute(build_plan(o, n, out), dry_run=False)
    s = summarize(plan)
    assert (s.total_pairs, s.kept_new, s.kept_original, s.missing_new, s.missing_original) == (2, 1, 1, 1, 1)
    assert s.original_bytes == 2000 and s.kept_bytes == 1250
    assert s.saved_percent == pytest.approx(37.5)

    html_path, csv_path = write_reports(plan, tmp_path / "reports")
    text = html_path.read_text()
    assert "Originals kept" in text and "Missing from New" in text and "37.5%" in text
    rows = list(csv.DictReader(open(csv_path)))
    by_file = {r["file"]: r for r in rows}
    assert by_file["a.mkv"]["saved_percent"] == "75.0"
    assert by_file["b.mkv"]["kept"] == "original"
    assert by_file["c.mkv"]["status"] == "missing_new"


def test_html_escapes_filenames(dirs, tmp_path):
    o, n, out = dirs
    make(o / "<b>x.mkv", 1000)
    plan = build_plan(o, n, out)
    html_path, _ = write_reports(plan, tmp_path / "r")
    assert "<b>x" not in html_path.read_text()


# --- CLI ----------------------------------------------------------------------

def test_cli_dry_run_then_real(dirs, capsys):
    o, n, out = dirs
    make(o / "a.mkv", 1000)
    make(n / "a.mkv", 100)
    assert main([str(o), str(n), str(out), "--dry-run"]) == 0
    assert not (out / "a.mkv").exists()
    assert any(p.name.startswith("av1compare-dryrun") for p in out.iterdir())
    assert "DRY RUN" in capsys.readouterr().out

    assert main([str(o), str(n), str(out)]) == 0
    assert (out / "a.mkv").stat().st_size == 100
    assert any(p.name.startswith("av1compare-report") and p.suffix == ".html" for p in out.iterdir())


def test_cli_error_exit_codes(dirs, capsys):
    o, n, out = dirs
    assert main([str(o), str(n), str(o)]) == 2
    make(o / "x.mkv", 1)
    make(o / "x.mp4", 1)
    assert main([str(o), str(n), str(out), "-q"]) == 1


def test_cli_all_files_and_ext(dirs):
    o, n, out = dirs
    make(o / "doc.txt", 1000)
    make(n / "doc.bin", 10)
    main([str(o), str(n), str(out), "--all-files", "-q"])
    assert (out / "doc.bin").exists()
