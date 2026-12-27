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
   | `ctrl+t` | on the Original step: choose only Original, or all three |

   It remembers the folders you used last time.

   **Only the Original folder.** Press `ctrl+t` on the first step to choose just the Original folder. The New and Output folders are then made beside it, named after it: choosing `/media/Movies` creates `/media/Movies-encoded` (New, for the AV1 copies) and `/media/Movies-merged` (Output, the kept files), and `enter` goes straight to the preview. The picker shows both paths before you choose. `ctrl+t` again goes back to choosing all three, and the app remembers which way you chose. Folders given on the command line always mean all three.

2. **Check the preview.** Every file is listed with which copy will be kept, its original size, its AV1 size, and how much smaller the AV1 is (Compression). The line below the table totals what the whole run saves.

   | Key | Does |
   | --- | --- |
   | `d` | dry run: write the report, move nothing |
   | `r` | run: move the kept files to Output (asks first) |
   | `s` | settings (below) |
   | `e` | encode the originals that have no AV1 file yet (see below) |
   | `w` | show items that were skipped while scanning |
   | `esc` / `q` | change folders / quit |

3. **Watch it move.** On the same drive a move is instant. Across drives, each file is copied, the copy is read back and its checksum compared with the original's, and only then is the original removed from its folder, with progress bars showing how far along it is. `esc` cancels safely: a file part-way through stays in its folder.

4. **Read the results.** You see a summary, where the report was saved, and anything that needs a look. `enter` returns to the preview.

5. **Encode from the app.** On the preview, `e` opens the encode screen. It lists what will be encoded and skipped, and the settings in use. `s` opens the settings, `t` estimates the whole folder's size and encoding time, and `v` adds clips to watch to that estimate (both below). `a` adds the folders to the [encoding queue](#the-encoding-queue) with the settings shown instead, and `u` shows the queue. `enter` starts. To encode only some files, untick the others: `↑`/`↓` (or `PgUp`/`PgDn`) moves through the list, `space` ticks or unticks a file and `c` ticks all or none. The estimate, the queue and the encode then use just the ticked files. The ticks are kept while the app is open and Original stays the same, so you can encode the same files again into another New folder with other settings. While it runs you see the search as a table, one row per CRF tried, and what it is doing right now (encoding or scoring a sample) with its own bar, then a bar for the encode; the overall bar covers both and shows the time left. `esc` (or `ctrl+c`) asks whether to stop, and `y` stops safely; any other key keeps it running, so a stray key can't end a long run. The report and run log say what stopped it. `p` pauses once the file in progress is done and `P` pauses at once (Linux and macOS); `p` again carries on (see [Pausing](#pausing)). It skips files predicted to lose the comparison at the threshold in the settings. When it's done, the encode report is written into New and `enter` takes you to the comparison.

6. **Settings.** `s` on the preview or the encode screen opens one page with every setting, so the other screens keep only actions. `↑`/`↓` picks a setting and `←`/`→` (or `+`/`-`, or `enter` for on/off) changes it, with a line under the list saying what it does. `d` resets the encode settings to the preset's, and `esc` goes back.

   | Setting | Default | Notes |
   | --- | --- | --- |
   | Threshold | 15% | keep the original if it's within this much of the AV1 size |
   | Originals with no AV1 | left in place | or moved too, so Output is a complete library |
   | Preset | small | small or strict; changing it resets the encode settings below to its own |
   | Quality search | on | off encodes every file at the fixed CRF |
   | VMAF target | 93 (94 on strict) | |
   | Worst 5% floor | target − 5 | |
   | CRF cap | 45 | the highest CRF the search may pick |
   | Fixed CRF | 30 | with the search off |
   | Time budget per GB, cap | 2× per GB, 4× (6× on strict) | see the encode-time budget below; 0 turns either off |
   | Speed | slowest of 4, 6, 8 that fits | or one speed, 0–13, for every file |
   | Film grain | 8 | 0–50, or keep the real grain; a folder's `.filecompare-batch` `grain=` still wins |
   | Temporal filtering | on | on or off; a folder's `.filecompare-batch` `temporal-filter=` still wins |
   | Batch similar files | on | |
   | Quality check | every 11th frame | 1 to 30, or off |

   Every change is saved at once. The command line starts from the same saved settings, and its flags override them (`--defaults` ignores them), so what you set in the app is what a script gets too. When a saved setting changes something, the command line says so.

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
| `--estimate`, `--clips` | in the dry run, estimate the whole folder from one file per batch group; also save clips to watch |
| `--report-dir DIR` | write the report somewhere other than Output |
| `--defaults` | ignore the threshold and include-missing saved in the app |
| `-q`, `--quiet` | only print the summary |

Originals that `filecompare encode` skipped as not worth encoding are moved to Output even without `--include-missing`: the encoder predicted the AV1 file and found the original wins, the same verdict the comparison would reach. The comparison reads that from New's telemetry log (the file's latest encode run), and moves the original only if it hasn't changed since and still wins at the comparison's threshold; the report says "Not worth encoding: AV1 predicted at about …". Other originals with no AV1 file stay where they are unless `--include-missing` is on.

The threshold and include-missing saved in the app's settings are used unless a flag gives them. Options can go before or after the folders. The exit code is `0` when everything is fine, `1` if any file had an error, and `2` for bad arguments.

## Encoding to AV1

`filecompare encode` makes the New folder for you: it encodes every video in Original to AV1 with ffmpeg (SVT-AV1, 10-bit, MKV) and writes it to New under the same name and subfolder. Then compare as usual.

```sh
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep -n   # list what would be encoded
filecompare encode ~/Videos/original ~/Videos/av1 ~/Videos/keep      # encode (Output is optional)
filecompare ~/Videos/original ~/Videos/av1 ~/Videos/keep             # then compare
```

**Quality is picked per file (target-quality search).** Two 10-second samples from across the file (2 × 10 s, at ⅓ and ⅔) are encoded and scored against the original with [VMAF](https://github.com/Netflix/vmaf), a 0–100 measure of how close it looks. The tool finds the highest CRF (smallest file) that still reaches the target score (CRF 10–55), then encodes the whole file at that CRF. Longer samples don't pin the file down better: in 0.4.13's telemetry two samples of a file disagreed about as much at 20 s as at 10 s (the scenes differ, not the lengths), and 10 s saves about a quarter of the search time. (Replaying real searches, 2 samples misjudged the whole file by no more than 3 or 4 did, while 1 was off by up to 1.4 VMAF.) With longer samples (`--sample-seconds`), a short file's samples are capped at 12% of its running time (`--max-sample-share`), down to 10 s each, so a file isn't searched on a large part of itself. Only a file the samples would cover half of (under 40 s with the default 2 × 10 s) is searched whole, and its search's encode becomes the file. Long files get more samples, one per 8 minutes of running time (`--sample-every`), up to 6, spread evenly: 3 from 16 minutes, 4 from 24, 6 from 40. Two 10-second samples are about 1% of a 40-minute file, and in 0.4.18's telemetry 2 of 4 such files fell short in the quality check (one by 2.7 points), each redo taking 75–90 minutes, while a sample takes about 20 s to encode. Grainy films get more bits, clean animation fewer. To turn the search off, give a fixed CRF: `--crf 30` (or `--target-vmaf 0`).

**The smallest file at the target.** VMAF 93 is a minimum, not something to trade away: the search goes for the smallest file that still reaches it (the highest passing CRF), and never settles below it. Each file is encoded at the slowest speed that fits its time budget (below): 4, 6 or 8. A slower speed gives a smaller file at the same VMAF but takes longer, so a file with time to spare uses it to get smaller. `--speed N` puts every file at one speed instead.

- **Encode-time budget.** Each sample encode shows how long the whole file will take compared with its running time (encode time ÷ running time). Each file gets a budget that grows with its size, because a small file has little to save: 2× per GB (`--encode-ratio-per-gb`), at least 2.5× and at most 4× (6× on strict; `--max-encode-ratio`). So files up to 1.25 GB are budgeted 2.5× their running time (a 2-hour film up to 5 hours), a 1.5 GB file 3×, and a file of 2 GB or more 4× (up to 8 hours for 2 hours). The search starts at speed 4, the slowest. If the CRF it finds would go over the budget at 4, it searches again at speed 6 from that CRF (straight away when the first try is far over), then 8, and a file still over at 8 is flagged. The table's speed column shows which speed each try used, a ↳ line explains each change of speed, and a note says why a file went faster ("speed 6: speed 4 would take about 3.4× the running time (budget 2.5×)"). Once a few files have been timed, later files start at the speed they're predicted to fit. `--encode-ratio-per-gb 0` uses the full `--max-encode-ratio` for every file, and `--max-encode-ratio 0` keeps every file at speed 4.
- **Aiming high in the range.** Any try that reaches the target passes (93 or better), but the search aims its guesses 0.3 above it (`--search-aim`): at 93.3, in the upper part of the close-enough range. Samples tend to rate a file slightly higher than the whole of it scores, so landing higher leaves room for that in the quality check. `--search-aim 0` aims at the target itself.
- **A look at the start.** Besides the samples spread through the file, each sampled file also gets 10 s from its very start (`--start-sample`). In 0.4.13's telemetry the whole file's worst stretch was in its first or last 15 s for 8 of 17 redone files, where the samples never looked, and the busiest stretches (by bitrate) didn't predict the worst ones. The start sample counts for its own share of the file: 10 s of a 5-minute clip weighs 3%, so a poor start shows in the worst 5% without dragging the mean, and its size is left out of the predicted size. Clips from 90 seconds up keep it: 0.4.25 left it out under 5 minutes, which made their searches about a minute shorter, but in 0.4.26's telemetry redos rose from 1 in 42 clips to 6 in 36, costing twice the time saved, and 5 of the 6 were weakest in their first 30 s. `--start-sample-min M` still leaves it out of files under M minutes. `--start-sample 0` turns it off.
- **One sample for short clips.** Clips under 90 seconds (`--short-clip`) are searched on one 10-second sample from the middle, with no start sample. Three samples are 30 seconds, so each try used to encode most of such a clip: in 0.4.28's telemetry, on clips with a median of 45 seconds, searching took 61% of the time. The middle 10 seconds missed the whole clip's score by about ±0.3 VMAF at 20–40 seconds and ±0.5 at 40–90, so that sample must beat the target by 0.3 (`--short-clip-margin`), and the quality check still scores the whole clip. One sample also predicts the size less well, so predictions within 15 points of the comparison's threshold, not 5, are re-checked with more samples before a clip is skipped. Clips under 20 seconds are tested whole: the try that passes becomes the file, so the search stops at one up to 2 points over the target (`--close-enough-whole`) unless its size is near losing the comparison. `--short-clip 0` treats short clips like other files.
- **Samples that disagree must do better.** The samples' mean must beat the target by 0.3 times how far apart the samples' own means are (`--spread-margin`). Two samples that score 93.2 and 94.8 at a CRF may well have missed a stretch that scores lower still, so they must reach 93.48, not 93; two that agree need little more than the target. In 0.4.13's telemetry, the samples were right on average but off by about ±0.5 either way, more for files whose samples disagreed, and this halved the files whose whole-file mean fell short (11 of 62 to about 6, simulated) for about 2.4% more size. With more than two samples the spread is scaled to two samples' worth (by how much wider the range of n samples is expected to be: 6 samples' range counts 45%, 4 samples' 55%), since more samples spread wider for the same file: in 0.4.22's telemetry a 6-sample 4K file missed its unscaled bar by 0.23 and settled 3 CRF lower, about 15% bigger, nearly 2 points over its target. `--spread-margin 0` turns it off.
- **A weak start raises the bar.** When the start sample scores below the other samples, their mean must beat the target by half of how far it trails them (`--start-margin`, 0.5× by default). If the other samples score 93.4 at a CRF and the start sample 91.4, the mean must reach 94, not 93. A start that scores as well or better changes nothing. In 0.4.16's telemetry the start sample trailed the others on all 3 of 15 files that needed a redo and on none of the rest (one by 0.08), and a margin of 1× would have held both files that fell short on the mean the first time, for a CRF about 4 lower on one of them. That was the default until 0.4.32. Over 772 later files the whole file came out only about 0.4 lower per point the start trailed, and files whose start trailed by more than a point landed at a median of 95.2 for a target of 93. Replaying them, 0.5× makes the encodes about 5% smaller in all, for an estimated 18 redos instead of 11. The search's result line says when it kicked in ("the target plus 0.5 × the 2.00 the start sample trails them by"). `--start-margin 0` turns it off. When the samples reach the target but no CRF in range reaches the raised bar, the file is searched for the target itself instead of being skipped; a ↳ line and the file's note say so, and the quality check still judges the whole file. (Until 0.4.32 it was skipped as "not reached".) The same goes for a file that only the raised bar makes too big to be worth encoding: before skipping it, the search tries the target itself, and encodes it if that is small enough.
- **The bar rises by at most 1 point.** Together, samples that disagree and a weak start raise it by no more than `--max-raise` (1), so to 94 for a target of 93. Without a limit the two added up: one file's bar rose by 2.7 points and it finished at 96.2. Replayed on 945 files, the limit leaves 43 files above 95 instead of 73 and makes the encodes about 2% smaller, for an estimated 29 redos instead of 23. The search's result line says "limited to 1" when it applies. `--max-raise 0` takes the limit off.
- **Close enough.** The search stops at the first CRF that passes the target by at most 0.5 points (`--close-enough-vmaf`), on the mean or the worst 5%, whichever is tighter, instead of testing higher CRFs for a file a couple of percent smaller: a pick between 93 and 93.5. It also stops at a passing CRF whose worst 5% is already within 1.5 of its floor (89.5 or below for the 88 floor; `--close-enough-low`), however high the mean: pushing the CRF higher would cost the worst frames more for a slightly smaller file. That saves a try or two per file.
- **Skipping the last test.** Once the scores so far place the pick within 2 CRFs of one already tried (`--land-within`), the search takes it without encoding the samples there: the last try mostly confirmed what the others said. It takes the highest CRF predicted to beat the target by at least half of `--search-aim`. In 0.4.27's telemetry such a prediction was off by about ±0.2 VMAF two CRFs away, while the samples miss the whole file by about ±0.7 anyway, and skipping the try saves an estimated quarter of the search. The quality check still scores the whole file. The pick's row then says "predicted from the CRFs tried", and the file's telemetry has `landed`. The pick is still tested on a file whose predicted size is near losing the comparison, on a redo that searches again, and with `--rescore-pick`. `--land-within 0` always tests it.
- **Faster scoring.** While searching, VMAF scores every 3rd frame, about three times as fast, and that's the score reported. Not every 2nd frame: SVT-AV1 codes even frames better more often, so every 2nd frame scores about half a point too high. The pick used to be scored again on every frame; in 0.4.13's telemetry that moved its score by ±0.04 on average and changed the verdict for 3 of 80 picks, and the quality check scores the whole file anyway, so it is off by default (`--rescore-pick` turns it back on).
- **Stopping early.** A CRF that falls short of the target, with samples that already predict a file that would clearly lose the comparison (below), ends the search: a lower CRF only makes a bigger file, so the file will be skipped whatever the search finds.

**The search is shown as a table.** For each file, one row per CRF tried:

```
  CRF  speed    VMAF  worst 5%        size  size %    time  time/run  result
   22      4   95.29     92.10     1.18 GB     70%   8h24m      4.2×  ✓ pass      start (suits 1080p)
   34      4   91.80     86.40   610.10 MB     36%   8h06m      4.0×  ✗ both low  all passed so far: aiming higher, for a fail (+2.29 from the target at CRF 22)
   30      4   93.40     90.02   775.40 MB     46%   8h12m      4.1×  ✓ pass      interpolated between CRF 22 ✓ and 34 ✗
  ↳ speed 4 → 6: CRF 30 would take about 4.1× the running time at speed 4, over the 3.38× budget; searching again from CRF 30
   30      6   93.31     89.95   812.40 MB     48%   4h06m      2.1×  ✓ pass      start at speed 6, from the CRF found at 4
   31      6   92.90     89.40   780.00 MB     46%   4h02m      2.0×  ✗ VMAF low  all passed so far: aiming higher, for a fail (+0.31 from the target at CRF 30)
   30      6   93.31     89.95   812.40 MB     48%   4h06m      2.1×  ✓ pass      the pick, scored again on every frame
→  30      6   93.31     89.95   812.40 MB     48%   4h06m      2.1×  ✓ pass      highest CRF reaching VMAF 93, worst 5% ≥ 88; speed 6: speed 4 would take about 4.1× the running time (budget 3.38×)
```

Each row ends with why the search tried that CRF: the start (a CRF that suits the video's size, or the median CRF its batch group landed on), a line drawn through the scores so far, a halving step when guesses keep landing on one side, or one CRF lower when the pick falls short on every frame. A line starting with ↳ is a turn the search took between tries: a change of speed and why, a result reused from the cache, a stop because the file would lose the comparison. So the table shows how the search got to its pick, not just the pick.

VMAF is the mean and the worst 5% of frames; size is predicted for the whole file, and size % is of the original's size; time is the predicted encode time for the whole file, and time/run is that time divided by the running time. The result says whether that CRF passed: "✓ pass" when the mean reaches the target and the worst 5% reaches the target minus 5, else "✗" and what fell short ("VMAF low", "5% low" or "both low"); on a terminal it's green or red, and so is the score that fell short. The row "the pick, scored again on every frame" is just that, and the → row is the pick, with why it was chosen (or why the file is skipped, and any time-budget flag). Every run that searches also writes these tables, with each file's result, to `filecompare-search-<date>-<time>.log` beside the reports.

**Files that would lose the comparison aren't encoded.** The samples predict the whole AV1 file (the video shrunk at the samples' ratio, audio and subtitles copied as they are). If that file would lose the comparison, meaning the original is within the threshold of it (15%, the same `--threshold` as comparing), the file is skipped as "not worth encoding" instead of spending hours on an encode that the comparison would throw away. Close calls, within 5 points of the threshold, are re-checked first: 3 more samples from other parts of the file are encoded and the prediction is redone, so one unlucky stretch of video can't cause a wrong skip. Clear losses are skipped straight away. `--always-encode` turns this off. With a fixed CRF there are no samples to predict from, so every file is encoded.

**Already-lean files aren't encoded either.** Before any samples, files whose bitrate is already low for their codec are skipped as not worth encoding: below 0.05 bits per pixel per frame for H.264 (`--lean-bpp`), 0.03 for HEVC and VP9, 0.08 for MPEG-2. That's about 2.5 Mbit/s for 1080p24 H.264. Above 1080p the cutoff is lower, by the square root of how many more pixels the picture has, since bigger pictures need fewer bits per pixel: half for 4K (0.025 for H.264, about 6 Mbit/s at 4K30) and three quarters for 1440p. The bitrate counts all of the file's streams, so it errs on the side of encoding. Small files are encoded like any other; `--min-size-mb N` skips files under N MB if you'd rather not spend the time on them. `0` turns either check off, and `--always-encode` turns off all three skips.

**Similar files start where their group landed.** Episodes of a season, or files from the same source, usually need about the same CRF. Files with the same codec, resolution class (SD, 720p, 1080p, 1440p or 4K, either way up, so portrait and landscape, crops and letterboxed sizes go together), frame-rate family (23.976–30 or 50–60 fps), HDR, and bits per pixel within 30% of the group's first file form a group; a file between two groups joins the nearer one (or put an empty `.filecompare-batch` file in a folder to make everything under it one group). The first file's search starts at a CRF that suits the video's resolution class, portrait or landscape, near where files of that class settled in the telemetry up to 0.4.27: 24 for SD, 32 for 720p, 37 for 1080p, 38 for 1440p and 45 for 4K. (Until 0.4.28 it went by width alone, at 20 to 27, and 1080p files that started at 20 or 22 ended at a median of 36–41.) Each later file gets the same full search on its own samples, but starting at the median CRF of the group's files so far (including files finished by earlier runs, so a restart keeps it; after a change of settings, the group's CRFs under the old settings are the start until a file settles under the new ones), so it usually lands in a try or two, one unusual episode doesn't throw off the next one's start, and a grainier episode still finds its own CRF. Every result is saved in `New/.filecompare-cache.json`, so a rerun doesn't search again unless the file or the settings changed; a file skipped because it would lose is searched again when it might no longer lose (a looser threshold, say). Every CRF a search measures is saved there too (its scores, sizes and encode time, at its speed), so when only the search settings change (the target, the worst-5% floor, the CRF range, the time budget, the close-enough margin), the new search picks from those measurements and encodes only the CRFs it doesn't have yet; the table marks those rows "measured earlier". Changing what a sample encode measures (film grain, the keyframe interval, the samples) starts afresh. `--batch=false` starts every search at the size-based CRF.

**How the score is kept honest.** VMAF averages hide bad moments, so the worst 5% of frames must also reach the target minus 5 (`--low-vmaf-margin`). 4K sources (longer side over 2560, portrait or landscape) use the 4K VMAF model, which assumes a big TV seen from a distance and forgives more, so they aim 2 points higher (95 for a target of 93; `--4k-target-plus`) and are encoded without temporal filtering (below): in 0.4.18 a sharp 4K file passed at CRF 51, 91% smaller, with its worst stretches at 84–87, and the loss showed up close. and sources smaller than 1080p are upscaled to fit a 1920×1080 frame (1080×1920 for portrait) before scoring, the way you'd watch them; a letterboxed 1920×800 film already fills the width and isn't. Each sample's frame count is checked before scoring, because one dropped frame would wreck the comparison. When film-grain synthesis is on, the encode is scored without its synthetic grain: re-created grain never matches the original pixel for pixel, and VMAF would count it as damage.

**Film grain.** All presets use film-grain synthesis level 8. The source is not denoised first: the real grain is encoded as well as the bitrate allows, and a grain model measured from the source is added back on playback, restoring the grain the encode smoothed away. It keeps grainy films looking grainy, but it doesn't make them much smaller; grainy sources still take more bits than clean ones. `--film-grain N` sets another level, and `--film-grain keep` turns synthesis off and keeps the real grain, for films where grain is part of the look and synthesis doesn't copy it well. This gives bigger files. To set it for a folder, put `grain=12`, `grain=0` (e.g. for animation) or `grain=keep` in its `.filecompare-batch` file.

**Every encode is checked** before it gets its real name in New. It must be AV1, have the same number of audio and subtitle tracks as the original, and be the same length (within 2 seconds or 1%). Otherwise it's discarded and reported as failed, so a truncated file can never win a comparison by looking small. Sources that are already AV1 are skipped. HDR10 colour and mastering metadata are carried over. Dolby Vision profile 5 files are skipped, because they have no HDR10 fallback and would come out with wrong colours. For other Dolby Vision profiles, the Dolby Vision layer is dropped and the HDR10 base is kept, and this is noted.

**The whole file is scored after encoding.** The search only scores samples, so once a file is encoded (and passes the checks above), it is scored against the original on every 11th frame of the whole film (an odd step, so it sees every kind of frame the encoder makes), with the same VMAF model, upscaling and grain handling as the search. It still decodes every frame of both files, so expect it to add roughly a tenth to a file's encode time at speed 4 (more at 6 or 8); scoring every frame would take several times as long and gives nearly the same mean and worst 5%. A file whose mean comes in under the target, or whose worst 5% falls short of the target minus 5, is redone at a lower CRF and encoded again. **The first redo steps down without searching:** the first search measured the samples at the CRF that fell short and at others nearby, so they show how much a CRF lower gains (on the mean and the worst 5%), and the redo goes down far enough to make up what the whole file missed by, plus 0.1, at least 1 CRF ("stepped 2 lower, by the samples' scores at CRF 42 and 45 (0.38 VMAF per CRF…)" in its note). The quality check still scores the result. In 0.4.27's telemetry the redo searches took 25 of the 62 minutes redos cost, and the step picks the CRF they found for all 6 files. It searches instead when the miss would take more than 4 CRFs (the samples are far off), when the samples barely change with the CRF, when the file's CRF came from the cache, and for a second redo (`--redo-step=false` always searches). The search: the samples overrated it, most often because they missed its hardest stretch (often the first or last seconds, which the samples never cover), so the redo adds a sample at each of the 2 stretches the check found worst that no sample covered. Those count for their own few seconds of the file, not for a third of it. The CRF that fell short is scored on all the samples first, and they must then beat the target by whatever gap is left between their scores and the whole file's (and 0.1), on the mean and the worst 5% each. The redo finds the highest CRF that reaches that, without stopping early at a close-enough pass, so a jump down doesn't settle several CRFs lower than needed. A file sampled whole gets no extra samples; its samples must beat the target by the whole gap. A lower CRF makes a bigger file, so the redo's CRF predicts the file's size again: if it would now lose the comparison, the file is skipped as not worth encoding ("Not worth encoding at CRF 27…" in its note) instead of encoded again for the comparison to throw away, and the original stays. The worst 5% the redo tracks is halfway between the samples' pooled worst 5% and the extra samples' own: the whole file's worst 5% is mostly frames like those stretches, so it gains from a lower CRF faster than the pooled figure, where they weigh only their few seconds. Holding the pooled figure's gap fixed overshot: in 0.4.18's telemetry one file went from CRF 43 to 30 and came out 3.3 over the floor; following the hard stretches halfway it would have stopped at about 37. A file that falls only just short isn't redone: when it missed by at most 0.25 on the mean and 1 on the worst 5%, it's kept and its note says "accepted as a near miss", since a redo would cost at least that encode again for a difference nobody sees (`--near-miss-vmaf`, `--near-miss-low`; `--near-miss-minutes 30` limits it to encodes that took 30 minutes or more, as before 0.4.28). In 0.4.27's telemetry 6 of 32 short phone clips were redone, 62 of 318 minutes, and 4 of them had missed by at most 0.16. That's up to 2 redos; each shows in the search table (a ↳ line saying what fell short and what the samples now need) and in the file's note ("Redo 1: CRF 30 scored VMAF 92.40…"), and the summary counts them ("Redone"). A file still short after that, or with no lower CRF left to try, is kept but flagged: in the summary ("Short in check"), in its result line, and in its own section of the report. Those are the files worth a look on your TV.

**VMAF v1 can be recorded beside it.** With `--check-v1`, or "Also score VMAF v1" in the settings (`s`), the same check also scores those frames with [VMAF v1](https://github.com/Netflix/vmaf/blob/master/resource/doc/models_v1.md), Netflix's 2026 version, which also looks at banding and colour. Nothing is decided on it: the search, the redos and the flags all use the target's own VMAF. The two scales differ and don't convert, so this collects what your target is worth on v1 for your own videos; the dashboard sums it up, and the report's CSV (`check_vmaf_v1`, `check_vmaf_v1_worst_5_percent`) and the telemetry have each file's scores. Both scores come from one pass, which makes the check an estimated 12-20% slower, so it is off by default. 4K files use v1's 4K model and files from 48 fps its high-frame-rate ones. HDR files aren't scored with v1, and with an ffmpeg that lacks the v1 models (before libvmaf 3.2) the check runs without it.

**A batch group that keeps falling short raises the bar.** Once 2 of a group's last 4 checked files fell short on their first encode, the samples of the group's later files must beat the target by the largest gap seen between those files' samples and their whole file, plus 0.1 (on the worst 5% the same). For example, two misses where the samples overrated the file by 0.37 and 0.2 mean the samples must now reach 93.47 for a target of 93. Each file still searches its own CRF, so a file that compresses well can still go high, and the next episodes don't each need a redo. If no CRF in range reaches that bar, the file is searched for the target itself. The quality check still judges the target. A ↳ line says when that kicks in. `--check-every 1` scores every frame, and `--check-every 0` turns the check off. With a fixed CRF there's no target to check against, so it doesn't run.

**Two presets:**

| `--preset` | Speed | VMAF minimum | Time budget | Use it for |
| --- | --- | --- | --- | --- |
| `small` (default) | slowest of 4, 6, 8 that fits the budget | 93 | 2× per GB, 2.5×–4× | the smallest file that looks right |
| `strict` | slowest of 4, 6, 8 that fits the budget | 94 | 2× per GB, 2.5×–6× | more headroom on quality |

The speed doesn't change the quality, because the search reaches the target either way; a slower speed reaches it with a smaller file (speed 4 is a few percent smaller than 6, at about twice the time), which is why each file gets the slowest speed its budget allows. (Until 0.4.1 there was a `fast` preset at speed 6; `--speed 6` pins every file there.) VMAF 93 is hard to tell from the original on a TV; strict, or a higher `--target-vmaf`, gives more headroom.

All presets use film grain 8 and also turn on SVT-AV1's variance boost, which gives flat and dark areas (skies, walls, night scenes) more bits so gradients don't band. VMAF barely notices banding, so the search alone wouldn't protect those scenes. It costs a few percent of size.

**Temporal filtering** is on by default. SVT-AV1 blends neighbouring frames into its reference frames, which cleans up noise and grain and gives smaller files, but it also smooths fine texture such as skin, fabric and hair, and VMAF barely notices the loss. That matters most for high-quality sources, so turn it off for those: `--temporal-filter=false`, the Temporal filtering setting in the app, or `temporal-filter=off` in a folder's `.filecompare-batch` file (and `temporal-filter=on` to turn it back on for a subfolder). Off costs a little size at the same VMAF. It's off by default for 4K sources, where fine texture is what the resolution is for (`--4k-temporal-filter` keeps it on; a folder's `temporal-filter=` setting still wins). `--film-grain keep` always turns it off.

**Estimate the whole folder first.** Add `--estimate` to the dry run to see what a run would save and how long it would take:

```sh
filecompare encode ~/Videos/original ~/Videos/av1 --estimate          # implies -n
filecompare encode ~/Videos/original ~/Videos/av1 --estimate --clips  # also save clips to watch
filecompare encode ~/Videos/original ~/Videos/av1 --preset strict --estimate
```

It sorts the files into batch groups and runs the quality search on a typical file of each group (the median size), showing each search table, headed by what it found about the tested file (codec, size, frame rate, HDR, bitrate, bits per pixel, running time). Then it scales each group from its tested file and prints the whole folder (how many files would be encoded, their size before and after, the hours of encoding, and how many would be skipped), followed by a table of the tested files in the same columns as the search table, with the file name last and any note after it. Then comes **each file** it would encode, with its own estimated encoding time and AV1 size: the time is the file's running time and resolution at the measured speed cost of its group's speed (not counting its search), and shows `–` until an encode at that speed has been measured. In the app the same times appear in the encode list beside each file after `t`, and beside the file in progress while it encodes. On a terminal the tables are coloured by column (`NO_COLOR=1` turns that off). Expect it to be within about 10–20%. The searches are saved in the cache, so the encode that follows doesn't repeat them.

Estimates are cheap to repeat with other settings: the CRFs measured before are reused (see the cache above), and only missing ones are encoded. After the table, the estimate shows:

- **Other targets**: the folder's size at the target ±0.5 and ±1 (same worst-5% margin), worked out from the measurements so far without encoding anything. A row says when a group wasn't measured high enough for that target, or when it could be smaller because the CRFs above weren't tried.
- **Compared with the last estimate**: the settings before and now (when they differ), the size, time and file counts before → now, and each tested file whose CRF or speed changed. The last estimate is kept in the cache file. Nothing is encoded into New. In the app, press `t` on the encode screen.

`--clips` (`v` in the app) also saves the darkest and the busiest 10 seconds of each tested file into `New/filecompare-clips/`, as the original and as the AV1 encode (a file under 15 seconds is saved whole), e.g. `film-dark-original.mkv` and `film-dark-av1.mkv`. When one scene is both the darkest and the busiest, it's the hardest case anyway, so it's saved once as `film-dark+busy-…`. Those are the scenes where VMAF is least reliable: banding in dark gradients, and grain and fine texture in busy scenes. A minute on your TV tells you more than the score. Comparing and encoding ignore that folder.

Any option overrides the preset, e.g. `--preset small --speed 5`. The settings saved in the app are the starting point: the preset chosen there and every change from it. `--preset` with another preset starts from that preset's own values instead. Audio, subtitles, chapters and HDR colour information are kept, and keyframes are placed every 10 seconds. Every frame is kept with its own timestamp, so variable-frame-rate sources (phone and screen recordings) keep all their frames; until 0.4.28 ffmpeg could drop some of them, and the file failed with "frame counts differ".

| Option | Meaning |
| --- | --- |
| `--preset NAME` | `small` (default) or `strict` |
| `--target-vmaf N` | VMAF score to reach (0 = off) |
| `--crf N` | fixed CRF for every file, turns the search off |
| `--speed N` | SVT-AV1 preset 0–13 for every file, lower is slower and smaller (default: the slowest of 4, 6 and 8 that fits each file's budget) |
| `--film-grain N\|keep` | film-grain synthesis level 0–50, or keep the real grain |
| `--temporal-filter=false` | turn SVT-AV1's temporal filtering off: keeps more fine texture for a little more size (on by default) |
| `--low-vmaf-margin N` | worst 5% of frames must reach target − N (default 5) |
| `--min-crf`, `--max-crf` | range the search may choose from (10–55; SVT-AV1 goes up to 63) |
| `--samples N`, `--sample-seconds S` | how much is test-encoded per file (2 × 10 s) |
| `--4k-target-plus P`, `--4k-temporal-filter` | for 4K sources, aim P points higher (2) and keep temporal filtering on (off by default for 4K) |
| `--sample-every M` | give long files one sample per M minutes, up to 6 (8; 0 turns it off) |
| `--near-miss-vmaf D`, `--near-miss-low L`, `--near-miss-minutes M` | keep a file that falls short in the quality check by at most D on the mean and L on the worst 5%, when its encode took M minutes or more (0.25, 1, 0: every file; `--near-miss-vmaf 0` turns it off) |
| `--redo-step=false` | a first redo searches again instead of stepping down by the samples' scores |
| `--short-clip S` | search clips under S seconds on one sample from the middle, and under 20 s whole (90; 0 treats them like other files) |
| `--short-clip-margin M` | how far above the target that one sample must score (0.3) |
| `--close-enough-whole M` | `--close-enough-vmaf` for clips so short that each try encodes the whole clip (2; 0 uses the same) |
| `--land-within N` | pick a CRF without test-encoding it when it is within N of one already tried (2; 0 always tests the pick) |
| `--close-enough-low M` | also stop at a passing CRF whose worst 5% is within M of its floor (1.5; 0 turns it off) |
| `--start-sample S` | also sample S seconds at the start of each file, counted for its own share (10; 0 turns it off) |
| `--start-sample-min M` | leave the start sample out of files under M minutes (0: every file gets one) |
| `--spread-margin K` | make the samples' mean beat the target by K × how far apart the samples' own means are (0.3; 0 turns it off) |
| `--start-margin K` | make the samples' mean beat the target by K × how far the start sample's mean trails theirs (0.5; 0 turns it off) |
| `--max-raise P` | raise the bar by at most P points for those two margins together (1; 0: no limit) |
| `--search-aim M` | how far above the target the search aims its guesses (0.3; any CRF reaching the target still passes; 0 aims at the target itself) |
| `--max-sample-share F` | cap each file's samples at this share of its running time (0.12): shorter samples first, down to 10 s, then fewer, at least 2; 0 turns the cap off |
| `--batch=false` | start every search at the size-based CRF instead of the group's |
| `--threshold P` | the comparison's rule: skip files predicted to lose it (15) |
| `--max-encode-ratio R`, `--encode-ratio-per-gb G` | each file's time budget: G × the original's size in GB × the running time, at least 2.5× and at most R (4 or 6, 2; 0 = off / flat R) |
| `--check-v1` | have the check after each encode score VMAF v1 too, for comparison only (off) |
| `--check-every N` | after each encode, score the whole file on every Nth frame and flag it if it falls short (5; 1 = every frame, 0 = off) |
| `--close-enough-vmaf N` | stop at a CRF that passes the target by at most N (0.5) |
| `--min-size-mb N`, `--lean-bpp B` | skip files under N MB, or already below B bits per pixel (off, 0.05) |
| `--always-encode` | encode every file, even small, lean or predicted to lose |
| `--only NAME` | encode only this file, folder or pattern in Original (repeatable); see below |
| `--estimate`, `--clips` | in the dry run, estimate the whole folder from one file per batch group; also save clips to watch |
| `--report-dir DIR` | where to write the encode report (default: New; the telemetry and dashboard always stay in New) |
| `--defaults` | ignore the settings saved in the app (by default they're the starting point and flags override them) |
| `--ffmpeg`, `--ffprobe` | which programs to run (see [Getting ffmpeg](#getting-ffmpeg)) |
| `-n`, `--dry-run`, `-q`, `--ext`, `--all-files` | as for comparing |

**Encode report.** Each run writes `filecompare-encode-<date>-<time>.html` and `.csv` into New, in the same dark style as the comparison report. At the top are totals: files encoded, not worth encoding, skipped, failed and short in the quality check, size before and after, space saved and time taken. Below that, every file is listed with its CRF and how it was chosen (search, batch, cache or fixed), its batch group, VMAF mean and worst 5%, the whole-file check's mean and worst 5% ("Checked", red when short of the target), film grain, speed, original and AV1 size (or the predicted size for skipped files), percent saved, encode time, and a note: why it was skipped or failed, or why it was sped up or went over its time budget. Scans ignore these report files, even with `--all-files`.

**Telemetry and the dashboard.** Every encode and estimate appends what it did to `.filecompare-telemetry.jsonl` in New, beside the search cache. It's plain JSON, one record per line, kept on your machine, never sent anywhere and never rewritten, so it outlives cache resets. Each record has a `kind` and the filecompare `version` that wrote it; `run` and `file` records also carry the `machine`: its name, OS, CPU and thread count, and the ffmpeg and SVT-AV1 versions, so timings from another computer or after an upgrade aren't mixed up.

- `run`: one per encode or estimate, with its settings, how long it took, how it ended (`finished`, `cancelled` or `stopped`, and why) and its counts, including `skipped_before` (files skipped before it started, such as those already done on a restart) and `skip_reasons` (every skipped file, by reason).
- `file`: each file it handled. Included are the original (codec, resolution, HDR, length, size, pixel format and bit depth, frame rate, bitrate and bits per pixel, and `traits`: its detail, motion and noise, measured during the quality check), the outcome, and the CRF, speed and film grain with how the CRF was chosen. You also get what the samples predicted (VMAF, worst 5%, size, encode time) next to what the finished file came to (size, and the quality check's whole-file VMAF and worst 5%, with `--check-v1` its VMAF v1 scores as `check_vmaf_v1`, `check_low_vmaf_v1` and `check_v1_model`, and `check_spread`: its 1st percentile, worst frame and median, and its worst 2-second stretches, each marked with whether a sample covered it; plus a profile of the whole file in 10-second windows, `profile_vmaf`, `profile_low` (worst 5%) and `profile_frames` (frames scored), and `sample_spans`, where the samples sat, so other sample counts and spots can be replayed against the whole file without encoding anything; about 3 KB for a 30-minute file). Then there's where its search started (`start_crf`, `start_from: batch` for the group's CRF, with the size and VMAF the samples gave there) and the time spent on each step: probe, sample extraction, sample encodes, sample VMAF scoring, close-call re-checks, the rest of the search, full encode, verifying and the quality check. Those times include every attempt: a file that was redone (fell short in the quality check, searched again and encoded again) counts both encodes and both checks. The `redo_*_seconds` fields say how much of that the redos cost: the redo searches (with their close-call size re-checks), and the encodes, checks and verifying of the attempts they threw away. `redo_sample_encode_seconds` is the part of the redo searches spent encoding samples.
- `try`: every CRF a search tried, with its VMAF, worst 5%, predicted size and encode time, plus each sample's own position in the file, length, VMAF, worst 5%, frames scored, sizes before and after, and encode and scoring time.
- `estimate`: each estimate's prediction for every file it would encode (size and encode time), for comparing with the encodes that follow.

From that log, each run rebuilds `filecompare-dashboard.html` in New. It's one self-contained page that works offline. `filecompare dashboard NEW` rebuilds it at any time, and `filecompare dashboard --serve NEW` serves it fresh on every reload (below).

**While an encode runs**, watch it (and [pause](#pausing) it) in the browser. In the app, the encode screens serve it for you: they show its address (usually http://127.0.0.1:8484/, as a link in terminals that support them) and `d` opens it in your browser. It stays up while the app is open. From the command line, run `filecompare dashboard --serve NEW` (the encode prints the exact command when it starts). A page opened from disk can't read other files, so instead this serves the dashboard at `http://127.0.0.1:8484/` and reads the log again every time you reload the page. It writes nothing, and runs until `Ctrl+C`. The running encode shows as *in progress* in the run table; a run that crashed stays *in progress* too, as nothing recorded its end. On a headless server, `--addr 0.0.0.0:8484` lets other computers open it (there's no password, so only do that on a network you trust). The HTML file itself is written once, when the run ends.

**Versions.** When the log holds records from more than one filecompare version, the page opens on the latest version and has a picker at the top to show any other version on its own, or all of them together. Under the picker, *Versions side by side* compares each version's own runs: files encoded, AV1 size as a share of the originals, search time per file and its share of all time, how far the samples' predicted size and VMAF were from the finished file's (median), and how many checked files were short in the check (the whole file under the VMAF target, or its worst 5% under their floor). Records from a build without a version (`go run`, a local build) count as `dev`. The choice is kept in the address (`#show-v0`, `#show-all`), so a reload keeps it.

It shows:

- **Where the time goes:** each step's share of all the time recorded, what redos cost and the **ideal** time without them (every file's first pick holding), with the redo time broken out into sample encodes, thrown-away full encodes, their quality checks, the rest of the redo searches and verifying, overall and for each run that had redos, each run's redo time and ideal time, each run split into search, full encode, quality check and other, CRFs encoded per search, search time by batch group, and the slowest searches. Telemetry from before filecompare kept redo time apart has no `redo_*` fields: for those files the thrown-away encodes, checks and verifying are estimated by splitting the file's time evenly over its attempts (marked `~`), and their redo searches can't be told apart and are left out (marked `+`), so the ideal time shown for them is a little high. Files recorded before `redo_sample_encode_seconds` have their whole redo search under the rest of the search, and the page says how many.
- **Batch group CRF: hits and misses:** for files whose search started at their group's CRF, how often that CRF was the answer, how often the file could go higher (and the space that saved), and how often it would have fallen short of the target, by group, against the time spent searching.
- **Could fewer samples do?:** how far each file's samples differ from each other, and for every smaller set of them, how far its VMAF and size land from what all of them said and how often it would flip pass/fail at the target.
- **Estimate accuracy:** each estimate against the encodes after it (size and encode time), each file's own samples against its finished encode, and sampled VMAF against the whole file's.
- **Do the samples see the hardest parts?:** how often a file's worst stretch fell inside one of its samples, how far the 1st percentile sits below the mean, and the files with the lowest 1st percentile, with their worst stretches.
- **What is the target worth on VMAF v1?:** the v1 scores of files that came out within 1 point of their target (median, middle half and range), per v1 model: the v1 target that would match today's quality on your own videos.
- **What the sources are like:** each encoded file's codec, bit depth, bits per pixel, detail (SI), motion (TI) and noise, next to the CRF its search started at and picked.
- **What was skipped:** the latest encode's skipped files by reason (already done, not worth encoding, already AV1 and so on), counting those skipped before it started.
- **Machines and versions:** each computer and ffmpeg/SVT-AV1 pair, the filecompare versions run on it, and its encode speed and search time per minute of video.

To make your own charts, load the log directly. DuckDB does it with `SELECT * FROM read_json('.filecompare-telemetry.jsonl')`, and pandas with `read_json(path, lines=True)`. Dry runs record nothing.

**Encode only some files.** `--only` names a file, a folder or a pattern in Original; repeat it for each one:

```sh
filecompare encode --only "Film A.mkv" --only Show/S01 --only '*1080p*' ~/Videos/original ~/Videos/av1
```

Everything else is left alone. Upper and lower case count the same. A name without a slash matches anywhere in Original; with a slash it is the path from the top, so `/a.mkv` is only the `a.mkv` at the top. `*` and `?` stand for any characters or one character within a name, and `[abc]` for one of those. Names with brackets work as they are. Quote patterns so the shell doesn't expand them. A name that matches nothing is listed as a warning, and if none matches, nothing runs. Add `-n` to check the list first.

To compare two settings on the same files, give both runs the same `--only` and different New folders.

It's safe to stop and restart. Each file is written under a hidden temporary name and only gets its real name when finished, `Ctrl+C` removes the half-written file, and a rerun skips everything already in New (or in Output, if you pass it).

### Pausing

Instead of stopping, you can pause an encode and carry on later without losing anything:

- **Pause after this file** (every OS): the file in progress finishes, then the run waits before the next one.
- **Pause now** (Linux and macOS only): the full encode or the quality check is frozen where it is and carries on from the same frame. During a quality search, the sample being encoded or scored finishes first, because its time decides the speed. On Windows this option isn't offered.

Pause from any of these:

| Where | Pause after this file | Pause now | Carry on |
|---|---|---|---|
| The app's encode screen | `p` | `P` | `p` |
| A second terminal | `filecompare pause NEW` | `filecompare pause --now NEW` | `filecompare resume NEW` |
| The dashboard (`d` on the app's encode screens, or `filecompare dashboard --serve NEW`) | **Pause after this file** | **Pause now** | **Resume** (or **Call off** while it's still waiting for the file) |

When the run actually pauses, it shows a desktop notification (a Windows toast, Notification Center on macOS, `notify-send` on Linux; nothing on a headless server), and the app, the command line and the dashboard say it's paused, after which file and since when. Reload the dashboard to see it change. The time spent paused is left out of every time recorded (the report, the dashboard, the telemetry's `paused_seconds`) and out of the time left.

A pause only applies to the encode running at the time. One asked for during the last file just ends with the run, and a pause left from a run that crashed is ignored by the next. Stopping while paused works as usual. How it works: the request is a small file, `.filecompare-pause` in New, which the run checks while it works; the run writes `.filecompare-paused` while paused. The dashboard's buttons only appear when it's served to this computer alone (the default address); with `--addr 0.0.0.0:…` add `--allow-control` to show them, since there's no password.

### The encoding queue

The queue encodes whole folders one after another, so a night's work doesn't stop after the first folder. Each folder keeps the settings it was added with (a preset, a target, a fixed CRF), and only one encode runs at a time, since one already uses the whole CPU. Comparing the results stays with you.

Add folders from any of these, also while the queue is running; it picks them up in turn:

| Where | Add a folder | See the queue |
|---|---|---|
| The app's encode screen | `a` adds its folders with the settings shown | `u` |
| A second terminal | `filecompare queue add [encode options] ORIGINAL NEW [OUTPUT]` | `filecompare queue` |
| The dashboard (`d` on the app's encode screens, or `filecompare dashboard --serve NEW`) | the **Add to the queue** form, with the settings saved in the app | the **Encoding queue** panel |

`queue add` takes every option `filecompare encode` does, with the app's saved settings as the starting point (`--defaults` ignores them), so `filecompare queue add --preset strict ~/Videos/Films ~/Videos/Films-av1` queues one folder on strict while the next keeps small. With `--only`, or files unticked in the app, the queue keeps the picks with the folder. It won't queue a dry run or an estimate, or a folder pair that is already waiting with the same files (or all of them).

Run it with `filecompare queue run`, or `enter` on the app's queue screen (`u`). Each folder is encoded exactly as `filecompare encode` would, with its report, logs, telemetry and dashboard in its own New, then the next folder starts. Stopping the encode (`Ctrl+C`, or `esc` then `y` in the app) puts the folder back to waiting at its place and ends the run; the next run carries on with it where it left off. Pausing works as for any encode ([Pausing](#pausing)) and holds the queue too. A folder that can't be encoded at all (its Original has gone, say) is marked failed and the queue moves on; a missing ffmpeg stops the queue with every folder still waiting. Only one run works through the queue at a time; a second `queue run`, or `enter` in another app, says it's already running.

The queue is saved in filecompare's settings folder (`queue/queue.json` beside `settings.json`), so it survives quitting, a reboot or a dropped SSH connection: a folder that was being encoded when the run died goes back to waiting ("interrupted") and is carried on next time. On a headless server, run `filecompare queue run` inside `tmux` or `screen` so it keeps going after you log out.

| Command | Does |
|---|---|
| `filecompare queue` | list every folder: waiting, being encoded, done (with how many files were encoded and skipped) or failed (and why) |
| `filecompare queue add …` | add a folder at the end |
| `filecompare queue run [-q]` | encode the waiting folders in order until none is left |
| `filecompare queue remove ID…` | take folders out (not the one being encoded: stop it first) |
| `filecompare queue retry ID` | put a done or failed folder back to waiting |
| `filecompare queue clear` | remove every done and failed folder |

On the app's queue screen, `↑`/`↓` picks a folder, `x` removes it, `r` retries it, `c` clears the finished ones and `enter` runs the queue here; the encoding screen then says which queue folder it's on and how many more are waiting, and the done screen how many folders the run finished.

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
