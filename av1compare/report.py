"""CSV and HTML reports for a comparison run."""

from __future__ import annotations

import csv
import html
from datetime import datetime
from pathlib import Path
from typing import Optional, Tuple

from .engine import Plan, Status, Summary, summarize

STATUS_LABELS = {
    Status.KEEP_NEW: "New (AV1) kept",
    Status.KEEP_ORIGINAL: "Original kept",
    Status.MISSING_NEW: "Missing from New",
    Status.MISSING_ORIGINAL: "Missing from Original",
    Status.ERROR: "Error",
}

CSV_COLUMNS = [
    "file", "status", "original_path", "original_bytes", "new_path", "new_bytes",
    "kept", "kept_bytes", "saved_bytes", "saved_percent", "output_path", "outcome", "note",
]


def human_size(n: Optional[int]) -> str:
    if n is None:
        return ""
    sign = "-" if n < 0 else ""
    n = abs(float(n))
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if n < 1024 or unit == "TB":
            return f"{sign}{n:.0f} {unit}" if unit == "B" else f"{sign}{n:.2f} {unit}"
        n /= 1024
    return ""


def _pct(v: Optional[float]) -> str:
    return "" if v is None else f"{v:.1f}"


def write_csv(plan: Plan, path: Path) -> Path:
    with open(path, "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(CSV_COLUMNS)
        for d in plan.decisions:
            kept = ""
            if d.winner is not None:
                kept = "original" if d.winner is d.original else "new"
            w.writerow([
                d.display_name,
                d.status.value,
                d.original.path if d.original else "",
                d.original.size if d.original else "",
                d.new.path if d.new else "",
                d.new.size if d.new else "",
                kept,
                d.kept_size if d.kept_size is not None else "",
                d.saved_bytes if d.saved_bytes is not None else "",
                _pct(d.saved_percent),
                d.dest or "",
                d.outcome.value,
                d.note,
            ])
    return path


_CSS = """
body{font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;margin:2rem;color:#1f2328;background:#fff}
h1{margin-bottom:.2rem}.meta{color:#59636e;margin-bottom:1.5rem}
.banner{background:#fff8c5;border:1px solid #d4a72c;padding:.6rem 1rem;border-radius:6px;margin-bottom:1rem}
.cards{display:flex;flex-wrap:wrap;gap:.75rem;margin-bottom:1.5rem}
.card{border:1px solid #d1d9e0;border-radius:8px;padding:.75rem 1rem;min-width:9rem}
.card .v{font-size:1.5rem;font-weight:600}.card .l{color:#59636e;font-size:.85rem}
table{border-collapse:collapse;width:100%;font-size:.9rem;margin-bottom:2rem}
th,td{border-bottom:1px solid #d1d9e0;padding:.4rem .6rem;text-align:left;vertical-align:top}
th{background:#f6f8fa}td.n{text-align:right;font-variant-numeric:tabular-nums}
.s-kept_new{color:#1a7f37}.s-kept_original{color:#0969da}.s-error{color:#cf222e}
.s-missing_new,.s-missing_original{color:#9a6700}
@media (prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}th{background:#161b22}
.card,th,td{border-color:#30363d}.meta,.card .l{color:#9198a1}.banner{background:#3b2e00;border-color:#9e6a03}}
"""


def _section(title: str, rows: list, empty: str) -> str:
    if not rows:
        return f"<h2>{html.escape(title)}</h2><p>{html.escape(empty)}</p>"
    head = ("<tr><th>File</th><th>Status</th><th>Original</th><th>New</th><th>Kept</th>"
            "<th>Saved</th><th>Saved %</th><th>Result</th><th>Note</th></tr>")
    body = []
    for d in rows:
        body.append(
            "<tr>"
            f"<td>{html.escape(d.display_name)}</td>"
            f"<td class='s-{d.status.value}'>{STATUS_LABELS[d.status]}</td>"
            f"<td class='n'>{human_size(d.original.size if d.original else None)}</td>"
            f"<td class='n'>{human_size(d.new.size if d.new else None)}</td>"
            f"<td class='n'>{human_size(d.kept_size)}</td>"
            f"<td class='n'>{human_size(d.saved_bytes)}</td>"
            f"<td class='n'>{_pct(d.saved_percent)}</td>"
            f"<td>{d.outcome.value.replace('_', ' ')}</td>"
            f"<td>{html.escape(d.note)}</td>"
            "</tr>"
        )
    return f"<h2>{html.escape(title)} ({len(rows)})</h2><table>{head}{''.join(body)}</table>"


def render_html(plan: Plan, summary: Summary, when: datetime) -> str:
    s = summary
    cards = [
        ("Matched pairs", s.total_pairs),
        ("AV1 kept", s.kept_new),
        ("Originals kept", s.kept_original),
        ("Missing from New", s.missing_new),
        ("Missing from Original", s.missing_original),
        ("Errors", s.errors + s.failed),
        ("Space saved", f"{human_size(s.saved_bytes)} ({s.saved_percent:.1f}%)"),
        ("Original size", human_size(s.original_bytes)),
        ("Output size", human_size(s.kept_bytes)),
    ]
    cards_html = "".join(
        f"<div class='card'><div class='v'>{html.escape(str(v))}</div><div class='l'>{html.escape(l)}</div></div>"
        for l, v in cards
    )
    banner = ("<div class='banner'><b>Dry run:</b> nothing was copied. This shows what would happen.</div>"
              if plan.dry_run else "")
    problems = [d for d in plan.decisions if d.status == Status.ERROR or d.outcome.value == "failed"]
    missing = plan.by_status(Status.MISSING_NEW) + plan.by_status(Status.MISSING_ORIGINAL)
    return f"""<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>AV1 compare report</title>
<meta name="viewport" content="width=device-width,initial-scale=1"><style>{_CSS}</style></head>
<body>
<h1>AV1 compare report</h1>
<div class="meta">{html.escape(when.strftime('%Y-%m-%d %H:%M:%S'))} ·
Original: {html.escape(str(plan.original_root))} · New: {html.escape(str(plan.new_root))} ·
Output: {html.escape(str(plan.output_root))} · Rule: keep original if within {plan.threshold_percent:g}% of the new file</div>
{banner}
<div class="cards">{cards_html}</div>
{_section("Errors", problems, "No errors.")}
{_section("Missing files", missing, "Every file has a match.")}
{_section("Originals kept", plan.by_status(Status.KEEP_ORIGINAL), "No originals were kept.")}
{_section("AV1 kept", plan.by_status(Status.KEEP_NEW), "No AV1 files were kept.")}
</body></html>
"""


def write_reports(plan: Plan, report_dir: Path, when: Optional[datetime] = None) -> Tuple[Path, Path]:
    when = when or datetime.now()
    report_dir = Path(report_dir)
    report_dir.mkdir(parents=True, exist_ok=True)
    stamp = when.strftime("%Y%m%d-%H%M%S")
    prefix = "av1compare-dryrun" if plan.dry_run else "av1compare-report"
    csv_path = write_csv(plan, report_dir / f"{prefix}-{stamp}.csv")
    html_path = report_dir / f"{prefix}-{stamp}.html"
    html_path.write_text(render_html(plan, summarize(plan), when), encoding="utf-8")
    return html_path, csv_path
