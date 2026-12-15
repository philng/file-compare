# filecompare guide

The full reference: every key, option and rule. For installing and a quick start, see the [README](../README.md).

## The app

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

5. **Encode from the app.** On the preview, `e` opens the encode screen. It lists what will be encoded and skipped. `p` switches between the small and strict presets, `s` turns the quality search on or off, `+`/`-` adjusts the VMAF target (or the CRF when the search is off), and `b` toggles batching, and `t` compares the presets (below). `enter` starts. While it runs you see each CRF the search tried and what it is doing right now (encoding or scoring a sample) with its own bar, then a bar for the encode; the overall bar covers both and shows the time left. `esc` stops safely. It skips files predicted to lose the comparison at the threshold you set on the setup screen. When it's done, the encode report is written into New and `enter` takes you to the comparison. Your choices are remembered.

## The command line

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

## Encoding to AV1

`filecompare encode` makes the New folder for you: it encodes every video in Original to AV1 with ffmpeg (SVT-AV1, 10-bit, MKV) and writes it to New under the same name and subfolder. Then compare as usual.

```sh
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep -n   # list what would be encoded
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep      # encode (Output is optional)
filecompare ~/Videos/original ~/Videos/av1 ~/Videos/keep             # then compare
```

**Quality is picked per file (target-quality search).** A few 20-second samples from across the file are encoded and scored against the original with [VMAF](https://github.com/Netflix/vmaf), a 0–100 measure of how close it looks. The tool finds the highest CRF (smallest file) that still reaches the target score, up to CRF 34, then encodes the whole file at that CRF. Grainy films get more bits, clean animation fewer. To turn the search off, give a fixed CRF: `--crf 30` (or `--target-vmaf 0`).

**The smallest file at the target, within a time budget.** VMAF 93 is a minimum, not something to trade away: the search goes for the highest CRF that still reaches it, and never settles below it.

- **Encode-time budget.** The first sample encode shows how long the whole file will take compared with its running time (encode time ÷ running time). The budget grows with the original's size, because a small file has little to save: 2× per GB (`--encode-ratio-per-gb`), at least 1× and at most 4× (6× on strict; `--max-encode-ratio`). So a 500 MB file may take as long as it runs, a 1 GB file twice that, and a file of 2 GB or more four times (a 2-hour film up to 8 hours). Past its budget, the file is searched and encoded 2 speed steps faster, up to speed 8. A slower speed always gives a smaller file at the same VMAF, so this picks the slowest speed that fits. `--encode-ratio-per-gb 0` uses the full `--max-encode-ratio` for every file, and `--max-encode-ratio 0` turns the budget off.
- **Close enough.** The search accepts a CRF that passes the target by less than 0.25 points (`--close-enough-vmaf`) instead of testing its neighbours, which saves a try per file at a cost of about 1% of size.
- **Faster scoring.** While searching, VMAF scores every 3rd frame, about three times as fast; the CRF it settles on is scored again on every frame, and that's the score reported (if it falls short there, the CRF steps down until it holds). Not every 2nd frame: SVT-AV1 codes even frames better more often, so every 2nd frame scores about half a point too high.
- **Settling lower (off by default).** `--max-vmaf-drop N` lets a file settle up to N points below the target while each point lost saves at least `--knee-percent` (10%) of the size. On typical AV1 encodes each point saves 15–25%, so this nearly always settles at the lowest point allowed.

The report and the summary say when a file was sped up (or settled below the target), and why.

**Files that would lose the comparison aren't encoded.** The samples predict the whole AV1 file (the video shrunk at the samples' ratio, audio and subtitles copied as they are). If that file would lose the comparison, meaning the original is within the threshold of it (15%, the same `--threshold` as comparing), the file is skipped as "not worth encoding" instead of spending hours on an encode that the comparison would throw away. Close calls, within 5 points of the threshold, are re-checked first: 3 more samples from other parts of the file are encoded and the prediction is redone, so one unlucky stretch of video can't cause a wrong skip. Clear losses are skipped straight away. `--always-encode` turns this off. With a fixed CRF there are no samples to predict from, so every file is encoded.

**Small and already-lean files aren't encoded either.** Before any samples, files under 50 MB (`--min-size-mb`) are skipped as not worth encoding: whatever they'd save is too little for the time. So are files whose bitrate is already low for their codec: below 0.05 bits per pixel per frame for H.264 (`--lean-bpp`), 0.03 for HEVC and VP9, 0.08 for MPEG-2. That's about 2.5 Mbit/s for 1080p24 H.264. The bitrate counts all of the file's streams, so it errs on the side of encoding. `0` turns either check off, and `--always-encode` turns off all three skips.

**Similar files are searched once.** Episodes of a season, or files from the same source, usually need the same CRF. Files with the same codec, resolution class (SD, 720p, 1080p, 1440p or 4K, either way up, so portrait and landscape, crops and letterboxed sizes go together), frame-rate family (23.976–30 or 50–60 fps), HDR, and bits per pixel within 30% of the group's first file form a group; a file between two groups joins the nearer one (or put an empty `.filecompare-batch` file in a folder to make everything under it one group). The first file gets the full search. Each later one encodes a single sample at the group's CRF and speed, and if that speed fits its own time budget and the score lands within 1 point above where the group settled it's used straight away (a file can't fall below the target this way unless its group settled below it too). If not, for example on a grainier episode, it searches around the group's CRF instead. When the group's first file couldn't reach the target at all, the others score one sample at the lowest CRF first, and are skipped the same way if it falls short there too. Every result is saved in `New/.filecompare-cache.json`, so a rerun doesn't search again unless the file or the settings changed. When only the settings changed (a new target, say), the scores the last search measured at the same speed guide the new one, so it usually lands in a try or two; the CRF it settles on is still encoded and scored again. `--batch=false` searches every file in full.

**How the score is kept honest.** VMAF averages hide bad moments, so the worst 5% of frames must also reach the target minus 5 (`--low-vmaf-margin`). 4K sources use the 4K VMAF model, and sources smaller than 1080p are upscaled to fit a 1920×1080 frame (1080×1920 for portrait) before scoring, the way you'd watch them; a letterboxed 1920×800 film already fills the width and isn't. Each sample's frame count is checked before scoring, because one dropped frame would wreck the comparison. When film-grain synthesis is on, the encode is scored without its synthetic grain: re-created grain never matches the original pixel for pixel, and VMAF would count it as damage.

**Film grain.** All presets use film-grain synthesis level 8. The source is not denoised first: the real grain is encoded as well as the bitrate allows, and a grain model measured from the source is added back on playback, restoring the grain the encode smoothed away. It keeps grainy films looking grainy, but it doesn't make them much smaller; grainy sources still take more bits than clean ones. `--film-grain N` sets another level, and `--film-grain keep` turns synthesis off and keeps the real grain, for films where grain is part of the look and synthesis doesn't copy it well. This gives bigger files. To set it for a folder, put `grain=12`, `grain=0` (e.g. for animation) or `grain=keep` in its `.filecompare-batch` file.

**Every encode is checked** before it gets its real name in New. It must be AV1, have the same number of audio and subtitle tracks as the original, and be the same length (within 2 seconds or 1%). Otherwise it's discarded and reported as failed, so a truncated file can never win a comparison by looking small. Sources that are already AV1 are skipped. HDR10 colour and mastering metadata are carried over. Dolby Vision profile 5 files are skipped, because they have no HDR10 fallback and would come out with wrong colours. For other Dolby Vision profiles, the Dolby Vision layer is dropped and the HDR10 base is kept, and this is noted.

**Two presets:**

| `--preset` | Speed | VMAF minimum | Time budget | Use it for |
| --- | --- | --- | --- | --- |
| `small` (default) | 4, or 6/8 past the budget | 93 | 2× per GB, 1×–4× | the smallest file that looks right |
| `strict` | 4, or 6/8 past the budget | 94 | 2× per GB, 1×–6× | more headroom on quality |

The speed doesn't change the quality, because the search reaches the target either way; a slower speed reaches it with a smaller file, which is why both presets start at 4 and only go faster when a file would take too long. (Until 0.4.1 there was a `fast` preset at speed 6; `--speed 6` does the same.) VMAF 93 is hard to tell from the original on a TV; strict, or a higher `--target-vmaf`, gives more headroom.

All presets use film grain 8 and also turn on SVT-AV1's variance boost, which gives flat and dark areas (skies, walls, night scenes) more bits so gradients don't band. VMAF barely notices banding, so the search alone wouldn't protect those scenes. It costs a few percent of size.

Not sure which to use? Try them on a few files that represent your library, such as a grainy film, a clean show and some animation:

```sh
filecompare compare-presets ~/Videos/original/film.mkv ~/Videos/original/show-s01e01.mkv
filecompare compare-presets ~/Videos/original      # or let it pick from each batch group
filecompare compare-presets --presets small,strict ~/Videos/original/film.mkv
```

It compares small and strict unless `--presets` names fewer (comma-separated, or `all`).

Given your Original folder, it sorts the videos into the same batch groups encode uses and tests a typical file of each group (the median size; `--per-group N` tests more). Then it also estimates the size and encode time of the whole folder for each preset, scaling each group from its tested files. In the app, press `t` on the encode screen: it shows the groups with their picks, and you can leave groups out (`space`), try another file of a group (`←`/`→`), and choose the presets with `1` and `2` (small, strict). When it's done, `1` or `2` takes you back to the encode screen with that preset chosen. The app saves the clips in `New/filecompare-clips/`, which comparing and encoding ignore.

It runs each preset's quality search on the same spread-out samples `encode` uses, timing the search's own encode at the CRF it chooses. The first search starts at a CRF that suits the video's size (20 up to 720p, 22 up to 1440p, 27 for 4K), and each later preset's starts at the previous one's answer, so each usually needs only three or four tries. While it runs it shows each CRF tried, what it is doing right now and the time left. It prints the CRF chosen, VMAF (mean and worst 5% of frames), the **estimated size and encode time for the whole file**, and a total per preset for all the files, so you know whether a batch is an overnight job or a weekend one. The size estimate replaces only the video at the samples' compression ratio, because audio and subtitles are copied. Expect estimates within about 10–20%. It takes a few minutes per file and writes nothing next to your videos.

It also saves the darkest and the busiest 10 seconds of each file into `filecompare-clips/` (change with `--clips DIR`), as the original and as each preset encodes them (a file under 15 seconds is saved whole), e.g. `film-dark-original.mkv`, `film-dark-small.mkv`, `film-dark-strict.mkv`. When one scene is both the darkest and the busiest, it's the hardest case anyway, so it's saved once as `film-dark+busy-…`. Those are the scenes where VMAF is least reliable: banding in dark gradients, and grain and fine texture in busy scenes. A minute on your TV tells you more than the score.

Any option overrides the preset, e.g. `--preset small --speed 5`. Audio, subtitles, chapters and HDR colour information are kept, and keyframes are placed every 10 seconds.

| Option | Meaning |
| --- | --- |
| `--preset NAME` | `small` (default) or `strict` |
| `--target-vmaf N` | VMAF score to reach (0 = off) |
| `--crf N` | fixed CRF for every file, turns the search off |
| `--speed N` | SVT-AV1 preset 0–13, lower is slower and smaller |
| `--film-grain N\|keep` | film-grain synthesis level 0–50, or keep the real grain |
| `--low-vmaf-margin N` | worst 5% of frames must reach target − N (default 5) |
| `--min-crf`, `--max-crf` | range the search may choose from (10–34: a file that would pass higher stops at 34) |
| `--samples N`, `--sample-seconds S` | how much is test-encoded per file (4 × 20 s) |
| `--batch=false` | search every file in full instead of reusing a group's CRF |
| `--threshold P` | the comparison's rule: skip files predicted to lose it (15) |
| `--max-encode-ratio R`, `--encode-ratio-per-gb G` | encode faster past G × the original's size in GB × the running time, at least 1× and at most R (4 or 6, 2; 0 = off / flat R) |
| `--close-enough-vmaf N` | accept a CRF that passes the target by less than N (0.25) |
| `--max-vmaf-drop N`, `--knee-percent P` | settle up to N points below the target while each point saves ≥ P% (off, 10) |
| `--min-size-mb N`, `--lean-bpp B` | skip files under N MB, or already below B bits per pixel (50, 0.05) |
| `--always-encode` | encode every file, even small, lean or predicted to lose |
| `--report-dir DIR` | where to write the encode report (default: New) |
| `--ffmpeg`, `--ffprobe` | which programs to run (see [Getting ffmpeg](#getting-ffmpeg)) |
| `-n`, `--dry-run`, `-q`, `--ext`, `--all-files` | as for comparing |

**Encode report.** Each run writes `filecompare-encode-<date>-<time>.html` and `.csv` into New, in the same dark style as the comparison report. At the top are totals: files encoded, not worth encoding, skipped and failed, size before and after, space saved and time taken. Below that, every file is listed with its CRF and how it was chosen (search, batch, narrowed, cache or fixed), its batch group, VMAF mean and worst 5%, film grain, speed, original and AV1 size (or the predicted size for skipped files), percent saved, encode time, and a note: why it was skipped or failed, or why it settled below the target or was sped up. Scans ignore these report files, even with `--all-files`.

It's safe to stop and restart. Each file is written under a hidden temporary name and only gets its real name when finished, `Ctrl+C` removes the half-written file, and a rerun skips everything already in New (or in Output, if you pass it).

### Getting ffmpeg

**It needs ffmpeg with SVT-AV1 and VMAF**, which many distribution builds lack. On Linux, Windows and macOS (x64 and ARM), one command gets a suitable one:

```sh
filecompare setup-ffmpeg            # download, check and install (roughly 100 MB)
filecompare setup-ffmpeg --status   # which ffmpeg will be used, and whether it can encode
filecompare setup-ffmpeg --remove   # delete it again
```

It downloads a static GPL build: on Linux and Windows the one from [BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds) that the project's own tests use, on macOS the signed one from [Martin Riedl](https://ffmpeg.martin-riedl.de/). It checks the SHA-256 against the one built into filecompare, and runs a short SVT-AV1 and VMAF test (both VMAF models encode uses) before using it. It goes into filecompare's data folder: `~/.local/share/filecompare/ffmpeg` on Linux (or `$XDG_DATA_HOME`), `~/Library/Application Support/filecompare/ffmpeg` on macOS, `%LOCALAPPDATA%\filecompare\ffmpeg` on Windows; `FILECOMPARE_DATA_DIR` moves it. Nothing is put on your `PATH` and no root or Homebrew is needed, so it suits Fedora Atomic and doesn't touch any ffmpeg you already have. It honours `HTTPS_PROXY`. For a machine without internet, download the files listed in its output elsewhere and run `filecompare setup-ffmpeg --from FILE` (once per file; macOS has two, ffmpeg.zip and ffprobe.zip); they're checked the same way. Upgrading filecompare may pin a newer build: run `setup-ffmpeg` again and the old one is replaced.

**In the app**, the encode screen (`e`) checks ffmpeg first. If it can't encode, the screen says why and offers to download filecompare's own copy with `d`, the same as `setup-ffmpeg`, then carries on.

**Which ffmpeg is used.** `--ffmpeg`/`--ffprobe` win when given. Otherwise filecompare uses the copy `setup-ffmpeg` installed, if there is one, and then `ffmpeg` and `ffprobe` on your `PATH`. Each encode log records which ffmpeg ran and its version.

If the ffmpeg found can't encode, the error says which one was used and what it lacks (the SVT-AV1 encoder, or the VMAF filter that the quality search needs; `--crf` works without VMAF), and how to get one.

## How files are matched

- Files pair up by **name and subfolder, ignoring the extension**, so `Original/Show/S01/ep1.mp4` pairs with `New/Show/S01/ep1.mkv`. The subfolders are recreated in Output.
- Only video files are compared. Subtitles, `.nfo` files and hidden files are ignored.
- An empty AV1 file counts as a failed encode, so the original is kept.
- If one folder has the same name twice, like `movie.mkv` and `movie.mp4`, that name is reported as an error and skipped.
- Folders that can't be read, and symlinked files, show up as warnings. They're never dropped silently.
- Running again is safe. Files moved by an earlier run are listed as "already in Output", and nothing in Output is overwritten.
- Only one run at a time works on a set of folders. While moving, a `.filecompare.lock` file sits in Original, New and Output, so a second run (say, one in the app and one over SSH) stops with a message saying which run holds them. A lock left by a crashed run on the same machine is cleared automatically; if one is left on a network share by another machine, delete the file.
- Before moving, it checks that Output's drive has room for everything that has to be copied there, and refuses to start if not. A dry run shows the space needed and free.
- If the machine crashes or loses power mid-move, the next run finishes it: a copy that was fully written and verified has its original removed, and a half-written copy is deleted and the file moved again. Nothing is removed unless its checksum still matches.

## The report

The HTML and CSV report lists:
- totals: pairs, AV1 files kept, originals kept, files missing on either side, errors, and space saved (in GB and %)
- every file, with its sizes, the percent saved and where it was moved

The log (`filecompare-report-<time>.jsonl`, one JSON record per line) has the detail: why each file was kept, every move (from where to where, renamed or copied and checksum-verified), and every error. It's also what lets a later run finish a move a crash interrupted.

Folders and options are remembered in `~/.config/filecompare/` (or your system's equivalent).
