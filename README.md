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

Either way you get a report (`filecompare-report-<time>.html` and `.csv`) and a log (`.jsonl`) in the Output folder.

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
   | `e` | encode the originals that have no AV1 file yet (see below) |
   | `w` | show items that were skipped while scanning |
   | `esc` / `q` | change folders / quit |

3. **Watch it move.** On the same drive a move is instant. Across drives, each file is copied, the copy is read back and its checksum compared with the original's, and only then is the original removed from its folder, with progress bars showing how far along it is. `esc` cancels safely: a file part-way through stays in its folder.

4. **Read the results.** You see a summary, where the report was saved, and anything that needs a look. `enter` returns to the preview.

5. **Encode from the app.** On the preview, `e` opens the encode screen. It lists what will be encoded and skipped. `p` switches between the quality and compact presets, `s` turns the quality search on or off, `+`/`-` adjusts the VMAF target (or the CRF when the search is off), and `b` toggles batching, and `t` compares the presets (below). `enter` starts. While it runs you see each CRF the search tried, then a progress bar for the encode. `esc` stops safely. It skips files predicted to lose the comparison at the threshold you set on the setup screen. When it's done, the encode report is written into New and `enter` takes you to the comparison. Your choices are remembered.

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

### Encoding to AV1

`filecompare encode` makes the New folder for you: it encodes every video in Original to AV1 with ffmpeg (SVT-AV1, 10-bit, MKV) and writes it to New under the same name and subfolder. Then compare as usual.

```sh
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep -n   # list what would be encoded
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep      # encode (Output is optional)
filecompare ~/Videos/original ~/Videos/av1 ~/Videos/keep             # then compare
```

**Quality is picked per file (target-quality search).** A few 20-second samples from across the file are encoded and scored against the original with [VMAF](https://github.com/Netflix/vmaf), a 0–100 measure of how close it looks. The tool finds the highest CRF (smallest file) that still reaches the target score, then encodes the whole file at that CRF. Grainy films get more bits, clean animation fewer. To turn the search off, give a fixed CRF: `--crf 30` (or `--target-vmaf 0`).

**Files that would lose the comparison aren't encoded.** The samples predict the whole AV1 file (the video shrunk at the samples' ratio, audio and subtitles copied as they are). If that file would lose the comparison, meaning the original is within the threshold of it (15%, the same `--threshold` as comparing), the file is skipped as "not worth encoding" instead of spending hours on an encode that the comparison would throw away. Close calls, within 5 points of the threshold, are re-checked first: 3 more samples from other parts of the file are encoded and the prediction is redone, so one unlucky stretch of video can't cause a wrong skip. Clear losses are skipped straight away. `--always-encode` turns this off. With a fixed CRF there are no samples to predict from, so every file is encoded.

**Similar files are searched once.** Episodes of a season, or files from the same source, usually need the same CRF. Files with the same codec, resolution, frame rate, HDR and a similar bitrate form a group (or put an empty `.filecompare-batch` file in a folder to make everything under it one group). The first file gets the full search. Each later one encodes a single sample at the group's CRF, and if the score lands within 1 point above the target it's used straight away. If not, for example on a grainier episode, it searches around the group's CRF instead. Every result is saved in `New/.filecompare-cache.json`, so a rerun doesn't search again unless the file or the settings changed. `--batch=false` searches every file in full.

**How the score is kept honest.** VMAF averages hide bad moments, so the worst 5% of frames must also reach the target minus 5 (`--low-vmaf-margin`). 4K sources use the 4K VMAF model, and sources below 1080p are upscaled to 1080p before scoring, the way you'd watch them. Each sample's frame count is checked before scoring, because one dropped frame would wreck the comparison. When film-grain synthesis is on, the encode is scored without its synthetic grain: re-created grain never matches the original pixel for pixel, and VMAF would count it as damage.

**Film grain.** Both presets use film-grain synthesis level 8: grain is removed before encoding and re-created on playback, which saves a lot on grainy sources. `--film-grain N` sets another level, and `--film-grain keep` turns synthesis off and keeps the real grain, for films where grain is part of the look and synthesis doesn't copy it well. This gives bigger files. To set it for a folder, put `grain=12`, `grain=0` (e.g. for animation) or `grain=keep` in its `.filecompare-batch` file.

**Every encode is checked** before it gets its real name in New. It must be AV1, have the same number of audio and subtitle tracks as the original, and be the same length (within 2 seconds or 1%). Otherwise it's discarded and reported as failed, so a truncated file can never win a comparison by looking small. Sources that are already AV1 are skipped. HDR10 colour and mastering metadata are carried over. Dolby Vision profile 5 files are skipped, because they have no HDR10 fallback and would come out with wrong colours. For other Dolby Vision profiles, the Dolby Vision layer is dropped and the HDR10 base is kept, and this is noted.

**Two presets:**

| `--preset` | Speed | VMAF target | Film grain | Use it for |
| --- | --- | --- | --- | --- |
| `quality` (default) | 6 | 95 | 8 | faster runs with an extra quality margin |
| `compact` | 4 (about 2× slower) | 94 | 8 | smaller files, e.g. overnight batches |

Not sure which to use? Try both on a few files that represent your library, such as a grainy film, a clean show and some animation:

```sh
filecompare compare-presets ~/Videos/original/film.mkv ~/Videos/original/show-s01e01.mkv
filecompare compare-presets ~/Videos/original      # or let it pick from each batch group
```

Given your Original folder, it sorts the videos into the same batch groups encode uses and tests a typical file of each group (the median size; `--per-group N` tests more). Then it also estimates the size and encode time of the whole folder for each preset, scaling each group from its tested files. In the app, press `t` on the encode screen: it shows the groups with their picks, and you can leave groups out (`space`) or try another file of a group (`←`/`→`). When it's done, `1` or `2` takes you back to the encode screen with quality or compact chosen. The app saves the clips in `New/filecompare-clips/`, which comparing and encoding ignore.

It runs each preset's quality search on the same spread-out samples `encode` uses, then times an encode of those samples. It prints the CRF chosen, VMAF (mean and worst 5% of frames), the **estimated size and encode time for the whole file**, and a total per preset for all the files, so you know whether a batch is an overnight job or a weekend one. The size estimate replaces only the video at the samples' compression ratio, because audio and subtitles are copied. Expect estimates within about 10–20%. It takes a few minutes per file and writes nothing next to your videos.

It also saves the darkest and the busiest 10 seconds of each file into `filecompare-clips/` (change with `--clips DIR`), as the original and as each preset encodes them, e.g. `film-dark-original.mkv`, `film-dark-quality.mkv`, `film-dark-compact.mkv`. Those are the scenes where VMAF is least reliable: banding in dark gradients, and grain and fine texture in busy scenes. A minute on your TV tells you more than the score.

Any option overrides the preset, e.g. `--preset compact --speed 5`. Audio, subtitles, chapters and HDR colour information are kept, and keyframes are placed every 10 seconds.

| Option | Meaning |
| --- | --- |
| `--preset NAME` | `quality` or `compact` |
| `--target-vmaf N` | VMAF score to reach (0 = off) |
| `--crf N` | fixed CRF for every file, turns the search off |
| `--speed N` | SVT-AV1 preset 0–13, lower is slower and smaller |
| `--film-grain N\|keep` | film-grain synthesis level 0–50, or keep the real grain |
| `--low-vmaf-margin N` | worst 5% of frames must reach target − N (default 5) |
| `--min-crf`, `--max-crf` | range the search may choose from (10–55) |
| `--samples N`, `--sample-seconds S` | how much is test-encoded per file (4 × 20 s) |
| `--batch=false` | search every file in full instead of reusing a group's CRF |
| `--threshold P` | the comparison's rule: skip files predicted to lose it (15) |
| `--always-encode` | encode every file, even ones predicted to lose |
| `--report-dir DIR` | where to write the encode report (default: New) |
| `--ffmpeg`, `--ffprobe` | which programs to run |
| `-n`, `--dry-run`, `-q`, `--ext`, `--all-files` | as for comparing |

**Encode report.** Each run writes `filecompare-encode-<date>-<time>.html` and `.csv` into New, in the same dark style as the comparison report. At the top are totals: files encoded, not worth encoding, skipped and failed, size before and after, space saved and time taken. Below that, every file is listed with its CRF and how it was chosen (search, batch, narrowed, cache or fixed), its batch group, VMAF mean and worst 5%, film grain, original and AV1 size (or the predicted size for skipped files), percent saved, encode time, and the reason it was skipped or failed. Scans ignore these report files, even with `--all-files`.

It's safe to stop and restart. Each file is written under a hidden temporary name and only gets its real name when finished, `Ctrl+C` removes the half-written file, and a rerun skips everything already in New (or in Output, if you pass it).

**It needs ffmpeg with SVT-AV1 and VMAF.** Many distribution builds lack VMAF. The easiest way to get a suitable one on Linux or Windows is the static build the project itself uses: copy the `[tools."github:BtbN/FFmpeg-Builds"]` section of this repo's [`mise.toml`](mise.toml) into your global `~/.config/mise/config.toml` (under its `[tools]`), then run `mise install`. That puts a static `ffmpeg` and `ffprobe` on your `PATH` without touching the system.

On macOS, `brew install ffmpeg` includes both.

### How files are matched

- Files pair up by **name and subfolder, ignoring the extension**, so `Original/Show/S01/ep1.mp4` pairs with `New/Show/S01/ep1.mkv`. The subfolders are recreated in Output.
- Only video files are compared. Subtitles, `.nfo` files and hidden files are ignored.
- An empty AV1 file counts as a failed encode, so the original is kept.
- If one folder has the same name twice, like `movie.mkv` and `movie.mp4`, that name is reported as an error and skipped.
- Folders that can't be read, and symlinked files, show up as warnings. They're never dropped silently.
- Running again is safe. Files moved by an earlier run are listed as "already in Output", and nothing in Output is overwritten.
- Only one run at a time works on a set of folders. While moving, a `.filecompare.lock` file sits in Original, New and Output, so a second run (say, one in the app and one over SSH) stops with a message saying which run holds them. A lock left by a crashed run on the same machine is cleared automatically; if one is left on a network share by another machine, delete the file.
- Before moving, it checks that Output's drive has room for everything that has to be copied there, and refuses to start if not. A dry run shows the space needed and free.
- If the machine crashes or loses power mid-move, the next run finishes it: a copy that was fully written and verified has its original removed, and a half-written copy is deleted and the file moved again. Nothing is removed unless its checksum still matches.

### The report

The HTML and CSV report lists:
- totals: pairs, AV1 files kept, originals kept, files missing on either side, errors, and space saved (in GB and %)
- every file, with its sizes, the percent saved and where it was moved

The log (`filecompare-report-<time>.jsonl`, one JSON record per line) has the detail: why each file was kept, every move (from where to where, renamed or copied and checksum-verified), and every error. It's also what lets a later run finish a move a crash interrupted.

Folders and options are remembered in `~/.config/filecompare/` (or your system's equivalent).

---

Working on the code? See [CONTRIBUTING.md](CONTRIBUTING.md).
