# file-compare (`av1compare`)

Compares a folder of **original** videos with a folder of **new** (AV1 re-encoded) videos and copies the better copy of each into a third **output** folder, then writes an HTML and CSV report.

Written in Go: one self-contained binary for Windows, macOS and Linux (including headless servers), nothing else to install. A desktop UI built on the same engine is planned.

## The rules

- **Pairing:** files are matched by their path relative to each folder, **ignoring the extension** and letter case. `Original/Show/S01/ep1.mp4` pairs with `New/Show/S01/ep1.mkv`. Subfolder structure is kept in the output.
- **Which file wins:** the new file is kept, **unless the original is no more than 15% larger** than it (`original <= new × 1.15`), in which case the original is kept. That also covers a new file that came out bigger than the original. The threshold can be changed with `--threshold`.
- **Nothing is deleted.** Winners are *copied* into the output folder. The original and new folders are never changed. A file that already exists in the output folder is never overwritten (it is skipped and noted), so a run can be safely repeated or resumed. Copies go through a temporary name, so an interrupted copy never leaves a half-written video under its real name.
- **Only video files** are considered by default (`.mkv .mp4 .m4v .avi .mov .webm .ts .m2ts .mts .wmv .flv .mpg .mpeg .vob .ogv .3gp`), so subtitles and `.nfo` files are ignored. Use `--ext` or `--all-files` to change that.
- **Safety checks:** an empty (0-byte) new file is treated as a failed encode and the original is kept. If two files share a name with different extensions in one folder (e.g. `movie.mkv` and `movie.mp4`), that name is reported as an error and nothing is copied for it. The output folder must be separate from both source folders.

## Install

Download the binary for your platform from the latest CI run's **av1compare-binaries** artifact (Actions tab), or build it yourself with Go 1.22+:

```sh
go install github.com/philng/file-compare/cmd/av1compare@latest
```

## Usage

```sh
# 1. Preview: shows every decision and writes a dry-run report, copies nothing
av1compare /media/original /media/av1 /media/output --dry-run

# 2. Do it
av1compare /media/original /media/av1 /media/output
```

| Option | Meaning |
| --- | --- |
| `-n`, `--dry-run` | Preview and write the report without copying |
| `-t`, `--threshold N` | Keep the original if it is at most N% larger than the new file (default 15) |
| `--copy-missing` | Also copy originals that have no re-encode, so output is a complete library |
| `--ext EXT` | Only consider this extension (repeatable or comma-separated) |
| `--all-files` | Consider every file regardless of extension |
| `--report-dir DIR` | Where to write the reports (default: the output folder) |
| `-q`, `--quiet` | Only print the summary |

Options can go before or after the folders. Exit code is `0` on success, `1` if any file had an error, `2` for bad arguments.

## Report

Each run writes `av1compare-report-<timestamp>.html` and `.csv` (or `av1compare-dryrun-...` for a preview) to the output folder. It shows:

- totals: matched pairs, AV1 files kept, originals kept, files missing from either side, errors, and space saved overall (bytes and percent)
- per file: original size, new size, kept size, bytes and percent saved, where it was copied, and why

Percent saved is measured against the original size, for each file and over all matched pairs.

## Using the engine from Go

```go
plan, err := engine.BuildPlan("original", "new", "output", engine.DefaultOptions()) // scan and decide
engine.Execute(plan, false, func(done, total int, d *engine.Decision) { fmt.Println(done, total, d.Name()) })
fmt.Println(engine.Summarize(plan).SavedPercent())
engine.WriteReports(plan, "output", time.Now())
```

## Development

```sh
go test ./...
go run ./cmd/av1compare --help
```

Every pull request runs the tests on Linux, macOS and Windows and builds the binaries.
