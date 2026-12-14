# filecompare

Compares a folder of **original** videos with a folder of **new** (AV1 re-encoded) videos and copies the better copy of each into a third **output** folder, then writes an HTML and CSV report.

Written in Go: one self-contained binary for Windows, macOS and Linux (including headless servers over SSH), nothing else to install. Run it with no arguments for a terminal UI, or pass the three folders for a scriptable command line.

## The rules

- **Pairing:** files are matched by their path relative to each folder, **ignoring the extension** and letter case. `Original/Show/S01/ep1.mp4` pairs with `New/Show/S01/ep1.mkv`. Subfolder structure is kept in the output.
- **Which file wins:** the new file is kept, **unless the original is no more than 15% larger** than it (`original <= new × 1.15`), in which case the original is kept. That also covers a new file that came out bigger than the original. The threshold can be changed with `--threshold`.
- **Nothing is deleted.** Winners are *copied* into the output folder. The original and new folders are never changed. A file that already exists in the output folder is never overwritten (it is skipped and noted), so a run can be safely repeated or resumed. Copies go through a temporary name, so an interrupted copy never leaves a half-written video under its real name.
- **Only video files** are considered by default (`.mkv .mp4 .m4v .avi .mov .webm .ts .m2ts .mts .wmv .flv .mpg .mpeg .vob .ogv .3gp`), so subtitles and `.nfo` files are ignored. Use `--ext` or `--all-files` to change that.
- **Nothing is skipped silently.** Hidden files and non-video files are ignored on purpose. Anything else that can't be compared, such as a folder that can't be read or a symlinked file or folder, is listed as a warning in the report, the command-line output and the terminal UI (press `w` in the preview). A symlinked Original or New folder itself is followed.
- **Safety checks:** an empty (0-byte) new file is treated as a failed encode and the original is kept. If two files share a name with different extensions in one folder (e.g. `movie.mkv` and `movie.mp4`), that name is reported as an error and nothing is copied for it. The output folder must be separate from both source folders.

## Install

Each release on the [Releases page](https://github.com/philng/file-compare/releases) has a single binary for Linux, macOS and Windows (amd64 and arm64), plus `checksums.txt`.

**With mise** (recommended; installs into mise's own folder, nothing system-wide, so it suits Fedora Atomic):

```sh
# The repo is private, so mise needs a GitHub token to see the releases.
export MISE_GITHUB_TOKEN=$(gh auth token)   # or a fine-grained token with read access to this repo
mise use -g github:philng/file-compare      # latest release
mise use -g github:philng/file-compare@0.1.0  # or a specific version
filecompare --version
```

Put the `export` line in your shell profile (or use `mise settings` / a secrets manager) so upgrades with `mise upgrade` keep working.

**By hand:** download the archive for your platform from the Releases page, unpack it, and put `filecompare` (or `filecompare.exe`) somewhere on your `PATH`.

**From source:** see Development.

## Command line

```sh
# 1. Preview: shows every decision and writes a dry-run report, copies nothing
filecompare /media/original /media/av1 /media/output --dry-run

# 2. Do it
filecompare /media/original /media/av1 /media/output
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

## Terminal UI

Run `filecompare` with no arguments:

1. **Pick the folders.** Original, then New, then Output. Type or paste a path, press `tab` to complete it, or browse: `↑`/`↓` highlight a subfolder, `→` opens it, `←` goes up. `enter` chooses, `esc` goes back a step. The folders you used last time are filled in for you.
2. **Preview.** A table shows every file with its original size, AV1 size, the size kept, percent saved and which copy is kept, plus totals. `+`/`-` change the 15% threshold and `c` toggles copying originals that have no AV1 file; the table updates straight away.
3. **Run.** `d` does a dry run (report only). `r` asks for confirmation, then copies, with an overall and a per-file progress bar. `esc` cancels safely: the file being copied is discarded and nothing else is touched.
4. **Results.** A summary, the report paths, and a scrollable list of errors, missing files and originals kept. `enter` returns to the preview, `q` quits.

Folders and options are remembered in `~/.config/filecompare/settings.json` (or the platform's equivalent; set `FILECOMPARE_CONFIG_DIR` to move it). Flags such as `--threshold` and `--copy-missing` also work with the UI.

## Report

Each run writes `filecompare-report-<timestamp>.html` and `.csv` (or `filecompare-dryrun-...` for a preview) to the output folder. It shows:

- totals: matched pairs, AV1 files kept, originals kept, files missing from either side, errors, and space saved overall (bytes and percent)
- per file: original size, new size, kept size, bytes and percent saved, where it was copied, and why

Percent saved is measured against the original size, for each file and over all matched pairs.

## Architecture

- `engine/` does all the work: scanning, the 15% rule, copying, the summary and the HTML/CSV reports. It knows nothing about any UI. `engine.Run` reports progress as plain `engine.Event` values (file started, bytes copied, file finished) and stops cleanly when its `context` is cancelled.
- `tui/` is the Bubble Tea terminal UI. It only calls the engine's public API, so it can be swapped for another front end (e.g. a desktop UI) without touching the engine.
- `cmd/filecompare/` picks the UI or the command line.

```go
plan, err := engine.BuildPlan("original", "new", "output", engine.DefaultOptions()) // scan and decide
err = engine.Run(ctx, plan, engine.RunOptions{OnEvent: func(e engine.Event) { /* update your UI */ }})
html, csv, err := engine.WriteReports(plan, "output", time.Now())
```

## Development

The toolchain is pinned in [`mise.toml`](mise.toml), so nothing needs to be installed system-wide, which suits immutable systems like Fedora Atomic. Go's caches are also kept inside the project (`.cache/`).

```sh
curl https://mise.run | sh      # installs mise into ~/.local/bin (one time)
mise trust && mise install      # fetches the pinned Go and golangci-lint into mise's own folder
mise run check                  # format check, vet, lint and tests (what CI runs)
mise run run                    # open the terminal UI
mise run build                  # binary for this machine in dist/
mise run snapshot               # release archives for every platform in dist/ (not published)
```

Everything is pure Go with `CGO_ENABLED=0`: no C compiler or system libraries are needed. CI installs the same versions from `mise.toml` and runs `mise run check` plus the race detector (see CI below).

## Releasing

Releases are built by [GoReleaser](https://goreleaser.com) (pinned in `mise.toml`, config in `.goreleaser.yaml`). To publish one, either:

- **One click:** on GitHub go to **Actions → release → Run workflow**, enter a version such as `0.2.0`, and run it from `main`; or
- **By tag:** `git tag v0.2.0 && git push origin v0.2.0`.

The `release` workflow first runs the full checks on **Linux, macOS and Windows**. Only if all three pass does it create the tag (for the button) and publish: binaries for Linux/macOS/Windows on amd64 and arm64 with the version stamped in (`filecompare --version`), `.tar.gz` archives (`.zip` for Windows), checksums, and a changelog of the merged pull requests.

## CI

To save GitHub Actions minutes, pull requests and pushes to `main` run the checks on **Linux only**, plus a snapshot release build. macOS and Windows run before every release, and on demand via **Actions → tests → Run workflow**. Pull requests are merged once Linux CI is green.
