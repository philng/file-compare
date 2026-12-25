# filecompare

Shrink a video library with AV1 without losing anything. `filecompare` encodes your videos to AV1, pairs each original with its re-encode, and keeps whichever is worth keeping. Then it tells you how much space you saved.

![Comparing folders and moving the winners](docs/images/compare.gif)

Runs on Linux, macOS and Windows, including headless servers over SSH. It's a single file. Encoding also needs ffmpeg, which filecompare downloads for itself with one command.

## Install

**With [mise](https://mise.jdx.dev)** (recommended; nothing is installed system-wide, which suits Fedora Atomic):

```sh
export MISE_GITHUB_TOKEN=$(gh auth token)   # the repo is private, so mise needs a GitHub token
mise use -g github:philng/file-compare      # latest release
filecompare --version
```

Put the `export` line in your shell profile so `mise upgrade` keeps working. Pin a version with `mise use -g github:philng/file-compare@0.2.0`.

**By hand:** download the archive for your system from [Releases](https://github.com/philng/file-compare/releases), unpack it, and put `filecompare` (`filecompare.exe` on Windows) on your `PATH`.

**For encoding** you also need ffmpeg with SVT-AV1 and VMAF. Run this once, on Linux, macOS or Windows:

```sh
filecompare setup-ffmpeg
```

It downloads a static ffmpeg (roughly 100 MB), checks it and keeps it in filecompare's own folder. It isn't put on your `PATH`, so any ffmpeg you already have is left alone. The app offers the same download (press `d`) if you open the encode screen without a suitable ffmpeg. `filecompare setup-ffmpeg --status` shows which ffmpeg will be used; see [getting ffmpeg](docs/guide.md#getting-ffmpeg) for more.

## Quick start

You need three folders: **Original** (your current videos), **New** (the AV1 versions) and **Output** (where the keepers go).

1. **Open the app** and pick the three folders, or press `ctrl+t` to pick only Original and have `<Original>-encoded` and `<Original>-merged` made beside it. `tab` completes a folder name, `→`/`←` open a folder or go up, `enter` chooses.

   ```sh
   filecompare
   ```

2. **Encode what's missing (optional).** If New is empty or incomplete, press `e` on the preview, then `enter`. Each original is encoded to AV1 into New, at the smallest size that still looks the same.

   ![The encode screen](docs/images/encode.png)

3. **Check the preview.** Every file is listed with both sizes, the compression and which copy will be kept.

   ![The preview](docs/images/preview.png)

4. **Dry run, then run.** Press `d` to write a report without moving anything. When it looks right, press `r` and confirm with `y`. The kept copy of each file moves into Output; the other copy stays where it was.

   ![Done](docs/images/done.png)

5. **Read the report** in Output (`filecompare-report-<time>.html`), then clear out the leftovers in Original and New yourself once you're happy.

Prefer the command line? The same steps without the app:

```sh
filecompare encode ~/Videos/Original ~/Videos/New               # encode to AV1 (add -n to just list)
filecompare queue add ~/Videos/More ~/Videos/More-av1           # or queue folders, then: filecompare queue run
filecompare ~/Videos/Original ~/Videos/New ~/Videos/Output -n   # dry run: report only
filecompare ~/Videos/Original ~/Videos/New ~/Videos/Output      # move the keepers
```

## Features

- **Keeps the right copy.** The AV1 file wins unless the original is at most 15% bigger (`--threshold`), in which case the original is kept, because the saving isn't worth a re-encode.
- **Matches by name, not extension.** `Show/S01/ep1.mp4` pairs with `Show/S01/ep1.mkv`, and subfolders are recreated in Output.
- **Never loses a file.** Nothing is deleted or overwritten. Moves across drives are checksum-verified before the original is removed, a crash mid-move is finished or rolled back on the next run, only one run at a time can touch a folder, and a run won't start if Output's drive is too full.
- **Encodes for quality, not a fixed setting.** `filecompare encode` test-encodes samples of each file and picks the smallest AV1 that still reaches a VMAF target (93 by default), with checks against bad frames, grain and truncated output, and scores every finished file on every 11th frame, redoing any that fall short at a lower CRF (and making the rest of a batch group's samples beat the target by the gap seen when it keeps happening). It never settles below the target, shows each search as a table of CRF, VMAF, predicted size and encode time, and gives each file the slowest speed that fits a time budget growing with its size (2.5× the running time, up to 4× from 2 GB). Small, already-lean files and files that wouldn't beat the original are skipped instead of wasting hours.
- **Know before you start.** `small` (the default: the smallest file at VMAF 93, at the slowest speed of 4, 6 or 8 that fits each file's time budget) or `strict` (VMAF 94). `filecompare encode --estimate` (or `t` on the encode screen) tests one typical file of each batch group and estimates the size and encoding time for the whole folder and for each file; `--clips` (`v`) also saves the darkest and busiest scenes, original and AV1, to watch on your TV.
- **Reports and logs.** Every run writes a dark-themed HTML report, a CSV and a log of every decision and move.
- **Pick the files.** Encode everything, or untick files on the encode screen (`space`), or name them with `--only` on the command line.
- **A queue of folders.** Line up whole folders to encode one after another, each with its own settings, from the app (`a`), the command line (`filecompare queue add`) or the dashboard, also while it runs. The queue is saved, so it carries on after you quit, reboot or lose an SSH connection. See the [guide](docs/guide.md#the-encoding-queue).
- **Pause and carry on.** Pause an encode after the file in progress (or at once, on Linux and macOS) from the app, a second terminal or the dashboard, with a desktop notification when it pauses. See the [guide](docs/guide.md#pausing).
- **Telemetry and a dashboard.** Every encode and estimate records what it did in New (`.filecompare-telemetry.jsonl`, raw JSON on your machine only), down to each sample's VMAF and size and the time spent on each step. `filecompare-dashboard.html` is built from it and shows where the time goes, how often a batch group's CRF holds, whether fewer samples would do, and how accurate the estimates and samples were. the app serves it while you encode (`d` opens it in your browser) and `filecompare dashboard --serve NEW` does the same from the command line, fresh from the log on every reload, and it splits by filecompare version so you can compare releases. See the [guide](docs/guide.md#encoding-to-av1).

The [guide](docs/guide.md) has every key, option and rule.

---

Working on the code? See [CONTRIBUTING.md](CONTRIBUTING.md).
