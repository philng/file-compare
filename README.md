# filecompare

Re-encoded your videos to AV1? `filecompare` pairs each original with its re-encode and moves the one worth keeping into a new folder. Then it tells you how much space you saved.

- The **AV1 file is kept**, unless the original is at most **15% bigger**. In that case the original is kept, because the saving isn't worth the quality loss.
- **Winners are moved to a third Output folder; the other copy stays where it was.** Nothing is deleted outright, and nothing in Output is ever overwritten, so you can check the leftovers before clearing them out yourself.
- Works on Linux, macOS and Windows, including headless servers over SSH. It's one file with nothing else to install.

## Quick start

```sh
# 1. Install (see below for other ways)
export MISE_GITHUB_TOKEN=$(gh auth token)
mise use -g github:philng/file-compare

# 2. Open the app and pick your three folders
filecompare
```

Or skip the app and run it from the command line:

```sh
filecompare ~/Videos/original ~/Videos/av1 ~/Videos/keep --dry-run   # preview, moves nothing
filecompare ~/Videos/original ~/Videos/av1 ~/Videos/keep             # do it
```

Either way you get a report (`filecompare-report-<time>.html` and `.csv`) in the Output folder.

## Install

**With [mise](https://mise.jdx.dev)** (recommended; nothing is installed system-wide, which suits Fedora Atomic):

```sh
export MISE_GITHUB_TOKEN=$(gh auth token)     # the repo is private, so mise needs a GitHub token
mise use -g github:philng/file-compare        # latest version
filecompare --version
```

Add the `export` line to your shell profile so `mise upgrade` keeps working. To install a specific version, use `mise use -g github:philng/file-compare@0.1.0`.

**By hand:** download the archive for your system from the [Releases page](https://github.com/philng/file-compare/releases), unpack it, and put `filecompare` (`filecompare.exe` on Windows) somewhere on your `PATH`.

## How to use

### The app

Run `filecompare` with no arguments.

1. **Choose the folders:** Original, then New (your AV1 files), then Output. Type or paste a path, or browse:

   | Key | Does |
   | --- | --- |
   | `tab` | complete the folder name |
   | `↑` `↓` | highlight a subfolder |
   | `→` / `←` | open it / go up one folder |
   | `enter` | choose this folder |
   | `esc` | back a step |

   It remembers the folders you used last time.

2. **Check the preview.** Every file is listed with its original size, AV1 size, the percent saved, and which copy will be kept.

   | Key | Does |
   | --- | --- |
   | `d` | dry run: write the report, move nothing |
   | `r` | run: move the kept files to Output (asks first) |
   | `+` / `-` | change the 15% threshold |
   | `c` | also move originals that have no AV1 file |
   | `w` | show items that were skipped while scanning |
   | `esc` / `q` | change folders / quit |

3. **Watch it move.** On the same drive a move is instant. Across drives, each file is copied, its size is checked, and only then is it removed from its folder, with progress bars showing how far along it is. `esc` cancels safely: a file part-way through stays in its folder.

4. **Read the results.** You see a summary, where the report was saved, and anything that needs a look. `enter` returns to the preview.

### The command line

```sh
filecompare [options] ORIGINAL NEW OUTPUT
```

| Option | Meaning |
| --- | --- |
| `-n`, `--dry-run` | preview and write the report without moving anything |
| `-t`, `--threshold N` | keep the original if it is at most N% bigger than the AV1 file (default 15) |
| `--include-missing` | also move originals that have no AV1 file, so Output is a complete library |
| `--ext EXT` | only look at these extensions, e.g. `--ext mkv,mp4` |
| `--all-files` | look at every file, not just videos |
| `--report-dir DIR` | write the report somewhere other than Output |
| `-q`, `--quiet` | only print the summary |

Options can go before or after the folders. The exit code is `0` when everything is fine, `1` if any file had an error, and `2` for bad arguments.

### How files are matched

- Files pair up by **name and subfolder, ignoring the extension**, so `Original/Show/S01/ep1.mp4` pairs with `New/Show/S01/ep1.mkv`. The subfolders are recreated in Output.
- Only video files are compared. Subtitles, `.nfo` files and hidden files are ignored.
- An empty AV1 file counts as a failed encode, so the original is kept.
- If one folder has the same name twice, like `movie.mkv` and `movie.mp4`, that name is reported as an error and skipped.
- Folders that can't be read, and symlinked files, show up as warnings. They're never dropped silently.
- Running again is safe. Files moved by an earlier run are listed as "already in Output", and nothing in Output is overwritten.

### The report

The HTML and CSV report lists:
- totals: pairs, AV1 files kept, originals kept, files missing on either side, errors, and space saved (in GB and %)
- every file, with its sizes, the percent saved and where it was moved

Folders and options are remembered in `~/.config/filecompare/` (or your system's equivalent).

---

Working on the code? See [CONTRIBUTING.md](CONTRIBUTING.md).
